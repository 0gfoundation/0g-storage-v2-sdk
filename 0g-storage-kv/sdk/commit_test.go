package sdk_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// ended waits for the SDK to have ended every Commit stream it opened (the
// proxy counts them), so nothing holds the instance's handler or spool.
func (g *rig) ended(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); g.rec.OpenCommits() != 0; {
		if time.Now().After(deadline) {
			t.Fatalf("%d Commit streams still open: the SDK left them open", g.rec.OpenCommits())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Q-08, Q-21: an unknown reply — the proxy loses it after the instance
// decided — is an UnknownOutcomeError naming the record, and a Commit after
// it is refused, so it is never re-run.
func TestAnUnknownReplyNamesItsRecordAndIsNeverReRun(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("u"), []byte("unknown"))
	g.rec.LoseNextReply()
	var unknown *sdk.UnknownOutcomeError
	if _, err := tx.Commit(ctx); !errors.As(err, &unknown) || unknown.Record == 0 || !errors.Is(err, sdk.ErrUnknownOutcome) {
		t.Fatalf("Commit = %v, want an unknown outcome naming the record", err)
	}
	commits := g.last(t)
	if _, err := tx.Commit(ctx); err == nil || g.last(t) != commits {
		t.Fatal("a second Commit of an unknown outcome was sent, re-running it")
	}
}

// Q-08, Q-09, Q-21: a call that ends after uploaded — here by the caller's
// deadline while the proxy holds the reply — is an UnknownOutcomeError
// naming the record, never a bare DeadlineExceeded.
func TestACommitPastTheCallersDeadlineIsAnUnknownOutcome(t *testing.T) {
	g := newRig(t)
	tx, _ := g.c.Begin(context.Background())
	tx.Put(g.s, []byte("u"), []byte("1"))
	g.rec.HoldNextReply()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var unknown *sdk.UnknownOutcomeError
	if _, err := tx.Commit(ctx); !errors.As(err, &unknown) || unknown.Record == 0 {
		t.Fatalf("Commit past the caller's deadline = %v, want an unknown outcome naming the record", err)
	}
	if _, err := tx.Commit(context.Background()); err == nil {
		t.Fatal("a second Commit of an unknown outcome was sent, re-running it")
	}
}

// Q-08, Q-10: a put whose reader runs short fails the Commit before
// uploaded, naming the bytes missing: no record, nothing committed, so the
// next Commit goes through.
func TestAShortValueEndsTheStreamWithNoRecord(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("full"), []byte("spooled first"))
	tx.PutReader(g.s, []byte("short"), strings.NewReader("abc"), 10)
	_, err := tx.Commit(ctx)
	var unknown *sdk.UnknownOutcomeError
	if err == nil || !strings.Contains(err.Error(), "7 bytes short") || errors.As(err, &unknown) {
		t.Fatalf("Commit of a short value = %v, want one naming the 7 bytes missing", err)
	}
	if g.last(t) != 0 {
		t.Fatal("a Commit whose value ran short was decided")
	}
	g.ended(t)
	tx, _ = g.c.Begin(ctx)
	tx.Put(g.s, []byte("k"), []byte("v"))
	if n, err := tx.Commit(ctx); err != nil || n != 1 {
		t.Fatalf("the next Commit = %d, %v", n, err)
	}
}

// Q-10: a PutReader that yields more than its size, or fails past it,
// fails the Commit before uploaded, naming the size: never a prefix
// committed, no record, nothing decided, and the stream closed.
func TestAValueLongerThanItsSizeFailsTheCommit(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	broken := errors.New("broken pipe")
	for _, c := range []struct {
		r    io.Reader
		size uint64
		want string
	}{
		{strings.NewReader("abcdef"), 0, "more than its size, 0 bytes"},
		{strings.NewReader("abcdef"), 3, "more than its size, 3 bytes"},
		{io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(broken)), 3, "failed past its size, 3 bytes: broken pipe"},
	} {
		tx, _ := g.c.Begin(ctx)
		tx.PutReader(g.s, []byte("long"), c.r, c.size)
		_, err := tx.Commit(ctx)
		var unknown *sdk.UnknownOutcomeError
		if err == nil || !strings.Contains(err.Error(), c.want) || errors.As(err, &unknown) {
			t.Fatalf("Commit = %v, want one saying %q", err, c.want)
		}
		g.ended(t)
	}
	if g.last(t) != 0 {
		t.Fatal("a Commit whose value ran past its size was decided")
	}
}

// cancelling cancels its Commit's context at its first read, then yields r.
type cancelling struct {
	cancel context.CancelFunc
	r      io.Reader
}

func (c cancelling) Read(p []byte) (int, error) {
	c.cancel()
	return c.r.Read(p)
}

// Q-08, Q-09: a Commit its caller cancels before uploaded, while a value
// streams, returns Canceled with no record, and nothing is decided; one
// cancelled after the ack, once the layout decided (its reply hung:
// hang-reply), is an UnknownOutcomeError naming the record, never a bare
// Canceled, and the Resolve returns the commit.
func TestACancelledCommit(t *testing.T) {
	g := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	tx, _ := g.c.Begin(ctx)
	value := bytes.Repeat([]byte("v"), 3*kvlimits.MaxPartSize)
	tx.PutReader(g.s, []byte("k"), cancelling{cancel, bytes.NewReader(value)}, uint64(len(value)))
	_, err := tx.Commit(ctx)
	var unknown *sdk.UnknownOutcomeError
	if status.Code(err) != codes.Canceled || errors.As(err, &unknown) {
		t.Fatalf("Commit cancelled while its value streams = %v, want Canceled with no record", err)
	}
	g.ended(t)
	if last := g.last(t); last != 0 {
		t.Fatalf("%d decided, want none", last)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	tx, _ = g.c.Begin(ctx)
	tx.Put(g.s, []byte("k"), []byte("v"))
	g.i.HangReply()
	done := make(chan error, 1)
	go func() { _, err := tx.Commit(ctx); done <- err }()
	for deadline := time.Now().Add(10 * time.Second); g.last(t) != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the layout never decided the Commit")
		}
	}
	cancel()
	if err := <-done; !errors.As(err, &unknown) || unknown.Record == 0 {
		t.Fatalf("Commit cancelled after the ack = %v, want an unknown outcome naming the record", err)
	}
	if n, err := unknown.Resolve(context.Background()); err != nil || n != 1 {
		t.Fatalf("Resolve = %d, %v; want the commit, 1", n, err)
	}
}

// Q-10, Q-21: a PutReader that yields nothing where a part starts — empty, or
// ending on a part boundary short of its size — fails the Commit at once
// with the reader's error (never taken for the instance ending the
// stream), decides nothing, and closes the stream (the proxy sees it end).
func TestAReaderEndingWhereAPartStartsFailsTheCommit(t *testing.T) {
	for _, c := range []struct {
		name string
		data []byte
		size uint64
	}{
		{"empty", nil, 10},
		{"at a part boundary", make([]byte, kvlimits.MaxPartSize), 2 * kvlimits.MaxPartSize},
	} {
		g := newRig(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		tx, _ := g.c.Begin(ctx)
		tx.PutReader(g.s, []byte("r"), bytes.NewReader(c.data), c.size)
		start := time.Now()
		_, err := tx.Commit(ctx)
		cancel()
		var unknown *sdk.UnknownOutcomeError
		if err == nil || !strings.Contains(err.Error(), "short") || errors.As(err, &unknown) {
			t.Fatalf("%s: Commit = %v, want the reader's error", c.name, err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("%s: the Commit waited %v for an end the SDK never sent", c.name, time.Since(start))
		}
		if g.last(t) != 0 {
			t.Fatalf("%s: decided", c.name)
		}
		g.ended(t)
	}
}

// E-14, Q-08: a definite refusal of the first attempt after uploaded
// (fail-commit failed-precondition not-a-writer), which the instance
// settles by releasing the record, reaches the SDK as REFUSED naming
// NOT_A_WRITER: never an unknown outcome, never a re-run, and nothing
// decided.
func TestARefusalAfterUploadedIsRefused(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("k"), []byte("v"))
	refused := layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER
	g.i.FailCommit(codes.FailedPrecondition, refused)
	_, err := tx.Commit(ctx)
	var abort *sdk.AbortError
	if !errors.As(err, &abort) || abort.Outcome != kvv1.Outcome_OUTCOME_REFUSED || abort.Refusal.GetReason() != refused {
		t.Fatalf("Commit = %v, want REFUSED naming NOT_A_WRITER", err)
	}
	if r, ok := sdk.RefusalOf(err); !ok || r.GetReason() != refused {
		t.Fatalf("RefusalOf = %v, %v; want NOT_A_WRITER", r, ok)
	}
	if last := g.last(t); last != 0 {
		t.Fatalf("%d decisions, want none", last)
	}
}

// D9: a REFUSED reply's whole Refusal reaches the app on its AbortError and
// through RefusalOf: a first attempt refused for an account (fail-commit
// permission-denied account) carries the layout's Refusal, and the grounds,
// reset and console a reply carries (rewritten in, as the layout's
// CommitFloor gives them) come through untouched.
func TestARefusedAbortCarriesTheWholeRefusal(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	account := layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT
	refused := func() *sdk.AbortError {
		t.Helper()
		g.i.FailCommit(codes.PermissionDenied, account)
		tx, _ := g.c.Begin(ctx)
		tx.Put(g.s, []byte("k"), []byte("v"))
		_, err := tx.Commit(ctx)
		var abort *sdk.AbortError
		if !errors.As(err, &abort) || abort.Outcome != kvv1.Outcome_OUTCOME_REFUSED || abort.Refusal.GetReason() != account {
			t.Fatalf("Commit = %v, want REFUSED naming ACCOUNT", err)
		}
		if r, ok := sdk.RefusalOf(err); !ok || r != abort.Refusal {
			t.Fatalf("RefusalOf = %v, %v; want the abort's %v", r, ok, abort.Refusal)
		}
		return abort
	}
	if d := refused().Refusal; d.GetReason() != account || d.GetRetry() {
		t.Errorf("the abort's whole refusal = %v, want ACCOUNT, retry false", d)
	}
	whole := &layoutv1.Refusal{Reason: account, AccountReason: "no_funds", ResetsAt: 1764460800, ConsoleUrl: "https://console.example"}
	g.rec.RewriteNextCommit(func(e *kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent {
		if r := e.GetReply(); r != nil {
			r.Refusal = whole
		}
		return e
	})
	if d := refused().Refusal; !proto.Equal(d, whole) {
		t.Errorf("the abort's whole refusal = %v, want %v", d, whole)
	}
}

// Q-23: what a faulty instance could send after the ack — an event of no
// known kind, or a second uploaded naming another record — ends the call as
// a break does: an UnknownOutcomeError naming the record acknowledged, which
// the Resolve settles with the commit the instance made. Before uploaded,
// such an event is an error with no record, and nothing is decided.
func TestAnEventTheSDKDoesNotExpectEndsTheCall(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	other := &kvinstancev1.CommitEvent{Event: &kvinstancev1.CommitEvent_Uploaded{
		Uploaded: &kvinstancev1.CommitUploaded{Record: 999, Declaration: []byte("other")}}}
	for i, ev := range []*kvinstancev1.CommitEvent{{}, other} {
		g.rec.RewriteNextCommit(func(e *kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent {
			if e.GetReply() != nil {
				return ev
			}
			return e
		})
		tx, _ := g.c.Begin(ctx)
		tx.Put(g.s, []byte("k"), []byte("v"))
		_, err := tx.Commit(ctx)
		var unknown *sdk.UnknownOutcomeError
		if !errors.As(err, &unknown) || unknown.Record == 0 || unknown.Record == 999 {
			t.Fatalf("Commit answered %v after the ack = %v, want an unknown outcome naming its record", ev, err)
		}
		if n, err := unknown.Resolve(ctx); err != nil || n != uint64(i+1) {
			t.Fatalf("Resolve = %d, %v; want the commit the instance made, %d", n, err, i+1)
		}
	}
	g.rec.RewriteNextCommit(func(*kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent { return &kvinstancev1.CommitEvent{} })
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("j"), []byte("v"))
	var unknown *sdk.UnknownOutcomeError
	if _, err := tx.Commit(ctx); err == nil || errors.As(err, &unknown) {
		t.Fatalf("Commit answered no known event before uploaded = %v, want an error with no record", err)
	}
	g.ended(t)
	if last := g.last(t); last != 2 {
		t.Fatalf("%d decisions, want the 2 before", last)
	}
}

// Q-08, E-14: a REFUSED reply the instance settled by its release, lost on
// the way (the proxy), resolves to REFUSED naming the same reason: the
// release named it, and the record's tombstone keeps it. Nothing decided.
func TestALostRefusalResolvesNamingItsReason(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("k"), []byte("v"))
	refused := layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER
	g.i.FailCommit(codes.FailedPrecondition, refused)
	g.rec.LoseNextReply()
	var unknown *sdk.UnknownOutcomeError
	if _, err := tx.Commit(ctx); !errors.As(err, &unknown) {
		t.Fatalf("Commit with its REFUSED reply lost = %v, want an unknown outcome", err)
	}
	_, err := unknown.Resolve(ctx)
	var abort *sdk.AbortError
	if r, ok := sdk.RefusalOf(err); !errors.As(err, &abort) || abort.Outcome != kvv1.Outcome_OUTCOME_REFUSED || !ok || r.GetReason() != refused {
		t.Fatalf("Resolve = %v (RefusalOf %v, %v); want REFUSED naming NOT_A_WRITER", err, r, ok)
	}
	if last := g.last(t); last != 0 {
		t.Fatalf("%d decisions, want none", last)
	}
}

// Q-08, E-33: a resolve whose first attempt the layout refuses definitely
// (fail-commit failed-precondition not-a-writer: a layout failing before
// its idempotency check) after the record committed returns the commit:
// the release that follows never touches a committed record, and one more
// attempt reads the commit from the log.
func TestAResolveRefusedAfterItsRecordCommittedReturnsTheCommit(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("k"), []byte("v"))
	g.rec.LoseNextReply()
	var unknown *sdk.UnknownOutcomeError
	if _, err := tx.Commit(ctx); !errors.As(err, &unknown) {
		t.Fatalf("Commit with its reply lost = %v, want an unknown outcome", err)
	}
	g.i.FailCommit(codes.FailedPrecondition, layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER)
	if n, err := unknown.Resolve(ctx); err != nil || n != 1 {
		t.Fatalf("Resolve refused definitely after the commit = %d, %v; want the commit, 1", n, err)
	}
	if v, err := g.c.Get(ctx, g.s, []byte("k"), sdk.At(1)); err != nil || string(v.Value) != "v" {
		t.Fatalf("k at 1 = %+v, %v", v, err)
	}
}

// Q-08: Resolve re-sends the reads and writes in their original order with
// the declaration hash, and settles the outcome with the original answer:
// after a reply the proxy lost, and after the instance's own unknown reply
// (the layout's reply hung past the caller's 5 s deadline, far below the
// example's 30 s attempt timeout: the decide window and the hung attempt
// end retry_backoff before the deadline, so the Resolve runs after them).
func TestAnUnknownOutcomeIsResolvedNeverReRun(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.otherPut("k", "1")
	g.sync(t)
	if _, err := (&sdk.Txn{}).Resolve(ctx); err == nil {
		t.Fatal("Resolve with no unknown outcome")
	}
	tx, _ := g.c.Begin(ctx)
	if _, err := tx.Get(ctx, g.s, []byte("k")); err != nil {
		t.Fatal(err)
	}
	tx.Put(g.s, []byte("b"), []byte("2"))
	tx.Delete(g.s, []byte("a"))
	tx.PutReader(g.s, []byte("r"), strings.NewReader("abc"), 3)
	g.rec.LoseNextReply()
	if _, err := tx.Commit(ctx); !errors.Is(err, sdk.ErrUnknownOutcome) {
		t.Fatalf("Commit = %v, want an unknown outcome", err)
	}
	if n, err := tx.Resolve(ctx); err != nil || n != 2 {
		t.Fatalf("Resolve = %d, %v; want 2", n, err)
	}
	if _, err := tx.Resolve(ctx); err == nil {
		t.Fatal("Resolve of a settled outcome")
	}
	tx, _ = g.c.Begin(ctx)
	tx.Put(g.s, []byte("u"), []byte("1"))
	g.i.HangReply()
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := tx.Commit(short); !errors.Is(err, sdk.ErrUnknownOutcome) {
		t.Fatalf("a hung Commit = %v", err)
	}
	if n, err := tx.Resolve(ctx); err != nil || n != 3 {
		t.Fatalf("Resolve after a hung reply = %d, %v; want 3", n, err)
	}
}
