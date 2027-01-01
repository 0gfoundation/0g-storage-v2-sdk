package transfer

import (
	"bytes"
	"context"
	"reflect"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// listOpts keeps the control-plane retries quick.
var listOpts = Options{InsecureTransport: true, ControlPlaneWait: 5 * time.Second, ControlPlaneBackoff: time.Millisecond}

// listingLayout is a fake layout answering ListFiles with page, after the
// first fails calls answer Unavailable, as a restarting layout does.
func listingLayout(page *layoutv1.ListFilesResponse, fails int) *fakeLayout {
	srv := &fakeLayout{}
	srv.onListFiles = func(*layoutv1.ListFilesRequest) (*layoutv1.ListFilesResponse, error) {
		if len(srv.listReqs) <= fails {
			return nil, status.Error(codes.Unavailable, "layout restarting")
		}
		return page, nil
	}
	return srv
}

// listedPage is a page of two files and the Listing it reads as.
func listedPage() (*layoutv1.ListFilesResponse, Listing) {
	a, b := bytes.Repeat([]byte{0xaa}, 32), bytes.Repeat([]byte{0xbb}, 32)
	page := &layoutv1.ListFilesResponse{Files: []*layoutv1.ListedFile{
		{FileId: 4109, DataHash: a, FileSize: 3000, AvailableAt: 1_793_354_400, Public: true},
		{FileId: 2051, DataHash: b, FileSize: 0, AvailableAt: 1_793_354_000, Public: true, Object: true, PaidBy: "acct"},
	}, NextBeforeFileId: 2051}
	return page, Listing{Files: []ListedFile{
		{FileID: 4109, DataHash: a, FileSize: 3000, AvailableAt: time.Unix(1_793_354_400, 0).UTC(), Public: true},
		{FileID: 2051, DataHash: b, FileSize: 0, AvailableAt: time.Unix(1_793_354_000, 0).UTC(), Public: true, Object: true, PaidBy: "acct"},
	}, Next: 2051}
}

// ListFiles asks the layout for a page of the user's files, below a file id
// and at most a limit of them, rides out a layout restart, and reads the
// page: each file's id, data hash, size, when it became available and its
// visibility, and the next page's bound.
func TestListFiles_SendsThePageAskedForAndReadsIt(t *testing.T) {
	page, want := listedPage()
	srv := listingLayout(page, 1)
	got, err := ListFiles(context.Background(), serveLayout(t, srv), testUser, 2, 9000, listOpts)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListFiles = %+v, %v; want %+v", got, err, want)
	}
	asked := &layoutv1.ListFilesRequest{User: testUser, Limit: 2, BeforeFileId: 9000}
	if len(srv.listReqs) != 2 || !proto.Equal(srv.listReqs[1], asked) {
		t.Fatalf("requests = %v, want %v, retried once", srv.listReqs, asked)
	}
}

// A refusal, a malformed user or a page above the layout's largest among
// them, comes back as it is, not retried.
func TestListFiles_ARefusalIsNotRetried(t *testing.T) {
	srv := &fakeLayout{onListFiles: func(*layoutv1.ListFilesRequest) (*layoutv1.ListFilesResponse, error) {
		return nil, status.Error(codes.InvalidArgument, "limit 1001 exceeds the largest page, 1000")
	}}
	if _, err := ListFiles(context.Background(), serveLayout(t, srv), testUser, 1001, 0, listOpts); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("ListFiles = %v, want the InvalidArgument kept", err)
	}
	if len(srv.listReqs) != 1 {
		t.Fatalf("%d calls, want 1: not retried", len(srv.listReqs))
	}
}

// A Client lists over its own layout connection, as a relayer lists any
// user's files: the same request and the same reading as ListFiles'.
func TestClient_ListFilesOverItsLayoutConnection(t *testing.T) {
	page, want := listedPage()
	srv := listingLayout(page, 0)
	c := newTestClient(t, serveLayout(t, srv), listOpts)
	got, err := c.ListFiles(context.Background(), testUser, 0, 0)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Client.ListFiles = %+v, %v; want %+v", got, err, want)
	}
	if asked := (&layoutv1.ListFilesRequest{User: testUser}); len(srv.listReqs) != 1 || !proto.Equal(srv.listReqs[0], asked) {
		t.Fatalf("requests = %v, want %v", srv.listReqs, asked)
	}
}
