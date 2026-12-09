package sdk_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"weak"

	"google.golang.org/protobuf/proto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// sync makes the instance apply the log's last commit.
func (g *rig) sync(t *testing.T) {
	t.Helper()
	if _, err := g.c.Get(context.Background(), g.s, []byte("-"), sdk.Fresh()); err != nil {
		t.Fatal(err)
	}
}

// Q-01: a transaction reads its own writes first, whatever was committed
// since its snapshot — a put, a delete, and a reader's write, which cannot
// be read back without consuming it — and a stored key at its snapshot.
// (The suite checks its read set on the wire.)
func TestATxnReadsItsOwnWritesFirst(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.otherPut("stored", "x")
	g.sync(t)
	tx, err := g.c.Begin(ctx)
	if err != nil || tx.Snapshot() != 1 {
		t.Fatalf("Begin = %v, %v", tx, err)
	}
	tx.Put(g.s, []byte("k"), []byte("first"))
	tx.Put(g.s, []byte("k"), []byte("mine"))
	tx.Delete(g.s, []byte("gone"))
	tx.PutReader(g.s, []byte("r"), strings.NewReader("abc"), 3)
	g.otherPut("k", "theirs")
	if v, err := tx.Get(ctx, g.s, []byte("k")); err != nil || !v.Found || string(v.Value) != "mine" {
		t.Fatalf("Get of an own put = %+v, %v", v, err)
	}
	if v, err := tx.Get(ctx, g.s, []byte("gone")); err != nil || v.Found {
		t.Fatalf("Get of an own delete = %+v, %v", v, err)
	}
	if _, err := tx.Get(ctx, g.s, []byte("r")); err == nil {
		t.Fatal("Get of an own reader write read it")
	}
	for range 2 {
		if v, err := tx.Get(ctx, g.s, []byte("stored")); err != nil || string(v.Value) != "x" {
			t.Fatalf("Get of a stored key = %+v, %v", v, err)
		}
	}
}

// Q-14: a transaction at snapshot 0, a fresh instance's, reads nothing
// from the instance (0 means the applied number on the wire): its Get and
// its scan send no request; a Get of its own reader write is an error. Not
// the suite's: an instance on a log others committed to begins above 0.
func TestATxnAtSnapshotZeroReadsNothing(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, err := g.c.Begin(ctx)
	if err != nil || tx.Snapshot() != 0 {
		t.Fatalf("Begin on an empty log = %v, %v", tx, err)
	}
	gets, scans := g.rec.Gets(), len(g.rec.Scans())
	if v, err := tx.Get(ctx, g.s, []byte("k")); err != nil || v.Found {
		t.Fatalf("Get at snapshot 0 = %+v, %v", v, err)
	}
	it := tx.Scan(ctx, g.s, sdk.ScanOptions{})
	if it.Next() || it.Err() != nil || g.rec.Gets() != gets || len(g.rec.Scans()) != scans {
		t.Fatalf("a scan at snapshot 0 = %v, after %d Gets and %d scans", it.Err(), g.rec.Gets()-gets, len(g.rec.Scans())-scans)
	}
	tx.PutReader(g.s, []byte("r"), strings.NewReader("abc"), 3)
	if _, err := tx.Get(ctx, g.s, []byte("r")); err == nil {
		t.Fatal("Get of an own reader write read it")
	}
}

// Q-02: an empty prefix or bound is none, as on the wire: a transaction's
// scan merges only its writes in the range the instance scans.
func TestATxnScanTakesAnEmptyPrefixOrBoundForNone(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	for _, k := range []string{"a", "m", "z"} {
		g.otherPut(k, "v")
	}
	g.sync(t)
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("b"), []byte("mine"))
	tx.Put(g.s, []byte("y"), []byte("mine"))
	for _, c := range []struct {
		o    sdk.ScanOptions
		want string
	}{
		{sdk.ScanOptions{Prefix: []byte{}, From: []byte("l"), To: []byte("n")}, "[m]"},
		{sdk.ScanOptions{From: []byte("l"), To: []byte{}}, "[m y z]"},
	} {
		var got []string
		it := tx.Scan(ctx, g.s, c.o)
		for it.Next() {
			got = append(got, string(it.Entry().Key))
		}
		if it.Err() != nil || fmt.Sprint(got) != c.want {
			t.Fatalf("a scan of %+v = %v, %v; want %s", c.o, got, it.Err(), c.want)
		}
	}
}

// Q-22: a Txn is single-use: once Commit returned, Commit, Get, Put,
// Delete and Scan on it are ErrTxnDone with no call to the instance, so a
// blind transaction committed once is never committed twice.
func TestATxnIsSingleUse(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("k"), []byte("v"))
	n, err := tx.Commit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	calls, gets, scans := len(g.rec.Calls()), g.rec.Gets(), len(g.rec.Scans())
	if _, err := tx.Commit(ctx); !errors.Is(err, sdk.ErrTxnDone) {
		t.Fatalf("a second Commit = %v, want ErrTxnDone", err)
	}
	if _, err := tx.Get(ctx, g.s, []byte("k")); !errors.Is(err, sdk.ErrTxnDone) {
		t.Fatalf("Get after Commit = %v", err)
	}
	if err := tx.Put(g.s, []byte("k"), []byte("w")); !errors.Is(err, sdk.ErrTxnDone) {
		t.Fatalf("Put after Commit = %v", err)
	}
	if err := tx.Delete(g.s, []byte("k")); !errors.Is(err, sdk.ErrTxnDone) {
		t.Fatalf("Delete after Commit = %v", err)
	}
	if it := tx.Scan(ctx, g.s, sdk.ScanOptions{}); it.Next() || !errors.Is(it.Err(), sdk.ErrTxnDone) {
		t.Fatalf("Scan after Commit = %v", it.Err())
	}
	g.ended(t)
	if len(g.rec.Calls()) != calls || g.rec.Gets() != gets || len(g.rec.Scans()) != scans {
		t.Fatalf("calls %d, Gets %d, scans %d reached the instance after the outcome",
			len(g.rec.Calls())-calls, g.rec.Gets()-gets, len(g.rec.Scans())-scans)
	}
	if last := g.last(t); last != n {
		t.Fatalf("the layout's last is %d, want the one commit %d", last, n)
	}
}

// Q-22: after an unknown outcome only Resolve remains, re-sending exactly
// what the first attempt sent (a Put after it is refused, and the two
// headers read alike); a reply marked unknown that names no record — the
// proxy clearing it, on the first attempt or a resolve — keeps the record
// the SDK holds, and a Resolve still settles it.
func TestAnUnknownOutcomeKeepsItsRecordAndOnlyResolves(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.otherPut("seen", "x")
	g.sync(t)
	clear := func(ev *kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent {
		if r := ev.GetReply(); r != nil {
			r.Unknown, r.Record = true, 0
		}
		return ev
	}
	tx, _ := g.c.Begin(ctx)
	if _, err := tx.Get(ctx, g.s, []byte("seen")); err != nil {
		t.Fatal(err)
	}
	tx.Put(g.s, []byte("k"), []byte("v"))
	g.rec.RewriteNextCommit(clear)
	var unknown *sdk.UnknownOutcomeError
	if _, err := tx.Commit(ctx); !errors.As(err, &unknown) || unknown.Record == 0 {
		t.Fatalf("Commit = %v, want an unknown outcome naming the uploaded record", err)
	}
	if err := tx.Put(g.s, []byte("late"), []byte("x")); !errors.Is(err, sdk.ErrTxnDone) {
		t.Fatalf("Put after an unknown outcome = %v", err)
	}
	g.rec.RewriteNextCommit(clear)
	if _, err := tx.Resolve(ctx); !errors.Is(err, sdk.ErrUnknownOutcome) {
		t.Fatalf("a resolve answered unknown = %v", err)
	}
	n, err := unknown.Resolve(ctx)
	if err != nil || n != 2 {
		t.Fatalf("Resolve = %d, %v; want the commit, 2", n, err)
	}
	hs := g.rec.Headers()
	first, last := hs[len(hs)-3], hs[len(hs)-1]
	if last.GetRecord() != unknown.Record || last.GetSnapshot() != first.GetSnapshot() || !proto.Equal(&kvinstancev1.CommitHeader{Reads: first.GetReads()}, &kvinstancev1.CommitHeader{Reads: last.GetReads()}) {
		t.Fatalf("the resolve's header %v; the first %v", last, first)
	}
	if v, err := g.c.Get(ctx, g.s, []byte("late"), sdk.At(n)); err != nil || v.Found {
		t.Fatalf("late = %+v, %v; want nothing of a Put after the outcome", v, err)
	}
}

// Q-22: an unknown outcome keeps its Txn for the Resolve, which sends the
// writes' keys and sizes alone, so the Txn holds no value or reader past
// its first attempt: a weak pointer to a PutReader's reader clears at a
// collection while the UnknownOutcomeError lives.
func TestAnUnknownOutcomeHoldsNoValueOrReader(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, _ := g.c.Begin(ctx)
	r := strings.NewReader("abc")
	held := weak.Make(r)
	tx.PutReader(g.s, []byte("r"), r, 3)
	r = nil
	g.rec.LoseNextReply()
	var unknown *sdk.UnknownOutcomeError
	if _, err := tx.Commit(ctx); !errors.As(err, &unknown) {
		t.Fatalf("Commit = %v, want an unknown outcome", err)
	}
	runtime.GC()
	if held.Value() != nil {
		t.Fatal("the unknown outcome still holds the PutReader's reader")
	}
	if n, err := unknown.Resolve(ctx); err != nil || n != 1 {
		t.Fatalf("Resolve = %d, %v; want 1", n, err)
	}
}
