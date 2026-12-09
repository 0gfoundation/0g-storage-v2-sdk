package transfer

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Complete asks the layout to complete the file at the positions given,
// every attempt carrying the relayer's authorization: a replica unreachable
// at the first probe is waited for, and the second answers AVAILABLE.
func TestComplete_EveryAttemptCarriesTheAuthorization(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		if srv.completeCallCount() == 1 {
			return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_PENDING,
				Failures: []*layoutv1.ProbeFailure{{Position: 9, Endpoint: "127.0.0.1:9", Unreachable: true}}}, nil
		}
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE}, nil
	})
	c := newTestClient(t, conn, insecureOpts)
	auth := testAuth(1_793_354_400)

	if err := c.Complete(context.Background(), auth, 7, []uint64{0, 9, 2}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if n := srv.completeCallCount(); n != 2 {
		t.Fatalf("complete calls = %d, want 2", n)
	}
	for i := range 2 {
		req := srv.completeCallAt(i)
		if req.GetFileId() != 7 || !reflect.DeepEqual(req.GetPositions(), []uint64{0, 9, 2}) || !proto.Equal(req.GetAuthorization(), auth) {
			t.Errorf("complete %d = %v, want file 7 at 0, 9, 2 with the authorization", i, req)
		}
	}
}

// Still PENDING after its attempts, Complete is ErrNotAvailable naming the
// file and the last answer's failures.
func TestComplete_StillPendingIsErrNotAvailable(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	failures := []*layoutv1.ProbeFailure{{Position: 2, Endpoint: "127.0.0.1:2", State: "EMPTY"}}
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_PENDING, Failures: failures}, nil
	})
	c := newTestClient(t, conn, insecureOpts)

	err := c.Complete(context.Background(), nil, 7, []uint64{0, 1, 2})
	var notAvailable ErrNotAvailable
	if !errors.As(err, &notAvailable) || notAvailable.FileID != 7 || notAvailable.Attempts != DefaultCompleteAttempts ||
		!reflect.DeepEqual(notAvailable.Failures, toProbeFailureInfo(failures)) {
		t.Fatalf("Complete = %v, want ErrNotAvailable for file 7 after %d attempts naming pos 2", err, DefaultCompleteAttempts)
	}
}

// A completion's failures tell its caller what is left, in this order: a
// replica holding other bytes is final; positions some replica holds nothing
// at are chunks to write again; only replicas the probe could not reach, or
// that lag, mean completing again later.
func TestErrNotAvailable_SaysWhatIsLeft(t *testing.T) {
	for _, tc := range []struct {
		name         string
		failures     []ProbeFailureInfo
		hashMismatch bool
		missing      []uint64
		unreachable  bool
	}{
		{"not stored", []ProbeFailureInfo{
			{Position: 3, Endpoint: "10.0.0.11:9000", State: "HOLE"},
			{Position: 0, Endpoint: "10.0.0.11:9000", State: "EMPTY"},
			{Position: 3, Endpoint: "10.0.0.12:9000", State: "EMPTY"},
			{Position: 1, Endpoint: "10.0.0.13:9000", Unreachable: true},
		}, false, []uint64{0, 3}, false},
		{"only unreachable or lagging", []ProbeFailureInfo{
			{Position: 1, Endpoint: "10.0.0.13:9000", Unreachable: true},
			{Position: 2, Endpoint: "10.0.0.14:9000", EpochBehind: true},
		}, false, nil, true},
		{"other bytes", []ProbeFailureInfo{
			{Position: 2, Endpoint: "10.0.0.11:9000", State: "EMPTY"},
			{Position: 0, Endpoint: "10.0.0.12:9000", State: "DATA", HashMismatch: true},
		}, true, []uint64{2}, false},
		{"no failures named", nil, false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := ErrNotAvailable{FileID: 7, Attempts: 3, Failures: tc.failures}
			if got := e.HashMismatch(); got != tc.hashMismatch {
				t.Errorf("HashMismatch = %v, want %v", got, tc.hashMismatch)
			}
			if got := e.Missing(); !reflect.DeepEqual(got, tc.missing) {
				t.Errorf("Missing = %v, want %v", got, tc.missing)
			}
			if got := e.Unreachable(); got != tc.unreachable {
				t.Errorf("Unreachable = %v, want %v", got, tc.unreachable)
			}
		})
	}
}
