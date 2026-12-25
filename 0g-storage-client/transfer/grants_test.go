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

// testGrantee is an account id a grant names.
const testGrantee = "0193a8f0-6c1e-7a00-8000-00000000000b"

// grantLayout answers the grant RPCs, the first fails calls of each
// Unavailable as a restarting layout does, and records the requests; list
// answers ListUploadGrants's calls in turn.
type grantLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu         sync.Mutex
	fails      int
	grantReqs  []*layoutv1.GrantUploadRequest
	revokeReqs []*layoutv1.RevokeUploadRequest
	listReqs   []*layoutv1.ListUploadGrantsRequest
	list       []*layoutv1.ListUploadGrantsResponse
}

func (l *grantLayout) GrantUpload(_ context.Context, req *layoutv1.GrantUploadRequest) (*layoutv1.GrantUploadResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.grantReqs = append(l.grantReqs, req); len(l.grantReqs) <= l.fails {
		return nil, status.Error(codes.Unavailable, "layout restarting")
	}
	return &layoutv1.GrantUploadResponse{CreatedAt: 1_793_354_400}, nil
}

func (l *grantLayout) RevokeUpload(_ context.Context, req *layoutv1.RevokeUploadRequest) (*layoutv1.RevokeUploadResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.revokeReqs = append(l.revokeReqs, req); len(l.revokeReqs) <= l.fails {
		return nil, status.Error(codes.Unavailable, "layout restarting")
	}
	return &layoutv1.RevokeUploadResponse{Revoked: true}, nil
}

func (l *grantLayout) ListUploadGrants(_ context.Context, req *layoutv1.ListUploadGrantsRequest) (*layoutv1.ListUploadGrantsResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.listReqs = append(l.listReqs, req)
	if len(l.list) == 0 {
		return nil, status.Error(codes.PermissionDenied, "upload grants are managed by the account's owner or admins")
	}
	page := l.list[0]
	l.list = l.list[1:]
	return page, nil
}

// GR-25: a grant and a revoke send the grantee, the label, the cap and the
// authorization, ride out a layout restart, and read the answer.
func TestGrantAndRevokeUploadSendTheGrant(t *testing.T) {
	l := &grantLayout{fails: 1}
	c := newTestClient(t, serveVisibility(t, l), deleteOpts)
	auth := &layoutv1.RelayAuthorization{Grantee: testGrantee, Label: []byte("zg-kv"), DailyByteCap: 1 << 20, SignedAt: 1_793_354_400}
	g, err := c.GrantUpload(context.Background(), auth, testUser, testGrantee, []byte("zg-kv"), 1<<20)
	want := UploadGrant{Grantee: testGrantee, Label: []byte("zg-kv"), DailyByteCap: 1 << 20, CreatedAt: 1_793_354_400}
	if err != nil || !reflect.DeepEqual(g, want) {
		t.Fatalf("GrantUpload = %+v, %v; want %+v", g, err, want)
	}
	asked := &layoutv1.GrantUploadRequest{User: testUser, Grantee: testGrantee, Label: []byte("zg-kv"), DailyByteCap: 1 << 20, Authorization: auth}
	if len(l.grantReqs) != 2 || !proto.Equal(l.grantReqs[1], asked) {
		t.Fatalf("grant requests = %v, want %v, retried once", l.grantReqs, asked)
	}
	revoked, err := c.RevokeUpload(context.Background(), nil, testUser, testGrantee, nil)
	if err != nil || !revoked {
		t.Fatalf("RevokeUpload = %v, %v; want revoked", revoked, err)
	}
	if asked := (&layoutv1.RevokeUploadRequest{User: testUser, Grantee: testGrantee}); len(l.revokeReqs) != 2 || !proto.Equal(l.revokeReqs[1], asked) {
		t.Fatalf("revoke requests = %v, want %v, retried once", l.revokeReqs, asked)
	}
}

// GR-25: ListUploadGrants walks every page, each from the last grant of the
// one before, and answers the grants in order; a refusal comes back as it
// is.
func TestListUploadGrantsWalksEveryPage(t *testing.T) {
	l := &grantLayout{list: []*layoutv1.ListUploadGrantsResponse{
		{Grants: []*layoutv1.UploadGrant{
			{Grantee: testGrantee, DailyByteCap: 0, CreatedAt: 10},
			{Grantee: testGrantee, Label: []byte("zg-kv"), DailyByteCap: 1 << 20, CreatedAt: 11, UsedToday: 4096},
		}, More: true},
		{Grants: []*layoutv1.UploadGrant{{Grantee: "0193a8f0-6c1e-7a00-8000-00000000000c", Label: []byte("a"), CreatedAt: 12}}},
	}}
	c := newTestClient(t, serveVisibility(t, l), deleteOpts)
	auth := &layoutv1.RelayAuthorization{SignedAt: 1_793_354_400}
	got, err := c.ListUploadGrants(context.Background(), auth, testUser)
	want := []UploadGrant{
		{Grantee: testGrantee, CreatedAt: 10},
		{Grantee: testGrantee, Label: []byte("zg-kv"), DailyByteCap: 1 << 20, CreatedAt: 11, UsedToday: 4096},
		{Grantee: "0193a8f0-6c1e-7a00-8000-00000000000c", Label: []byte("a"), CreatedAt: 12},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListUploadGrants = %+v, %v; want %+v", got, err, want)
	}
	pages := []*layoutv1.ListUploadGrantsRequest{
		{User: testUser, Authorization: auth},
		{User: testUser, AfterGrantee: testGrantee, AfterLabel: []byte("zg-kv"), Authorization: auth},
	}
	if len(l.listReqs) != 2 || !proto.Equal(l.listReqs[0], pages[0]) || !proto.Equal(l.listReqs[1], pages[1]) {
		t.Fatalf("requests = %v, want %v", l.listReqs, pages)
	}
	if _, err := c.ListUploadGrants(context.Background(), nil, testUser); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a refused listing = %v, want PermissionDenied", err)
	}
}
