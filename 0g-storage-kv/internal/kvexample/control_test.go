package kvexample

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// writable creates a stream of the operator's (the creator CreateStream
// names) and makes the operator its writer.
func writable(t *testing.T, c kvinstancev1.InstanceClient) [16]byte {
	t.Helper()
	ctx := context.Background()
	info, err := c.CreateStream(ctx, &kvinstancev1.CreateStreamRequest{Name: t.Name()})
	if err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	m := &kvinstancev1.MemberRequest{Stream: info.GetStream(), PrincipalId: info.GetCreatorPrincipal()}
	if _, err := c.GrantWriter(ctx, m); err != nil {
		t.Fatalf("GrantWriter: %v", err)
	}
	return [16]byte(info.GetStream())
}

// get is key's value at commit at, or nil when it is not found.
func get(t *testing.T, c kvinstancev1.InstanceClient, s [16]byte, key string, at uint64) []byte {
	t.Helper()
	parts, err := c.Get(context.Background(), &kvinstancev1.GetRequest{Stream: s[:], Key: []byte(key), At: at})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	head, err := parts.Recv()
	if err != nil || !head.GetFound() {
		return nil
	}
	value := []byte{}
	for p, err := parts.Recv(); err == nil; p, err = parts.Recv() {
		value = append(value, p.GetData()...)
	}
	return value
}

// commit runs one Commit as the SDK does: the header, a put of key = value
// in s, end; the uploaded event acknowledged; the reply.
func commit(ctx context.Context, conn grpc.ClientConnInterface, h *kvinstancev1.CommitHeader, s [16]byte, key, value string) (*kvinstancev1.CommitReply, error) {
	call, err := kvinstancev1.NewInstanceClient(conn).Commit(ctx)
	if err != nil {
		return nil, err
	}
	w := &kvinstancev1.CommitWrite{Stream: s[:], Key: []byte(key), Size: uint64(len(value))}
	for _, p := range []*kvinstancev1.CommitPart{
		{Part: &kvinstancev1.CommitPart_Header{Header: h}},
		{Part: &kvinstancev1.CommitPart_Write{Write: w}},
		{Part: &kvinstancev1.CommitPart_Data{Data: []byte(value)}},
		{Part: &kvinstancev1.CommitPart_End{End: &kvinstancev1.CommitEnd{}}},
	} {
		if err := call.Send(p); err != nil {
			return nil, err
		}
	}
	for {
		ev, err := call.Recv()
		if err != nil {
			return nil, err
		}
		if u := ev.GetUploaded(); u != nil {
			ack := &kvinstancev1.CommitAck{Record: u.GetRecord()}
			if err := call.Send(&kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Ack{Ack: ack}}); err != nil {
				return nil, err
			}
			continue
		}
		return ev.GetReply(), call.CloseSend()
	}
}

// Q-20: put lands another committer's commit at the fake layout, which the
// instance reads after a fresh Begin.
func TestPutCommitsAsAnotherCommitter(t *testing.T) {
	i := Start(t)
	c := kvinstancev1.NewInstanceClient(i.Conn())
	s := writable(t, c)
	i.Put(s, []byte("k"), []byte("theirs"))
	b, err := c.Begin(context.Background(), &kvinstancev1.BeginRequest{Fresh: true})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if got := get(t, c, s, "k", b.GetSnapshot()); string(got) != "theirs" {
		t.Fatalf("k = %q at %d, want theirs", got, b.GetSnapshot())
	}
}

// Q-20: revoke takes the operator's writer role: its next Commit to the
// stream is refused at the upload, naming NOT_A_WRITER.
func TestRevokeRefusesTheNextCommit(t *testing.T) {
	i := Start(t)
	s := writable(t, kvinstancev1.NewInstanceClient(i.Conn()))
	i.Revoke(s)
	_, err := commit(context.Background(), i.Conn(), &kvinstancev1.CommitHeader{}, s, "k", "v")
	r, ok := placement.RefusalOf(err)
	if status.Code(err) != codes.PermissionDenied || !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER {
		t.Fatalf("Commit after revoke: %v, want PermissionDenied naming NOT_A_WRITER", err)
	}
}

// Q-20: raise-start-mark, as a layout restart: a transaction that read at a
// snapshot below the mark aborts NEW_SEQUENCER.
func TestRaiseStartMarkAbortsAStaleRead(t *testing.T) {
	i := Start(t)
	c := kvinstancev1.NewInstanceClient(i.Conn())
	s := writable(t, c)
	i.Put(s, []byte("k"), []byte("1"))
	b, err := c.Begin(context.Background(), &kvinstancev1.BeginRequest{Fresh: true})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	i.RaiseStartMark(b.GetSnapshot() + 1)
	h := &kvinstancev1.CommitHeader{
		Snapshot: b.GetSnapshot(),
		Reads:    []*kvinstancev1.ReadSet{{Stream: s[:], Keys: [][]byte{[]byte("k")}}},
	}
	r, err := commit(context.Background(), i.Conn(), h, s, "j", "x")
	if err != nil || r.GetOutcome() != kvv1.Outcome_OUTCOME_NEW_SEQUENCER {
		t.Fatalf("a stale read's Commit: %v, %v; want NEW_SEQUENCER", r, err)
	}
}

// Q-20: PutLine and RevokeLine spell the lines the example reads.
func TestLinesAreSpelledAsTheExampleReadsThem(t *testing.T) {
	s := [16]byte{0xab, 1}
	if got, want := PutLine(s, []byte("k"), []byte{0, 0xff}), "put ab010000000000000000000000000000 6b 00ff"; got != want {
		t.Fatalf("PutLine = %q, want %q", got, want)
	}
	if got, want := RevokeLine(s), "revoke ab010000000000000000000000000000"; got != want {
		t.Fatalf("RevokeLine = %q, want %q", got, want)
	}
}

// Q-20: on-upload runs its line once, during the next upload: the put
// lands as 1 before the Commit decides 2, and the next Commit is 3.
func TestOnUploadRunsItsLineOnceDuringTheNextUpload(t *testing.T) {
	i := Start(t)
	s := writable(t, kvinstancev1.NewInstanceClient(i.Conn()))
	i.OnUpload(PutLine(s, []byte("k"), []byte("theirs")))
	for _, want := range []uint64{2, 3} {
		r, err := commit(context.Background(), i.Conn(), &kvinstancev1.CommitHeader{}, s, "j", "x")
		if err != nil || r.GetOutcome() != kvv1.Outcome_OUTCOME_COMMITTED || r.GetCommit() != want {
			t.Fatalf("Commit: %v, %v; want committed as %d", r, err, want)
		}
	}
}

// Q-20: hang-reply: the next Commit decides and its reply never comes, so
// the instance answers unknown, naming the record, within the caller's
// deadline; a fresh Begin shows the decision.
func TestHangReplyHoldsTheNextCommitsReply(t *testing.T) {
	i := Start(t)
	c := kvinstancev1.NewInstanceClient(i.Conn())
	s := writable(t, c)
	i.HangReply()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r, err := commit(ctx, i.Conn(), &kvinstancev1.CommitHeader{}, s, "k", "v")
	if err != nil || !r.GetUnknown() || r.GetRecord() == 0 {
		t.Fatalf("a hung reply's Commit: %v, %v; want unknown, naming the record", r, err)
	}
	b, err := c.Begin(context.Background(), &kvinstancev1.BeginRequest{Fresh: true})
	if err != nil || b.GetSnapshot() != 1 {
		t.Fatalf("Begin: %v, %v; want the decided commit 1", b, err)
	}
}

// Q-20: fail-commit fails the next Commit attempt, undecided, with its code
// and, unless UNSPECIFIED, a layout Refusal of its reason: a definite
// refusal the instance settles by releasing the record, REFUSED naming it.
// The example reads every code and reason as FailCommit spells them.
func TestFailCommitFailsTheNextAttempt(t *testing.T) {
	i := Start(t)
	s := writable(t, kvinstancev1.NewInstanceClient(i.Conn()))
	for _, reason := range []layoutv1.RefusalReason{
		layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER,
		layoutv1.RefusalReason_REFUSAL_REASON_UNSPECIFIED,
	} {
		i.FailCommit(codes.FailedPrecondition, reason)
		r, err := commit(context.Background(), i.Conn(), &kvinstancev1.CommitHeader{}, s, "k", "v")
		if err != nil || r.GetOutcome() != kvv1.Outcome_OUTCOME_REFUSED || r.GetRefusal().GetReason() != reason {
			t.Fatalf("Commit after fail-commit %v: %v, %v; want REFUSED naming it", reason, r, err)
		}
	}
	for c := codes.Canceled; c <= codes.Unauthenticated; c++ {
		i.FailCommit(c, layoutv1.RefusalReason_REFUSAL_REASON_UNSPECIFIED)
	}
	for _, r := range slices.Sorted(maps.Keys(layoutv1.RefusalReason_name))[1:] {
		i.FailCommit(codes.FailedPrecondition, layoutv1.RefusalReason(r))
	}
}

// Q-20: fail-stream-call fails the next stream call with its code and,
// unless UNSPECIFIED, a layout Refusal of its reason, acting on nothing:
// the call after it creates the stream.
func TestFailStreamCallFailsTheNextStreamCall(t *testing.T) {
	i := Start(t)
	c := kvinstancev1.NewInstanceClient(i.Conn())
	ctx := context.Background()
	refused := layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER
	i.FailStreamCall(codes.FailedPrecondition, refused)
	_, err := c.CreateStream(ctx, &kvinstancev1.CreateStreamRequest{Name: "s"})
	if r, ok := placement.RefusalOf(err); status.Code(err) != codes.FailedPrecondition || !ok || r.GetReason() != refused {
		t.Fatalf("CreateStream after fail-stream-call: %v, want FailedPrecondition naming NOT_A_WRITER", err)
	}
	if _, err := c.CreateStream(ctx, &kvinstancev1.CreateStreamRequest{Name: "s"}); err != nil {
		t.Fatalf("the next CreateStream: %v", err)
	}
}

// Q-20: other makes stream calls as OtherAddress: offered the operator's
// stream, it takes it on, makes the operator an admin and offers the
// stream back, as GetStream shows.
func TestAsOtherMakesStreamCallsAsAnotherAddress(t *testing.T) {
	i := Start(t)
	c := kvinstancev1.NewInstanceClient(i.Conn())
	ctx := context.Background()
	info, err := c.CreateStream(ctx, &kvinstancev1.CreateStreamRequest{Name: "s"})
	if err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	s, op := [16]byte(info.GetStream()), info.GetCreatorPrincipal()
	if _, err := c.OfferOwnership(ctx, &kvinstancev1.OfferRequest{Stream: s[:], ToAccount: OtherAddress}); err != nil {
		t.Fatalf("OfferOwnership: %v", err)
	}
	i.AsOther("accept", s, "")
	i.AsOther("grant-admin", s, op)
	i.AsOther("offer", s, op)
	got, err := c.GetStream(ctx, &kvinstancev1.StreamRequest{Stream: s[:]})
	if err != nil || got.GetOwnerAccount() != OtherAddress || got.GetPendingAccount() != op || !slices.Contains(got.GetAdmins(), op) {
		t.Fatalf("GetStream = %v, %v; want %s its owner, the operator its admin and offered it", got, err, OtherAddress)
	}
}

// Q-20: a line the example refuses fails the test, naming the example's
// why.
func TestARefusedLineFailsTheTest(t *testing.T) {
	st := &stubT{TB: t}
	i := Start(st)
	done := make(chan struct{})
	go func() {
		defer close(done)
		i.OnUpload("bogus")
	}()
	<-done
	if !strings.Contains(st.failed, `unknown line "bogus"`) {
		t.Fatalf("the refused line failed the test with %q", st.failed)
	}
}

// stubT records a test's failure instead of failing it, ending the
// goroutine that failed as Fatalf does.
type stubT struct {
	testing.TB
	failed string
}

func (s *stubT) Fatalf(format string, args ...any) {
	s.failed = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
