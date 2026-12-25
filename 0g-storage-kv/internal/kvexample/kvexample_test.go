package kvexample_test

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvrecord"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
)

// The example's lines as the SDK suite drives them: its domain, an
// account's key registered and followed, an upload listed as a file, and a
// delete that names the wrong file id deleting nothing; and an uploader
// whose first upload is released.
func TestExampleLines(t *testing.T) {
	i := kvexample.Start(t)
	want := kvauth.Domain{ChainID: 16602, VerifyingContract: common.BytesToAddress(bytes.Repeat([]byte{0xcc}, 20))}
	if got := i.Domain(); got != want {
		t.Fatalf("Domain() = %+v, want %+v", got, want)
	}
	owner := kvexample.Account(10)
	if got := owner.String(); got != "01938a8e-0000-7000-8000-00000000000a" {
		t.Fatalf("Account(10) = %s", got)
	}
	i.Register(10)
	i.Follow(owner)
	i.Register(11)
	i.GrantUpload(owner, kvexample.Account(11))
	i.SettleAge(0)
	if got := i.Files(owner); len(got) != 0 {
		t.Fatalf("Files before any upload = %v, want none", got)
	}

	row := bytes.Repeat([]byte{0xff}, 76)
	if _, err := kvrecord.Parse(row); err == nil {
		t.Fatal("the row parses as a record")
	}
	ctx := context.Background()
	up := i.Uploader(10, kvexample.Available)
	label := []byte(kvkeys.Label)
	f, err := up.UploadLabelled(ctx, owner.String(), label, bytes.NewReader(row), int64(len(row)))
	if err != nil {
		t.Fatalf("UploadLabelled: %v", err)
	}
	if got := i.Files(owner); !slices.Equal(got, []uint64{f}) {
		t.Fatalf("Files = %v, want [%d]", got, f)
	}

	h, err := datahash.Compute(bytes.NewReader(row), int64(len(row)), int64(chunkSize(t, i.Addr())))
	if err != nil {
		t.Fatal(err)
	}
	if err := up.DeleteLabelled(ctx, label, h.DataHash[:], f+1); err != nil {
		t.Fatalf("DeleteLabelled of the wrong file id: %v", err)
	}
	if got := i.Files(owner); !slices.Equal(got, []uint64{f}) {
		t.Fatalf("Files after deleting the wrong file id = %v, want [%d]", got, f)
	}
	if err := up.DeleteLabelled(ctx, label, h.DataHash[:], f); err != nil {
		t.Fatalf("DeleteLabelled: %v", err)
	}
	if got := i.Files(owner); len(got) != 0 {
		t.Fatalf("Files after the delete = %v, want none", got)
	}

	// ReleaseFirst: the first upload is never available, the next is.
	rel := i.Uploader(10, kvexample.ReleaseFirst)
	var ids []uint64
	for range 2 {
		id, err := rel.UploadLabelled(ctx, owner.String(), label, bytes.NewReader(row), int64(len(row)))
		if err != nil {
			t.Fatalf("UploadLabelled: %v", err)
		}
		ids = append(ids, id)
	}
	if got := i.Files(owner); !slices.Equal(got, ids[1:]) {
		t.Fatalf("Files after a released and an available upload = %v, want %v", got, ids[1:])
	}
}

// chunkSize is the layout's chunk size, as the node at addr answers it.
func chunkSize(t *testing.T, addr string) uint64 {
	t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r, err := kvinstancev1.NewKvNodeClient(conn).Params(context.Background(), &kvinstancev1.ParamsRequest{})
	if err != nil {
		t.Fatalf("Params: %v", err)
	}
	return r.GetChunkSize()
}
