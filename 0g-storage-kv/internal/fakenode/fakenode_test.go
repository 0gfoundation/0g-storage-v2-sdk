package fakenode_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/testcert"
)

func client(t *testing.T, addr string, creds credentials.TransportCredentials) kvinstancev1.KvNodeClient {
	t.Helper()
	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(creds))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	return kvinstancev1.NewKvNodeClient(cc)
}

func header(t *testing.T, w kvinstancev1.KvNode_WriteClient, h *kvinstancev1.WriteHeader, parts ...string) {
	t.Helper()
	if err := w.Send(&kvinstancev1.WritePart{Part: &kvinstancev1.WritePart_Header{Header: h}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range parts {
		if err := w.Send(&kvinstancev1.WritePart{Part: &kvinstancev1.WritePart_Data{Data: []byte(p)}}); err != nil {
			t.Fatal(err)
		}
	}
}

// GO-15, GO-16 (support): Write assembles the header and the data parts
// before the handler sees them, and records the record and its part sizes.
func TestFakeNodeAssemblesAWrite(t *testing.T) {
	ctx := context.Background()
	h := &kvinstancev1.WriteHeader{DataHash: []byte{1}, Size: 4}
	var seen []byte
	n := &fakenode.Node{Write: func(got *kvinstancev1.WriteHeader, record []byte) (*kvinstancev1.WriteReply, error) {
		if !proto.Equal(got, h) {
			t.Errorf("header %v, want %v", got, h)
		}
		seen = record
		return &kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_UPLOADED, Position: 100}, nil
	}}
	c := client(t, fakenode.Start(t, n), insecure.NewCredentials())
	w, err := c.Write(ctx)
	if err != nil {
		t.Fatal(err)
	}
	header(t, w, h, "ab", "cd")
	r, err := w.CloseAndRecv()
	if err != nil || r.Position != 100 {
		t.Fatalf("reply %v, %v", r, err)
	}
	if !bytes.Equal(seen, []byte("abcd")) {
		t.Fatalf("handler saw %q", seen)
	}
	if got := n.Records(); !reflect.DeepEqual(got, [][]byte{[]byte("abcd")}) {
		t.Fatalf("Records() = %q", got)
	}
	if got := n.PartSizes(); !reflect.DeepEqual(got, [][]int{{2, 2}}) {
		t.Fatalf("PartSizes() = %v", got)
	}
	calls := n.Calls("Write")
	if len(calls) != 1 || !proto.Equal(calls[0], h) {
		t.Fatalf("Calls(Write) = %v", calls)
	}
}

// GO-16 (support): Break ends the write with an error and no reply.
func TestFakeNodeBreak(t *testing.T) {
	ctx := context.Background()
	n := &fakenode.Node{Write: func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error) {
		return nil, fakenode.Break
	}}
	c := client(t, fakenode.Start(t, n), insecure.NewCredentials())
	w, err := c.Write(ctx)
	if err != nil {
		t.Fatal(err)
	}
	header(t, w, &kvinstancev1.WriteHeader{}, "ab")
	if r, err := w.CloseAndRecv(); err == nil || r != nil {
		t.Fatalf("reply %v, %v; want an error and no reply", r, err)
	}
	if len(n.Records()) != 1 {
		t.Fatalf("Records() = %q", n.Records())
	}
}

// GO-01 (support): started with TLS credentials, the node serves a client
// trusting the certificate's pool; an unset Params answers chunk size 4096.
func TestFakeNodeTLS(t *testing.T) {
	cert, pool, _ := testcert.Cert(t)
	n := &fakenode.Node{}
	addr := fakenode.Start(t, n, grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}})))
	c := client(t, addr, credentials.NewTLS(&tls.Config{RootCAs: pool}))
	r, err := c.Params(context.Background(), &kvinstancev1.ParamsRequest{})
	if err != nil || r.ChunkSize != 4096 {
		t.Fatalf("Params = %v, %v", r, err)
	}
	if len(n.Calls("Params")) != 1 {
		t.Fatalf("Calls(Params) = %v", n.Calls("Params"))
	}
}

// GO-07, GO-09 (support): Get sends its parts in order, then its error; an
// unset handler answers Unimplemented; each request is recorded.
func TestFakeNodeHandlers(t *testing.T) {
	ctx := context.Background()
	n := &fakenode.Node{Get: func(*kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error) {
		return []*kvinstancev1.GetPart{{Found: true, Data: []byte("a")}, {Data: []byte("b")}}, fakenode.Break
	}}
	c := client(t, fakenode.Start(t, n), insecure.NewCredentials())
	g, err := c.Get(ctx, &kvinstancev1.GetRequest{Key: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	var data []byte
	for {
		p, err := g.Recv()
		if err != nil {
			if status.Code(err) != codes.Unavailable {
				t.Fatalf("Get ended with %v, want Unavailable", err)
			}
			break
		}
		data = append(data, p.Data...)
	}
	if string(data) != "ab" {
		t.Fatalf("Get sent %q", data)
	}
	if _, err := c.Scan(ctx, &kvinstancev1.ScanRequest{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("unset Scan: %v", err)
	}
	if len(n.Calls("Get")) != 1 || len(n.Calls("Scan")) != 1 {
		t.Fatalf("Calls: Get %v, Scan %v", n.Calls("Get"), n.Calls("Scan"))
	}
}
