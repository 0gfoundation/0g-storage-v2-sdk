package transfer

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// resumeAt makes the fake layout answer every submit with a pending file 7
// reserved from start, as a resume of an earlier attempt does.
func resumeAt(srv *fakeLayout, start uint64, chunks int) {
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: 7, StartPos: start, ChunkSize: 64, WriteCapability: fakeCap(start, uint64(chunks))}, nil
	})
}

// storeChunk puts chunk i of data at pos on every replica of pos's stripe.
func storeChunk(s0, s1 [3]*fakeUnit, data []byte, i int, pos uint64) {
	for _, u := range stripeOf(pos, s0, s1) {
		u.mu.Lock()
		u.store[pos] = append([]byte(nil), partOf(data, 64, i, i+1)...)
		u.mu.Unlock()
	}
}

// beginFor runs Begin for testUser over data, hashed at 64 bytes.
func beginFor(t *testing.T, c *Client, auth *layoutv1.RelayAuthorization, data []byte, resume bool, moved map[int]uint64) (Begun, error) {
	t.Helper()
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		t.Fatal(err)
	}
	return c.Begin(context.Background(), auth, testUser, As{}, int64(len(data)), sum.DataHash[:], sum.Leaves, resume, moved)
}

// A fresh upload reserves the file and misses every chunk: the submit names
// the user and carries the relayer's authorization, and chunk 0's empty head
// means nothing is asked of the layout.
func TestBegin_AFreshUploadMissesEveryChunk(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	auth := testAuth(1_793_354_400)

	b, err := beginFor(t, c, auth, mkData(3*64+5), false, nil)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	want := Begun{Upload: Upload{FileID: 1, StartPos: 0, ChunkSize: 64, FileSize: 3*64 + 5, Capability: fakeCap(0, 4)},
		Chunks: 4, Missing: []ChunkRange{{0, 4}}}
	if !reflect.DeepEqual(b, want) {
		t.Fatalf("Begin = %+v, want %+v", b, want)
	}
	if sub := srv.lastSubmit(); sub.GetUser() != testUser || !proto.Equal(sub.GetAuthorization(), auth) {
		t.Errorf("submit = user %q, authorization %v; want the user and the authorization", sub.GetUser(), sub.GetAuthorization())
	}
	if n := srv.completeCallCount(); n != 0 {
		t.Errorf("complete calls = %d, want none for a fresh upload", n)
	}
}

// Content the user stores already is a dedup: nothing left, no reservation,
// no permission.
func TestBegin_ADedupLeavesNothingToDo(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: 42, ChunkSize: 64, Dedup: true}, nil
	})
	c := newTestClient(t, conn, insecureOpts)

	b, err := beginFor(t, c, nil, mkData(2*64), false, nil)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if want := (Begun{Upload: Upload{FileID: 42, ChunkSize: 64, FileSize: 2 * 64}, Chunks: 2, Dedup: true}); !reflect.DeepEqual(b, want) {
		t.Fatalf("Begin = %+v, want %+v", b, want)
	}
}

// A client that resumes says so, and the layout is asked which chunks are
// stored whatever chunk 0 holds: here part 0 was never sent, and its empty
// head would have the stored chunks 1 and 2 sent again.
func TestBegin_AResumeAsksTheLayoutWithChunkZeroMissing(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	data := mkData(5 * 64)
	storeChunk(s0, s1, data, 1, 1)
	storeChunk(s0, s1, data, 2, 2)
	resumeAt(srv, 0, 5)
	c := newTestClient(t, conn, insecureOpts)
	auth := testAuth(1_793_354_400)

	b, err := beginFor(t, c, auth, data, true, nil)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if want := []ChunkRange{{0, 1}, {3, 5}}; !reflect.DeepEqual(b.Missing, want) {
		t.Errorf("missing = %v, want %v", b.Missing, want)
	}
	if n := srv.completeCallCount(); n != 1 || !proto.Equal(srv.completeCallAt(0).GetAuthorization(), auth) {
		t.Errorf("complete calls = %d; want one probe carrying the authorization", n)
	}

	b, err = beginFor(t, c, nil, data, false, nil)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if want := []ChunkRange{{0, 5}}; !reflect.DeepEqual(b.Missing, want) {
		t.Errorf("without resume missing = %v, want %v: the empty head decides, as before", b.Missing, want)
	}
}

// The moved map puts a chunk where it moved: the probe asks for it there, so
// it is found and not sent again. Every chunk found stored completes the
// upload, which answers as a dedup that was completed.
func TestBegin_TheMovedMapFindsAChunkWhereItMoved(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	data := mkData(3 * 64)
	storeChunk(s0, s1, data, 0, 0)
	storeChunk(s0, s1, data, 1, 9) // chunk 1 moved to 9
	resumeAt(srv, 0, 3)
	c := newTestClient(t, conn, insecureOpts)

	b, err := beginFor(t, c, nil, data, false, map[int]uint64{1: 9})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if want := []ChunkRange{{2, 3}}; !reflect.DeepEqual(b.Missing, want) {
		t.Errorf("missing = %v, want %v", b.Missing, want)
	}
	if got := srv.completeCallAt(0).GetPositions(); !reflect.DeepEqual(got, []uint64{0, 9, 2}) {
		t.Errorf("the probe asked for %v, want chunk 1 at 9", got)
	}

	storeChunk(s0, s1, data, 2, 2)
	b, err = beginFor(t, c, nil, data, true, map[int]uint64{1: 9})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if !b.Dedup || !b.Completed || b.Missing != nil {
		t.Errorf("Begin with every chunk stored = %+v, want a completed dedup with nothing missing", b)
	}
}

// A moved map that does not fit the file is the client's error: a chunk the
// file does not have is refused before the layout is asked, and a position
// the layout never issued to the file by the layout's InvalidArgument.
func TestBegin_AMovedMapThatDoesNotFitIsInvalid(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	resumeAt(srv, 0, 3)
	srv.setOnComplete(func(req *layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		return nil, status.Errorf(codes.InvalidArgument, "position %d was not issued to file %d", req.Positions[1], req.FileId)
	})
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(3 * 64)

	if _, err := beginFor(t, c, nil, data, true, map[int]uint64{3: 9}); !errors.Is(err, ErrMovedInvalid) {
		t.Errorf("Begin with chunk 3 of 3 moved = %v, want ErrMovedInvalid", err)
	}
	if n := srv.completeCallCount(); n != 0 {
		t.Errorf("complete calls = %d, want none: the map is refused first", n)
	}
	_, err := beginFor(t, c, nil, data, true, map[int]uint64{1: 999})
	if !errors.Is(err, ErrMovedInvalid) || status.Code(err) != codes.InvalidArgument {
		t.Errorf("Begin with an unissued moved position = %v, want ErrMovedInvalid keeping the layout's refusal", err)
	}
}

// A probe whose answer is too large to receive (a large file mostly missing)
// leaves every chunk missing: the resume degrades to sending them all.
func TestBegin_AnAnswerTooLargeLeavesEveryChunkMissing(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	resumeAt(srv, 0, 3)
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		return nil, status.Error(codes.ResourceExhausted, "grpc: received message larger than max")
	})
	c := newTestClient(t, conn, insecureOpts)

	b, err := beginFor(t, c, nil, mkData(3*64), true, nil)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if want := []ChunkRange{{0, 3}}; !reflect.DeepEqual(b.Missing, want) {
		t.Errorf("missing = %v, want %v", b.Missing, want)
	}
}

// A completion that wins the race with a resume makes the layout refuse the
// submit, the file no longer pending; Begin submits once more, and the answer
// is the dedup the completed file now gets. Twice refused, it gives up.
func TestBegin_ACompletionWinningTheRaceIsSubmittedOnceMore(t *testing.T) {
	for _, tc := range []struct {
		name     string
		refusals int64
		dedup    bool
	}{{"once refused", 1, true}, {"twice refused", 2, false}} {
		t.Run(tc.name, func(t *testing.T) {
			_, s0, s1 := newStripes()
			conn, srv := startClusterConn(t, 64, s0, s1)
			var submits atomic.Int64
			srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
				if submits.Add(1) <= tc.refusals {
					return nil, status.Error(codes.FailedPrecondition, "file 7 is not pending")
				}
				return &layoutv1.SubmitUploadResponse{FileId: 7, ChunkSize: 64, Dedup: true}, nil
			})
			c := newTestClient(t, conn, insecureOpts)

			b, err := beginFor(t, c, nil, mkData(2*64), false, nil)
			if tc.dedup && (err != nil || !b.Dedup || b.FileID != 7) {
				t.Fatalf("Begin = %+v, %v; want the dedup of file 7", b, err)
			}
			if !tc.dedup && status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("Begin = %v, want the layout's FailedPrecondition", err)
			}
			if got := submits.Load(); got != 2 {
				t.Errorf("submits = %d, want 2", got)
			}
		})
	}
}

// Only that race is submitted again: a refusal the layout gives a reason for,
// an account out of funds here, is answered at once.
func TestBegin_ARefusalWithAReasonIsNotSubmittedAgain(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return nil, placement.RefuseAccount(codes.FailedPrecondition, "no_funds", 0, "https://console.example", "fake: refused, no_funds")
	})
	c := newTestClient(t, conn, insecureOpts)

	if _, err := beginFor(t, c, nil, mkData(2*64), false, nil); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("Begin = %v, want the account refusal", err)
	}
	if got := srv.submitCallCount(); got != 1 {
		t.Errorf("submits = %d, want 1", got)
	}
}

// A read of chunk 0's head that fails, the read deciding whether to ask the
// layout at all, still leaves every chunk missing: sending them again costs
// bytes, not correctness.
func TestBegin_AHeadThatCannotBeReadLeavesEveryChunkMissing(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true // chunk 0's head
	conn, srv := startClusterConn(t, 64, s0, s1)
	resumeAt(srv, 0, 3)
	c := newTestClient(t, conn, insecureOpts)

	b, err := beginFor(t, c, nil, mkData(3*64), false, nil)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if want := []ChunkRange{{0, 3}}; !reflect.DeepEqual(b.Missing, want) {
		t.Errorf("missing = %v, want %v", b.Missing, want)
	}
	if n := srv.completeCallCount(); n != 0 {
		t.Errorf("complete calls = %d, want none", n)
	}
}

// A probe its ctx ends, a client gone or a server draining, is ctx's error,
// not every chunk missing: the caller answers the end of its request.
func TestBegin_AProbeItsCtxEndsIsCtxsError(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	resumeAt(srv, 0, 3)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		cancel() // the caller goes away while the layout probes
		return nil, status.Error(codes.Unavailable, "layout restarting")
	})
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(3 * 64)
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		t.Fatal(err)
	}

	b, err := c.Begin(ctx, nil, testUser, As{}, int64(len(data)), sum.DataHash[:], sum.Leaves, true, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Begin = %+v, %v; want ctx's error", b, err)
	}
}

// A submit its ctx ends is ctx's error too, as a probe is: one Begin answers
// a caller gone away in one form, whichever call it was in.
func TestBegin_ASubmitItsCtxEndsIsCtxsError(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		cancel() // the caller goes away while the layout registers the upload
		return nil, status.Error(codes.Unavailable, "layout restarting")
	})
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(3 * 64)
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		t.Fatal(err)
	}

	b, err := c.Begin(ctx, nil, testUser, As{}, int64(len(data)), sum.DataHash[:], sum.Leaves, false, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Begin = %+v, %v; want ctx's error", b, err)
	}
}

// Any other failure of the probe is Begin's error, keeping the layout's
// status and refusal for the caller to answer: a file deleted meanwhile, a
// statement the layout no longer takes, the layout down past the
// control-plane wait. Every chunk missing would have the whole file sent
// again for nothing.
func TestBegin_AProbesOtherFailureIsBeginsError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		code   codes.Code
		reason layoutv1.RefusalReason
	}{
		{"a file deleted meanwhile", status.Error(codes.NotFound, "file 7 not found"), codes.NotFound, 0},
		{"a stale statement", layoutRefusalErr(codes.PermissionDenied, layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_EXPIRED),
			codes.PermissionDenied, layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_EXPIRED},
		{"the layout down past the wait", status.Error(codes.Unavailable, "layout restarting"), codes.Unavailable, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, s0, s1 := newStripes()
			conn, srv := startClusterConn(t, 64, s0, s1)
			resumeAt(srv, 0, 3)
			srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
				return nil, tc.err
			})
			opts := insecureOpts
			opts.ControlPlaneWait = 50 * time.Millisecond
			c := newTestClient(t, conn, opts)

			b, err := beginFor(t, c, nil, mkData(3*64), true, nil)
			if status.Code(err) != tc.code {
				t.Fatalf("Begin = %+v, %v; want the probe's %v", b, err, tc.code)
			}
			if r, _ := placement.RefusalOf(err); r.GetReason() != tc.reason {
				t.Errorf("refusal = %v, want %v", r.GetReason(), tc.reason)
			}
		})
	}
}

// headProbeAt runs a fresh Begin of three chunks whose answer reserves from
// position 100 with capability, the head holding DATA there, and returns the
// ticket the head's Read of 100 carried.
func headProbeAt(t *testing.T, capability []byte) []byte {
	t.Helper()
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	data := mkData(3 * 64)
	storeChunk(s0, s1, data, 0, 100)
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: 7, StartPos: 100, ChunkSize: 64, WriteCapability: capability}, nil
	})
	c := newTestClient(t, conn, insecureOpts)
	if _, err := beginFor(t, c, nil, data, false, nil); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	head := stripeOf(100, s0, s1)[0]
	if n := head.countAt("Read", 100); n != 1 {
		t.Fatalf("head read position 100 %d times, want one probe", n)
	}
	if n := srv.completeCallCount(); n != 1 {
		t.Errorf("complete calls = %d, want one: a head holding DATA asks the layout", n)
	}
	return head.ticketAt(100)
}

// A fresh upload's head probe reads its reservation with the reservation's
// write capability, which a secure node admits for its writer.
func TestBegin_AHeadProbeSendsTheReservationsCapability(t *testing.T) {
	if got := headProbeAt(t, []byte("cap-begin")); string(got) != "cap-begin" {
		t.Errorf("the head probe carried %q, want the reservation's capability cap-begin", got)
	}
}

// An insecure layout grants no capability: the head probe sends no ticket.
func TestBegin_AnInsecureHeadProbeSendsNoTicket(t *testing.T) {
	if got := headProbeAt(t, nil); len(got) != 0 {
		t.Errorf("the head probe carried %q, want no ticket", got)
	}
}

// testOwner is an account another uploader may name as an upload's owner.
const testOwner = "01930000-0000-7000-8000-00000000000a"

// An upload names the owner and the label it is made for (LB-25): the submit
// carries both, on UploadFileAs and on the relayer's Begin; UploadFile names
// neither, the caller's own unlabelled upload.
func TestUploadFileAsSendsOwnerAndLabel(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(3*64 + 5)
	as := As{Owner: testOwner, Label: []byte("zg-kv")}

	if _, _, err := c.UploadFileAs(context.Background(), testUser, bytes.NewReader(data), int64(len(data)), as); err != nil {
		t.Fatalf("UploadFileAs: %v", err)
	}
	if sub := srv.lastSubmit(); sub.GetOwner() != testOwner || string(sub.GetLabel()) != "zg-kv" {
		t.Errorf("UploadFileAs's submit = owner %q, label %q; want %q, %q", sub.GetOwner(), sub.GetLabel(), testOwner, "zg-kv")
	}

	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Begin(context.Background(), nil, testUser, as, int64(len(data)), sum.DataHash[:], sum.Leaves, false, nil); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if sub := srv.lastSubmit(); sub.GetOwner() != testOwner || string(sub.GetLabel()) != "zg-kv" {
		t.Errorf("Begin's submit = owner %q, label %q; want %q, %q", sub.GetOwner(), sub.GetLabel(), testOwner, "zg-kv")
	}

	if _, _, err := c.UploadFile(context.Background(), testUser, bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if sub := srv.lastSubmit(); sub.GetOwner() != "" || sub.GetLabel() != nil {
		t.Errorf("UploadFile's submit = owner %q, label %q; want neither", sub.GetOwner(), sub.GetLabel())
	}
}
