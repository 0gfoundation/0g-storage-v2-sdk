package transfer

import (
	"bytes"
	"context"
	"testing"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

func kvSpec(streams ...byte) *layoutv1.KVRecordSpec {
	spec := &layoutv1.KVRecordSpec{}
	for _, s := range streams {
		spec.Streams = append(spec.Streams, bytes.Repeat([]byte{s}, 16))
	}
	return spec
}

// Q-17: UploadRecord sends the kv block naming its streams, writes every
// chunk and returns the file id and its manifest.
func TestUploadRecordSendsItsKVBlock(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)

	data := mkData(150)
	id, m, err := c.UploadRecord(context.Background(), testUser, bytes.NewReader(data), int64(len(data)), kvSpec(1, 2))
	if err != nil {
		t.Fatalf("UploadRecord: %v", err)
	}
	if id == 0 || m.FileSize != 150 || len(srv.completeCallAt(srv.completeCallCount()-1).Positions) != 3 {
		t.Fatalf("UploadRecord = %d, %+v; want a file of 150 bytes in 3 chunks", id, m)
	}
	kv := srv.lastSubmit().GetKv()
	if kv == nil || len(kv.Streams) != 2 || kv.Streams[0][0] != 1 || kv.Streams[1][0] != 2 {
		t.Fatalf("the layout saw kv block %v, want streams 1 and 2", kv)
	}
}

// Q-17: UploadFile sends no kv block.
func TestUploadFileSendsNoKVBlock(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	if _, _, err := c.UploadFile(context.Background(), testUser, bytes.NewReader(mkData(10)), 10); err != nil {
		t.Fatal(err)
	}
	if kv := srv.lastSubmit().GetKv(); kv != nil {
		t.Fatalf("UploadFile sent kv block %v", kv)
	}
}

// Q-17: a KV record is never deduped: a layout answering dedup for one is
// wrong, and the record id it named is not the caller's upload.
func TestUploadRecordRefusesADedupAnswer(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	srv.setOnSubmit(func(req *layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: 9, ChunkSize: 64, Dedup: true}, nil
	})
	if _, _, err := c.UploadRecord(context.Background(), testUser, bytes.NewReader(mkData(10)), 10, kvSpec(1)); err == nil {
		t.Fatal("UploadRecord accepted a deduped KV record")
	}
}
