package sdk_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

const notAWriter = layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER

// Q-04: RunTxn stops at MaxAttempts.
func TestRunTxnStopsAtMaxAttempts(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	attempts := 0
	_, err := g.c.RunTxn(ctx, func(tx *sdk.Txn) error {
		attempts++
		if _, err := tx.Get(ctx, g.s, []byte("k")); err != nil {
			return err
		}
		g.otherPut("k", "again")
		tx.Put(g.s, []byte("j"), []byte("x"))
		return nil
	}, sdk.MaxAttempts(3))
	var abort *sdk.AbortError
	if !errors.As(err, &abort) || abort.Outcome != kvv1.Outcome_OUTCOME_CONFLICT || attempts != 3 {
		t.Fatalf("RunTxn = %v after %d attempts; want a conflict after 3", err, attempts)
	}
}

// Q-03: a conflict the layout found after the pre-check — the conflicting
// commit landed during the upload (on-upload put), so the instance has not
// applied it — is re-run at a snapshot holding that commit: the re-run
// reads it and commits on the second attempt, never a third at a stale
// snapshot.
func TestRunTxnReRunsALayoutConflictAtASnapshotHoldingIt(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.otherPut("k", "1")
	g.sync(t)
	attempts := 0
	n, err := g.c.RunTxn(ctx, func(tx *sdk.Txn) error {
		attempts++
		v, err := tx.Get(ctx, g.s, []byte("k"))
		if err != nil {
			return err
		}
		if attempts == 1 {
			g.i.OnUpload(kvexample.PutLine(g.s, []byte("k"), []byte("2")))
		}
		tx.Put(g.s, []byte("copy"), v.Value)
		return nil
	})
	if err != nil || attempts != 2 {
		t.Fatalf("RunTxn = %d, %v after %d attempts; want a commit after 2", n, err, attempts)
	}
	if v, _ := g.c.Get(ctx, g.s, []byte("copy"), sdk.At(n)); string(v.Value) != "2" {
		t.Fatalf("the re-run copied %q, want the conflicting commit's 2", v.Value)
	}
}

// Q-05: RunTxn returns REFUSED and unknown outcomes untouched, never
// re-running them. REFUSED comes as the real layout gives it: the
// operator's writer role revoked between the upload and the decision
// (on-upload revoke).
func TestRunTxnReturnsRefusalsAndUnknownOutcomesUntouched(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	attempts := 0
	_, err := g.c.RunTxn(ctx, func(tx *sdk.Txn) error {
		attempts++
		g.i.OnUpload(kvexample.RevokeLine(g.s))
		tx.Put(g.s, []byte("k"), []byte("v"))
		return nil
	})
	var abort *sdk.AbortError
	if !errors.As(err, &abort) || abort.Outcome != kvv1.Outcome_OUTCOME_REFUSED || attempts != 1 {
		t.Fatalf("RunTxn with its writer revoked mid-Commit = %v after %d attempts; want REFUSED after 1", err, attempts)
	}
	// Q-07: a REFUSED abort names the layout's reason, which RefusalOf reads.
	if r, ok := sdk.RefusalOf(err); abort.Refusal.GetReason() != notAWriter || !ok || r.GetReason() != notAWriter {
		t.Fatalf("the refusal names %v (RefusalOf %v, %v), want NOT_A_WRITER", abort.Refusal, r, ok)
	}
	if _, err := g.c.GrantWriter(ctx, g.s, g.op); err != nil {
		t.Fatal(err)
	}
	g.rec.LoseNextReply()
	attempts = 0
	_, err = g.c.RunTxn(ctx, func(tx *sdk.Txn) error { attempts++; tx.Put(g.s, []byte("k"), []byte("v")); return nil })
	if !errors.Is(err, sdk.ErrUnknownOutcome) || attempts != 1 {
		t.Fatalf("RunTxn with no answer = %v after %d attempts; want the unknown outcome after 1", err, attempts)
	}
	fnErr := errors.New("fn's own")
	if _, err := g.c.RunTxn(ctx, func(*sdk.Txn) error { return fnErr }); !errors.Is(err, fnErr) {
		t.Fatalf("RunTxn = %v, want fn's error", err)
	}
}

// Q-05, Q-08: an unknown outcome from RunTxn can be resolved through the
// error it returns, which keeps the transaction RunTxn ran: the original
// answer comes back, and nothing was run or decided twice.
func TestAnUnknownOutcomeFromRunTxnResolves(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.rec.LoseNextReply()
	attempts := 0
	_, err := g.c.RunTxn(ctx, func(tx *sdk.Txn) error { attempts++; tx.Put(g.s, []byte("k"), []byte("v")); return nil })
	var unknown *sdk.UnknownOutcomeError
	if !errors.As(err, &unknown) || attempts != 1 {
		t.Fatalf("RunTxn = %v after %d attempts; want an unknown outcome after 1", err, attempts)
	}
	n, err := unknown.Resolve(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Resolve = %d, %v; want the commit, 1", n, err)
	}
	if last := g.last(t); last != 1 {
		t.Fatalf("%d decisions, want 1", last)
	}
	if _, err := (&sdk.UnknownOutcomeError{Record: 7}).Resolve(ctx); err == nil {
		t.Fatal("an UnknownOutcomeError the SDK did not return resolved")
	}
}

// Q-06: after NEW_SEQUENCER, which names no commit, the re-run begins
// fresh, at a snapshot not below the layout's start mark.
func TestRunTxnReRunsANewSequencerAtAFreshSnapshot(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.otherPut("k", "1")
	g.sync(t)
	var snapshots []uint64
	_, err := g.c.RunTxn(ctx, func(tx *sdk.Txn) error {
		snapshots = append(snapshots, tx.Snapshot())
		if _, err := tx.Get(ctx, g.s, []byte("k")); err != nil {
			return err
		}
		if len(snapshots) == 1 {
			g.otherPut("a", "x")
			g.otherPut("b", "x")
			g.i.RaiseStartMark(3)
		}
		tx.Put(g.s, []byte("j"), []byte("x"))
		return nil
	})
	if err != nil || len(snapshots) != 2 || snapshots[0] != 1 || snapshots[1] < 3 {
		t.Fatalf("RunTxn = %v with snapshots %v; want a re-run at 3 or later", err, snapshots)
	}
}

// Q-06: after SNAPSHOT_TOO_OLD, which names no commit, the re-run begins
// fresh — its Begin asks for the layout's last, not for a commit — at a
// snapshot holding what committed meanwhile. The proxy rewrites the
// layout's conflict into it: the example's fake aborts SNAPSHOT_TOO_OLD
// only below an eviction mark, which no control line sets.
func TestRunTxnReRunsASnapshotTooOldAtAFreshSnapshot(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.otherPut("k", "1")
	g.sync(t)
	g.rec.RewriteNextCommit(func(ev *kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent {
		if r := ev.GetReply(); r != nil && r.Outcome == kvv1.Outcome_OUTCOME_CONFLICT {
			r.Outcome, r.ConflictCommit, r.ConflictStream, r.ConflictKey = kvv1.Outcome_OUTCOME_SNAPSHOT_TOO_OLD, 0, nil, nil
		}
		return ev
	})
	var snapshots []uint64
	_, err := g.c.RunTxn(ctx, func(tx *sdk.Txn) error {
		snapshots = append(snapshots, tx.Snapshot())
		if _, err := tx.Get(ctx, g.s, []byte("k")); err != nil {
			return err
		}
		if len(snapshots) == 1 {
			g.otherPut("k", "2")
		}
		tx.Put(g.s, []byte("j"), []byte("x"))
		return nil
	})
	var begins []*kvinstancev1.BeginRequest
	for _, c := range g.rec.Calls() {
		if b, ok := c.Request.(*kvinstancev1.BeginRequest); ok {
			begins = append(begins, b)
		}
	}
	rerun := begins[len(begins)-1]
	if err != nil || len(snapshots) != 2 || snapshots[1] < 2 || !rerun.GetFresh() || rerun.GetMinCommit() != 0 {
		t.Fatalf("RunTxn = %v with snapshots %v, the re-run's Begin %v; want a fresh re-run at 2 or later", err, snapshots, rerun)
	}
}

// Q-25: a Commit to a stream whose writer role the operator lost before it
// began fails before uploaded with the layout's status, as the submit
// refuses it: no record to resolve, RefusalOf reads NOT_A_WRITER, and
// RunTxn returns it untouched.
func TestARevokedWriterIsRefusedBeforeUploaded(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.i.Revoke(g.s)
	attempts := 0
	_, err := g.c.RunTxn(ctx, func(tx *sdk.Txn) error { attempts++; tx.Put(g.s, []byte("k"), []byte("v")); return nil })
	var unknown *sdk.UnknownOutcomeError
	if status.Code(err) != codes.PermissionDenied || errors.As(err, &unknown) || attempts != 1 {
		t.Fatalf("RunTxn after the revoke = %v after %d attempts; want PermissionDenied after 1", err, attempts)
	}
	if r, ok := sdk.RefusalOf(err); !ok || r.GetReason() != notAWriter {
		t.Fatalf("RefusalOf = %v, %v; want NOT_A_WRITER", r, ok)
	}
	if r, ok := sdk.RefusalOf(errors.New("kv: not a refusal")); ok {
		t.Fatalf("RefusalOf an error that is no refusal = %v", r)
	}
}

// Q-25: a stream call the layout refuses for a reason (fail-stream-call: a
// layout gate's NOT_A_WRITER on CreateStream) reaches the SDK with the
// layout's status, its Refusal passed on by the instance, which RefusalOf
// reads.
func TestRefusalOfReadsAStreamCallsRefusal(t *testing.T) {
	g := newRig(t)
	refused := layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER
	g.i.FailStreamCall(codes.FailedPrecondition, refused)
	_, err := g.c.CreateStream(context.Background(), "refused")
	if r, ok := sdk.RefusalOf(err); status.Code(err) != codes.FailedPrecondition || !ok || r.GetReason() != refused {
		t.Fatalf("CreateStream refused = %v (RefusalOf %v, %v); want FailedPrecondition naming NOT_A_WRITER", err, r, ok)
	}
}

// Q-23: what a faulty instance could send, through the proxy: an outcome
// value the SDK does not know (99) is an error naming it, never a commit
// or a retryable abort, and RunTxn returns it after one attempt; an
// admission ResourceExhausted and a halt's FailedPrecondition on Commit,
// before uploaded, come back as the instance's status, fn run once.
func TestRunTxnReturnsWhatAFaultyInstanceSends(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.rec.RewriteNextCommit(func(ev *kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent {
		if r := ev.GetReply(); r != nil {
			r.Outcome = 99
		}
		return ev
	})
	attempts := 0
	put := func(tx *sdk.Txn) error { attempts++; tx.Put(g.s, []byte("k"), []byte("v")); return nil }
	_, err := g.c.RunTxn(ctx, put)
	var abort *sdk.AbortError
	if err == nil || errors.As(err, &abort) || !strings.Contains(err.Error(), "99") || attempts != 1 {
		t.Fatalf("RunTxn answered outcome 99 = %v after %d attempts; want an error naming it after 1", err, attempts)
	}
	for _, code := range []codes.Code{codes.ResourceExhausted, codes.FailedPrecondition} {
		g.rec.FailNext(kvinstancev1.Instance_Commit_FullMethodName, status.New(code, "sdktest: the instance's"))
		attempts = 0
		if _, err := g.c.RunTxn(ctx, put); status.Code(err) != code || attempts != 1 {
			t.Fatalf("RunTxn = %v after %d attempts; want %v after 1", err, attempts, code)
		}
	}
}
