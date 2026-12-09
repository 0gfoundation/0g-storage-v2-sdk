package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A replica whose Read fails transiently is passed over at once: the next
// replica serves the chunk, and the first is not asked again.
func TestChainRead_ATransientFailureFailsOverAtOnce(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	pos := posStartingAt(t, 0, 3)
	good := []byte("good")
	head.store[pos], mid.store[pos], tail.store[pos] = good, good, good
	head.failReads = 1
	res := chainOf(t, 1, head, mid, tail)

	got, err := chainRead(context.Background(), newPool(t), res, pos, 0, func(b []byte) bool { return bytes.Equal(b, good) })
	if err != nil || !bytes.Equal(got, good) {
		t.Fatalf("chainRead = %q, %v; want the chunk", got, err)
	}
	if n := head.count("Read"); n != 1 {
		t.Errorf("head Reads = %d, want 1: the next replica serves at once", n)
	}
	if n := mid.count("Read") + tail.count("Read"); n != 1 {
		t.Errorf("mid and tail Reads = %d, want 1", n)
	}
}

// A replica whose Read failed transiently is asked again only after every
// other replica was asked once: here they hold nothing, and its second try
// serves.
func TestChainRead_ATransientFailureIsRetriedAfterTheOthers(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	pos := posStartingAt(t, 0, 3)
	good := []byte("good")
	head.store[pos], head.failReads = good, 1
	res := chainOf(t, 1, head, mid, tail)

	got, err := chainRead(context.Background(), newPool(t), res, pos, 0, func(b []byte) bool { return bytes.Equal(b, good) })
	if err != nil || !bytes.Equal(got, good) {
		t.Fatalf("chainRead = %q, %v; want the chunk", got, err)
	}
	if h, m, tl := head.count("Read"), mid.count("Read"), tail.count("Read"); h != 2 || m != 1 || tl != 1 {
		t.Errorf("Reads head %d, mid %d, tail %d; want 2, 1 and 1", h, m, tl)
	}
	if again := head.lastSeq("Read"); again < mid.firstSeq("Read") || again < tail.firstSeq("Read") {
		t.Error("the head was asked again before the others were asked")
	}
}

// equal is the check of a read whose chunk holds want.
func equal(want []byte) func([]byte) bool {
	return func(b []byte) bool { return bytes.Equal(b, want) }
}

// allAhead stores payload at pos on every unit, each sealed to epoch 2: a
// reconfiguration the resolver has not published yet.
func allAhead(pos uint64, payload []byte, units ...*fakeUnit) {
	for _, u := range units {
		u.minEpoch = 2 // reject epoch < 2
		u.store[pos] = append([]byte(nil), payload...)
	}
}

// All replicas down: the error names every endpoint tried.
func TestChainRead_AllDown_ErrorNamesEndpoints(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	head.alwaysDown = true
	mid.alwaysDown = true
	tail.alwaysDown = true
	const pos = uint64(9)
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	_, err := chainRead(context.Background(), p, res, pos, 0, equal([]byte("good")))
	if err == nil {
		t.Fatal("want error, got nil")
	}
	msg := err.Error()
	for i, name := range []string{"head", "mid", "tail"} {
		if !bytes.Contains([]byte(msg), []byte(res.replicas[i].Endpoint)) {
			t.Errorf("error %q should name %s endpoint %s", msg, name, res.replicas[i].Endpoint)
		}
	}
}

// No replica holds the chunk and the tail, the commit point, answers HOLE:
// the chunk is lost, ErrMissingChunk naming the position.
func TestChainRead_TailHole_MissingChunk(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const pos = uint64(5)
	tail.holes[pos] = true
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	_, err := chainRead(context.Background(), p, res, pos, 0, equal([]byte("good")))
	var mc ErrMissingChunk
	if !errors.As(err, &mc) {
		t.Fatalf("want ErrMissingChunk, got %v", err)
	}
	if mc.Pos != pos || mc.State != "ENTRY_STATE_HOLE" {
		t.Errorf("ErrMissingChunk = pos %d, %s; want pos %d, ENTRY_STATE_HOLE", mc.Pos, mc.State, pos)
	}
}

// Every replica rejects epoch 1 as WRONG_EPOCH; the resolver bumps to epoch 2
// on Refresh; chainRead restarts once and succeeds at the new epoch. Refresh
// is called exactly once.
func TestChainRead_WrongEpochRestart_Succeeds(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const pos = uint64(6)
	payload := []byte("epoch-bump")
	allAhead(pos, payload, head, mid, tail)
	res := chainOf(t, 1, head, mid, tail)
	res.bumpTo = 2 // Refresh advances the resolver to epoch 2
	p := newPool(t)

	got, err := chainRead(context.Background(), p, res, pos, 0, equal(payload))
	if err != nil {
		t.Fatalf("chainRead: unexpected error: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("chainRead = %q, want %q", got, payload)
	}
	if refreshes := res.refreshes(); refreshes != 1 {
		t.Errorf("Refresh count = %d, want 1", refreshes)
	}
}

// chainRead rides through a seal wave that publishes the new epoch only after
// several refreshes: the replicas accept only epoch 2, but the resolver
// reports the stale epoch 1 for the first two Refreshes before flipping to 2.
// The one-shot refresh-and-retry would fail; the epoch-wait loop polls until
// the layout lands and then serves the read. More than one Refresh proves the
// retry was not one-shot.
func TestChainRead_RidesThroughDelayedSwap(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const pos = uint64(6)
	payload := []byte("delayed-swap")
	allAhead(pos, payload, head, mid, tail)
	res := chainOf(t, 1, head, mid, tail)
	res.epochAfter = []uint64{1, 1, 2} // stale for two refreshes, then advance
	p := newPoolOpts(t, Options{EpochWaitTimeout: 200 * time.Millisecond, EpochWaitPoll: 10 * time.Millisecond})

	got, err := chainRead(context.Background(), p, res, pos, 0, equal(payload))
	if err != nil {
		t.Fatalf("chainRead: unexpected error: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("chainRead = %q, want %q", got, payload)
	}
	if refreshes := res.refreshes(); refreshes <= 1 {
		t.Errorf("Refresh count = %d, want > 1 (a one-shot refresh would have failed)", refreshes)
	}
}

// chainRead gives up when the epoch never advances, bounded by
// EpochWaitTimeout: it neither succeeds nor spins forever, and the error names
// the position and the stuck epoch.
func TestChainRead_EpochNeverAdvances_TimesOut(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const pos = uint64(9)
	payload := []byte("stuck")
	allAhead(pos, payload, head, mid, tail)
	res := chainOf(t, 1, head, mid, tail) // epochAfter/bumpTo unset: Refresh never advances
	p := newPoolOpts(t, Options{EpochWaitTimeout: 200 * time.Millisecond, EpochWaitPoll: 10 * time.Millisecond})

	start := time.Now()
	type readResult struct {
		payload []byte
		err     error
	}
	done := make(chan readResult, 1)
	go func() {
		payload, err := chainRead(context.Background(), p, res, pos, 0, equal(payload))
		done <- readResult{payload, err}
	}()

	select {
	case r := <-done:
		if r.err == nil {
			t.Fatal("want error when the epoch never advances, got nil")
		}
		msg := r.err.Error()
		if !strings.Contains(msg, fmt.Sprint(pos)) || !strings.Contains(msg, "epoch") {
			t.Errorf("error %q should name pos %d and the stuck epoch", msg, pos)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("chainRead spun past its wait budget instead of timing out")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("chainRead took %v, want to give up near EpochWaitTimeout (200ms)", elapsed)
	}
	if got := res.refreshes(); got <= 1 {
		t.Errorf("Refresh count = %d, want > 1 (polled the resolver while waiting)", got)
	}
}

// WRONG_EPOCH from a replica asked after the first (the tail, asked first, is
// down; mid is sealed to epoch 2) triggers Refresh and one whole-read
// restart: the epoch is chain-wide, not a per-replica property.
func TestChainRead_FallbackWrongEpoch_Restarts(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	tail.alwaysDown = true
	pos := posStartingAt(t, 2, 3)
	payload := []byte("fallback-epoch-bump")
	allAhead(pos, payload, mid)
	res := chainOf(t, 1, head, mid, tail)
	res.bumpTo = 2
	p := newPool(t)

	got, err := chainRead(context.Background(), p, res, pos, 0, equal(payload))
	if err != nil {
		t.Fatalf("chainRead: unexpected error: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("chainRead = %q, want %q", got, payload)
	}
	if refreshes := res.refreshes(); refreshes != 1 {
		t.Errorf("Refresh count = %d, want 1", refreshes)
	}
	// mid: epoch-1 Read rejected, epoch-2 Read served after the restart.
	if got := mid.count("Read"); got != 2 {
		t.Errorf("mid Read attempts = %d, want 2", got)
	}
}

// A replica serving bytes that fail the chunk's check is skipped like an
// unreachable one: the tail's mismatch moves the read on to the other replicas
// (mid holds the chunk, head nothing), and a mismatch is not retried — the same
// replica serves the same bytes.
func TestChainRead_TailMismatch_FallsBackToMid(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const pos = uint64(4)
	good := []byte("the bytes that were written")
	tail.store[pos] = bytes.Repeat([]byte{0xFF}, len(good))
	mid.store[pos] = append([]byte(nil), good...)
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	got, err := chainRead(context.Background(), p, res, pos, 0, func(b []byte) bool { return bytes.Equal(b, good) })
	if err != nil {
		t.Fatalf("chainRead: %v", err)
	}
	if !bytes.Equal(got, good) {
		t.Errorf("chainRead = %q, want %q", got, good)
	}
	if n := tail.count("Read"); n != 1 {
		t.Errorf("tail Read attempts = %d, want 1", n)
	}
	if n := mid.count("Read"); n != 1 {
		t.Errorf("mid Read attempts = %d, want 1", n)
	}
}

// When every replica serves bytes that fail the check, the error names each
// one and says why.
func TestChainRead_AllMismatch_NamesEveryReplica(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const pos = uint64(5)
	for _, u := range []*fakeUnit{head, mid, tail} {
		u.store[pos] = []byte("other bytes")
	}
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	_, err := chainRead(context.Background(), p, res, pos, 0, func([]byte) bool { return false })
	if err == nil {
		t.Fatal("chainRead accepted bytes that fail the check")
	}
	for i := range res.replicas {
		ep := res.replicas[i].Endpoint
		if !strings.Contains(err.Error(), ep+": bytes do not match the chunk's leaf hash") {
			t.Errorf("error %q should name %s and the mismatch", err, ep)
		}
	}
}

// ReadReplica audits one copy: the read goes to that provider alone, whatever
// position it is and whoever the tail is, and a copy that is missing or wrong
// is that copy's failure — the other replicas are never asked.
func TestChainRead_ReadReplica_ReadsThatCopyAlone(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const pos = uint64(4)
	good := []byte("the bytes that were written")
	for _, u := range []*fakeUnit{head, mid, tail} {
		u.store[pos] = append([]byte(nil), good...)
	}
	res := chainOf(t, 1, head, mid, tail)
	check := func(b []byte) bool { return bytes.Equal(b, good) }

	got, err := chainRead(context.Background(), newPoolOpts(t, Options{ReadReplica: 2}), res, pos, 0, check)
	if err != nil || !bytes.Equal(got, good) {
		t.Fatalf("chainRead from provider 2 = %q, %v; want the chunk", got, err)
	}
	if mid.count("Read") != 1 || len(head.methods()) != 0 || len(tail.methods()) != 0 {
		t.Fatalf("reads: head %v, mid %v, tail %v; want provider 2 (mid) alone", head.methods(), mid.methods(), tail.methods())
	}

	mid.store[pos] = bytes.Repeat([]byte{0xFF}, len(good))
	if _, err := chainRead(context.Background(), newPoolOpts(t, Options{ReadReplica: 2}), res, pos, 0, check); err == nil || !strings.Contains(err.Error(), "provider 2") {
		t.Fatalf("a wrong copy at provider 2: err = %v, want its failure, not another replica's bytes", err)
	}
	delete(mid.store, pos)
	if _, err := chainRead(context.Background(), newPoolOpts(t, Options{ReadReplica: 2}), res, pos, 0, check); err == nil || !strings.Contains(err.Error(), "EMPTY") {
		t.Fatalf("a missing copy at provider 2: err = %v, want it named", err)
	}
	if len(head.methods()) != 0 || len(tail.methods()) != 0 {
		t.Fatalf("a failed audit read fell back: head %v, tail %v", head.methods(), tail.methods())
	}
	if _, err := chainRead(context.Background(), newPoolOpts(t, Options{ReadReplica: 9}), res, pos, 0, check); err == nil || !strings.Contains(err.Error(), "holds no copy") {
		t.Fatalf("a provider outside the chain: err = %v, want that it holds no copy", err)
	}
}
