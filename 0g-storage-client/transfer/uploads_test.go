package transfer

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// uploadsLayout answers ListUploads with resp, failing the first fails
// calls Unavailable as a restarting layout does, and records the requests.
type uploadsLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu    sync.Mutex
	fails int
	resp  *layoutv1.ListUploadsResponse
	reqs  []*layoutv1.ListUploadsRequest
}

func (l *uploadsLayout) ListUploads(_ context.Context, req *layoutv1.ListUploadsRequest) (*layoutv1.ListUploadsResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reqs = append(l.reqs, req); len(l.reqs) <= l.fails {
		return nil, status.Error(codes.Unavailable, "the listing waited too long for the owner's admissions: retry")
	}
	return l.resp, nil
}

// LU-17: a page maps every field: a pending row, an available one, the
// pointer, the owner's state, its erasure mark and the registry id.
func TestListUploadsMapsEveryField(t *testing.T) {
	leaf := func(b byte) datahash.Hash { var h datahash.Hash; h[0] = b; return h }
	hash := func(b byte) []byte { h := leaf(b); return h[:] }
	key := common.HexToAddress("0x00000000000000000000000000000000000000b2")
	id := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	got, err := uploadListing(&layoutv1.ListUploadsResponse{
		Uploads: []*layoutv1.ListedUpload{
			{FileId: 11, StartPos: 10, Status: layoutv1.FileStatus_FILE_STATUS_PENDING, UploaderAccount: testOwner, UploaderKey: key.Hex(),
				FileSize: 5, DataHash: hash(0xd1), ChunkHashes: hash(0xc1), SubmittedAt: 1_793_354_400},
			{FileId: 21, StartPos: 20, Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE, UploaderAccount: testGrantee, UploaderKey: key.Hex(),
				FileSize: 8, DataHash: hash(0xd2), ChunkHashes: append(hash(0xc2), hash(0xc3)...), SubmittedAt: 1_793_354_401},
		},
		CompleteThrough: 100, State: layoutv1.OwnerState_OWNER_STATE_ACTIVE, ErasedThrough: 7, RegistryId: id[:],
	})
	want := UploadListing{
		Uploads: []ListedUpload{
			{FileID: 11, StartPos: 10, UploaderAccount: testOwner, UploaderKey: key, FileSize: 5, DataHash: leaf(0xd1),
				ChunkHashes: []datahash.Hash{leaf(0xc1)}, SubmittedAt: 1_793_354_400},
			{FileID: 21, StartPos: 20, Available: true, UploaderAccount: testGrantee, UploaderKey: key, FileSize: 8, DataHash: leaf(0xd2),
				ChunkHashes: []datahash.Hash{leaf(0xc2), leaf(0xc3)}, SubmittedAt: 1_793_354_401},
		},
		CompleteThrough: 100, State: layoutv1.OwnerState_OWNER_STATE_ACTIVE, ErasedThrough: 7, RegistryID: id,
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("uploadListing = %+v, %v\nwant %+v", got, err, want)
	}
}

// LU-17: ListUploads sends the owner, label, start, limit and authorization,
// rides out an Unavailable, and answers the page.
func TestListUploadsSendsItsRequest(t *testing.T) {
	resp := &layoutv1.ListUploadsResponse{CompleteThrough: 100, State: layoutv1.OwnerState_OWNER_STATE_CLOSING, RegistryId: make([]byte, 16)}
	l := &uploadsLayout{fails: 1, resp: resp}
	c := newTestClient(t, serveVisibility(t, l), deleteOpts)
	auth := &layoutv1.RelayAuthorization{Label: []byte("zg-kv"), SignedAt: 1_793_354_400}
	got, err := c.ListUploads(context.Background(), auth, testUser, testOwner, []byte("zg-kv"), 10, 4)
	if want := (UploadListing{Uploads: []ListedUpload{}, CompleteThrough: 100, State: layoutv1.OwnerState_OWNER_STATE_CLOSING}); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListUploads = %+v, %v; want %+v", got, err, want)
	}
	asked := &layoutv1.ListUploadsRequest{User: testUser, Owner: testOwner, Label: []byte("zg-kv"), FromPosition: 10, Limit: 4, Authorization: auth}
	if len(l.reqs) != 2 || !proto.Equal(l.reqs[1], asked) {
		t.Fatalf("requests = %v, want %v, retried once", l.reqs, asked)
	}
}

// LU-17: a page the client cannot read whole is an error, never a partial
// listing: a registry id that is not 16 bytes, chunk hashes not a multiple
// of 32, a data hash not 32 bytes, an uploader key not an address, a status
// neither pending nor available.
func TestListUploadsRefusesAMalformedPage(t *testing.T) {
	row := func(mut func(u *layoutv1.ListedUpload)) *layoutv1.ListUploadsResponse {
		u := &layoutv1.ListedUpload{FileId: 1, Status: layoutv1.FileStatus_FILE_STATUS_PENDING, UploaderKey: "0x00000000000000000000000000000000000000b2",
			DataHash: make([]byte, 32)}
		mut(u)
		return &layoutv1.ListUploadsResponse{Uploads: []*layoutv1.ListedUpload{u}, State: layoutv1.OwnerState_OWNER_STATE_ACTIVE, RegistryId: make([]byte, 16)}
	}
	for name, resp := range map[string]*layoutv1.ListUploadsResponse{
		"registry id":  {State: layoutv1.OwnerState_OWNER_STATE_ACTIVE, RegistryId: make([]byte, 15)},
		"chunk hashes": row(func(u *layoutv1.ListedUpload) { u.ChunkHashes = make([]byte, 33) }),
		"data hash":    row(func(u *layoutv1.ListedUpload) { u.DataHash = make([]byte, 31) }),
		"uploader key": row(func(u *layoutv1.ListedUpload) { u.UploaderKey = "b2" }),
		"status":       row(func(u *layoutv1.ListedUpload) { u.Status = layoutv1.FileStatus_FILE_STATUS_UNSPECIFIED }),
	} {
		c := newTestClient(t, serveVisibility(t, &uploadsLayout{resp: resp}), deleteOpts)
		if got, err := c.ListUploads(context.Background(), nil, testUser, "", []byte("zg-kv"), 0, 0); err == nil {
			t.Errorf("%s: ListUploads = %+v, want an error", name, got)
		}
	}
}

// settleLayout answers SettleUpload with resp, failing the first fails calls
// Unavailable as a restarting layout does, and records the requests.
type settleLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu    sync.Mutex
	fails int
	resp  *layoutv1.SettleUploadResponse
	reqs  []*layoutv1.SettleUploadRequest
}

func (l *settleLayout) SettleUpload(_ context.Context, req *layoutv1.SettleUploadRequest) (*layoutv1.SettleUploadResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reqs = append(l.reqs, req); len(l.reqs) <= l.fails {
		return nil, status.Error(codes.Unavailable, "layout restarting")
	}
	return l.resp, nil
}

// ST-17, LG-19: SettleUpload asks for the file as the user it names, rides
// out an Unavailable, and answers the layout's result with the wait it
// named: TOO_YOUNG's wait_ms as a duration, none for any other answer; a
// result the client does not know is an error.
func TestSettleUploadMapsTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		resp *layoutv1.SettleUploadResponse
		wait time.Duration
	}{
		{&layoutv1.SettleUploadResponse{Result: layoutv1.SettleResult_SETTLE_RESULT_TOO_YOUNG, WaitMs: 1500}, 1500 * time.Millisecond},
		{&layoutv1.SettleUploadResponse{Result: layoutv1.SettleResult_SETTLE_RESULT_AVAILABLE}, 0},
		{&layoutv1.SettleUploadResponse{Result: layoutv1.SettleResult_SETTLE_RESULT_RELEASED}, 0},
		{&layoutv1.SettleUploadResponse{Result: layoutv1.SettleResult_SETTLE_RESULT_GONE, WaitMs: 9}, 0},
	} {
		l := &settleLayout{fails: 1, resp: tc.resp}
		c := newTestClient(t, serveVisibility(t, l), deleteOpts)
		got, wait, err := c.SettleUpload(context.Background(), testUser, 42)
		if err != nil || got != tc.resp.Result || wait != tc.wait {
			t.Errorf("SettleUpload = %v, %v, %v; want %v, %v", got, wait, err, tc.resp.Result, tc.wait)
		}
		if len(l.reqs) != 2 || !proto.Equal(l.reqs[1], &layoutv1.SettleUploadRequest{User: testUser, FileId: 42}) {
			t.Errorf("requests = %v, want file 42 as %s, retried once", l.reqs, testUser)
		}
	}
	c := newTestClient(t, serveVisibility(t, &settleLayout{resp: &layoutv1.SettleUploadResponse{}}), deleteOpts)
	if got, _, err := c.SettleUpload(context.Background(), testUser, 42); err == nil {
		t.Errorf("SettleUpload = %v, want an error for an unspecified result", got)
	}
}
