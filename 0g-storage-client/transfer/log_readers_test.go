package transfer

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// logReaderLayout answers the log-reader RPCs, the first fails calls of
// each Unavailable as a restarting layout does, and records the requests;
// list answers ListLogReaders's calls in turn.
type logReaderLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu         sync.Mutex
	fails      int
	grantReqs  []*layoutv1.GrantLogReaderRequest
	revokeReqs []*layoutv1.RevokeLogReaderRequest
	listReqs   []*layoutv1.ListLogReadersRequest
	list       []*layoutv1.ListLogReadersResponse
}

func (l *logReaderLayout) GrantLogReader(_ context.Context, req *layoutv1.GrantLogReaderRequest) (*layoutv1.GrantLogReaderResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.grantReqs = append(l.grantReqs, req); len(l.grantReqs) <= l.fails {
		return nil, status.Error(codes.Unavailable, "layout restarting")
	}
	return &layoutv1.GrantLogReaderResponse{CreatedAt: 1_793_354_400}, nil
}

func (l *logReaderLayout) RevokeLogReader(_ context.Context, req *layoutv1.RevokeLogReaderRequest) (*layoutv1.RevokeLogReaderResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.revokeReqs = append(l.revokeReqs, req); len(l.revokeReqs) <= l.fails {
		return nil, status.Error(codes.Unavailable, "layout restarting")
	}
	return &layoutv1.RevokeLogReaderResponse{Revoked: true}, nil
}

func (l *logReaderLayout) ListLogReaders(_ context.Context, req *layoutv1.ListLogReadersRequest) (*layoutv1.ListLogReadersResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.listReqs = append(l.listReqs, req)
	if len(l.list) == 0 {
		return nil, status.Error(codes.PermissionDenied, "log readers are managed by the account's owner or admins")
	}
	page := l.list[0]
	l.list = l.list[1:]
	return page, nil
}

// LG-19: a grant and a revoke send the reader, the label and the
// authorization, ride out a layout restart, and read the answer.
func TestGrantAndRevokeLogReaderSendTheGrant(t *testing.T) {
	l := &logReaderLayout{fails: 1}
	c := newTestClient(t, serveVisibility(t, l), deleteOpts)
	auth := &layoutv1.RelayAuthorization{Grantee: testGrantee, Label: []byte("zg-kv"), SignedAt: 1_793_354_400}
	g, err := c.GrantLogReader(context.Background(), auth, testUser, testGrantee, []byte("zg-kv"))
	want := LogReaderGrant{Reader: testGrantee, Label: []byte("zg-kv"), CreatedAt: 1_793_354_400}
	if err != nil || !reflect.DeepEqual(g, want) {
		t.Fatalf("GrantLogReader = %+v, %v; want %+v", g, err, want)
	}
	asked := &layoutv1.GrantLogReaderRequest{User: testUser, Reader: testGrantee, Label: []byte("zg-kv"), Authorization: auth}
	if len(l.grantReqs) != 2 || !proto.Equal(l.grantReqs[1], asked) {
		t.Fatalf("grant requests = %v, want %v, retried once", l.grantReqs, asked)
	}
	revoked, err := c.RevokeLogReader(context.Background(), nil, testUser, testGrantee, []byte("zg-kv"))
	if err != nil || !revoked {
		t.Fatalf("RevokeLogReader = %v, %v; want revoked", revoked, err)
	}
	if asked := (&layoutv1.RevokeLogReaderRequest{User: testUser, Reader: testGrantee, Label: []byte("zg-kv")}); len(l.revokeReqs) != 2 || !proto.Equal(l.revokeReqs[1], asked) {
		t.Fatalf("revoke requests = %v, want %v, retried once", l.revokeReqs, asked)
	}
}

// LG-19: ListLogReaders walks every page, each from the last grant of the
// one before, and answers the grants in order; a refusal comes back as it
// is, and an empty page that says more follow is an error.
func TestListLogReadersWalksEveryPage(t *testing.T) {
	const other = "0193a8f0-6c1e-7a00-8000-00000000000c"
	l := &logReaderLayout{list: []*layoutv1.ListLogReadersResponse{
		{Readers: []*layoutv1.LogReader{
			{Reader: testGrantee, Label: []byte("app"), CreatedAt: 10},
			{Reader: testGrantee, Label: []byte("zg-kv"), CreatedAt: 11},
		}, More: true},
		{Readers: []*layoutv1.LogReader{{Reader: other, Label: []byte("a"), CreatedAt: 12}}},
	}}
	c := newTestClient(t, serveVisibility(t, l), deleteOpts)
	auth := &layoutv1.RelayAuthorization{SignedAt: 1_793_354_400}
	got, err := c.ListLogReaders(context.Background(), auth, testUser)
	want := []LogReaderGrant{
		{Reader: testGrantee, Label: []byte("app"), CreatedAt: 10},
		{Reader: testGrantee, Label: []byte("zg-kv"), CreatedAt: 11},
		{Reader: other, Label: []byte("a"), CreatedAt: 12},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListLogReaders = %+v, %v; want %+v", got, err, want)
	}
	pages := []*layoutv1.ListLogReadersRequest{
		{User: testUser, Authorization: auth},
		{User: testUser, AfterReader: testGrantee, AfterLabel: []byte("zg-kv"), Authorization: auth},
	}
	if len(l.listReqs) != 2 || !proto.Equal(l.listReqs[0], pages[0]) || !proto.Equal(l.listReqs[1], pages[1]) {
		t.Fatalf("requests = %v, want %v", l.listReqs, pages)
	}
	if _, err := c.ListLogReaders(context.Background(), nil, testUser); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a refused listing = %v, want PermissionDenied", err)
	}
	l.list = []*layoutv1.ListLogReadersResponse{{More: true}}
	if _, err := c.ListLogReaders(context.Background(), nil, testUser); err == nil {
		t.Fatal("an empty page with more to follow was taken")
	}
}
