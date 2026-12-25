package transfer

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// deleteAnswer is one answer of deleteLayout's.
type deleteAnswer struct {
	resp *layoutv1.DeleteFileResponse
	err  error
}

// deleteLayout answers DeleteFile with answers in turn, the last for every
// call past them, and records the requests.
type deleteLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu      sync.Mutex
	reqs    []*layoutv1.DeleteFileRequest
	answers []deleteAnswer
}

func (l *deleteLayout) DeleteFile(_ context.Context, req *layoutv1.DeleteFileRequest) (*layoutv1.DeleteFileResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reqs = append(l.reqs, req)
	a := l.answers[min(len(l.reqs), len(l.answers))-1]
	return a.resp, a.err
}

// serveDeletes serves l plaintext and returns a connection to it.
func serveDeletes(t *testing.T, l *deleteLayout) *grpc.ClientConn {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(gs, l)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// deleteOpts keeps the control-plane retries quick.
var deleteOpts = Options{InsecureTransport: true, ControlPlaneWait: 5 * time.Second, ControlPlaneBackoff: time.Millisecond}

// DeleteFile names the user and the hash, rides out a layout restart, and
// reports the layout's answer: the file, when it was deleted, whether now,
// and what is left to erase.
func TestDeleteFileReportsTheLayoutsAnswer(t *testing.T) {
	hash := bytes.Repeat([]byte{0xab}, 32)
	l := &deleteLayout{answers: []deleteAnswer{
		{err: status.Error(codes.Unavailable, "layout restarting")},
		{resp: &layoutv1.DeleteFileResponse{FileId: 4109, DeletedAt: 1_793_354_400, DeletedNow: true, Erasing: 3}},
	}}
	d, err := DeleteFile(context.Background(), serveDeletes(t, l), "0xabc", hash, nil, 0, deleteOpts)
	want := Deletion{FileID: 4109, DeletedAt: time.Unix(1_793_354_400, 0).UTC(), DeletedNow: true, Erasing: 3}
	if err != nil || d != want {
		t.Fatalf("DeleteFile = %+v, %v; want %+v", d, err, want)
	}
	if len(l.reqs) != 2 || l.reqs[1].GetUser() != "0xabc" || !bytes.Equal(l.reqs[1].GetDataHash(), hash) {
		t.Fatalf("requests = %v, want the user and hash, retried once", l.reqs)
	}
}

// NotFound is ErrNoSuchFile; any other refusal comes back as it is, not
// retried.
func TestDeleteFileErrors(t *testing.T) {
	for code, want := range map[codes.Code]error{codes.NotFound: ErrNoSuchFile, codes.PermissionDenied: nil} {
		l := &deleteLayout{answers: []deleteAnswer{{err: status.Error(code, "refused")}}}
		_, err := DeleteFile(context.Background(), serveDeletes(t, l), "0xabc", make([]byte, 32), nil, 0, deleteOpts)
		if want != nil && !errors.Is(err, want) {
			t.Errorf("%v: err = %v, want %v", code, err, want)
		}
		if want == nil && status.Code(err) != code {
			t.Errorf("%v: err = %v, want the status kept", code, err)
		}
		if len(l.reqs) != 1 {
			t.Errorf("%v: %d calls, want 1: not retried", code, len(l.reqs))
		}
	}
}

// A Client deletes over its own layout connection, as a relayer does for
// any user: the request names the user and the hash and carries the user's
// Delete statement, and the answer is the package-level DeleteFile's.
func TestClient_DeleteFileCarriesTheAuthorization(t *testing.T) {
	hash := bytes.Repeat([]byte{0xab}, 32)
	l := &deleteLayout{answers: []deleteAnswer{
		{resp: &layoutv1.DeleteFileResponse{FileId: 4109, DeletedAt: 1_793_354_400, DeletedNow: true}},
		{err: status.Error(codes.NotFound, "no file with this hash")},
	}}
	c := newTestClient(t, serveDeletes(t, l), deleteOpts)
	auth := &layoutv1.RelayAuthorization{DataHash: hash, SignedAt: 1_793_354_400, Signature: make([]byte, 65)}

	d, err := c.DeleteFile(context.Background(), auth, "0xabc", hash, nil, 0)
	if want := (Deletion{FileID: 4109, DeletedAt: time.Unix(1_793_354_400, 0).UTC(), DeletedNow: true}); err != nil || d != want {
		t.Fatalf("DeleteFile = %+v, %v; want %+v", d, err, want)
	}
	if req := l.reqs[0]; req.GetUser() != "0xabc" || !bytes.Equal(req.GetDataHash(), hash) || !proto.Equal(req.GetAuthorization(), auth) {
		t.Errorf("request = %v, want the user, the hash and the authorization", req)
	}
	if _, err := c.DeleteFile(context.Background(), auth, "0xabc", hash, nil, 0); !errors.Is(err, ErrNoSuchFile) {
		t.Errorf("DeleteFile of a file gone = %v, want ErrNoSuchFile", err)
	}
}

// A delete names the label of the file and the id it expects (LB-26), on the
// package-level DeleteFile and on a Client's.
func TestDeleteFileSendsLabelAndExpectedID(t *testing.T) {
	hash := bytes.Repeat([]byte{0xab}, 32)
	l := &deleteLayout{answers: []deleteAnswer{{resp: &layoutv1.DeleteFileResponse{FileId: 42, DeletedAt: 1_793_354_400, DeletedNow: true}}}}
	conn := serveDeletes(t, l)

	if _, err := DeleteFile(context.Background(), conn, "0xabc", hash, []byte("zg-kv"), 42, deleteOpts); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if _, err := newTestClient(t, conn, deleteOpts).DeleteFile(context.Background(), nil, "0xabc", hash, []byte("zg-kv"), 42); err != nil {
		t.Fatalf("Client.DeleteFile: %v", err)
	}
	for i, req := range l.reqs {
		if string(req.GetLabel()) != "zg-kv" || req.GetExpectedFileId() != 42 {
			t.Errorf("request %d = label %q, expected file id %d; want %q, 42", i, req.GetLabel(), req.GetExpectedFileId(), "zg-kv")
		}
	}
}
