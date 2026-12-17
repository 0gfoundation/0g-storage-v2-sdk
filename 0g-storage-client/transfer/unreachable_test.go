package transfer

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
)

// startingAt returns n positions whose verified read starts at replica k of
// a chain of r.
func startingAt(t *testing.T, k, r, n int) []uint64 {
	t.Helper()
	var out []uint64
	for pos := uint64(0); len(out) < n && pos < 10000; pos++ {
		if placement.FirstReplica(pos, r) == k {
			out = append(out, pos)
		}
	}
	if len(out) < n {
		t.Fatalf("fewer than %d positions start at replica %d of %d", n, k, r)
	}
	return out
}

// storeAll stores the same chunk at every position on every unit.
func storeAll(chunk []byte, positions []uint64, units ...*fakeUnit) {
	for _, pos := range positions {
		for _, u := range units {
			u.store[pos] = chunk
		}
	}
}

// readEach reads each position, verified against chunk, failing the test on
// an error.
func readEach(t *testing.T, p *fileOp, res Resolver, chunk []byte, positions ...uint64) {
	t.Helper()
	for _, pos := range positions {
		got, err := chainRead(context.Background(), p, res, pos, 0, func(b []byte) bool { return bytes.Equal(b, chunk) }, nil)
		if err != nil || !bytes.Equal(got, chunk) {
			t.Fatalf("pos %d: chainRead = %q, %v; want the chunk", pos, got, err)
		}
	}
}

// A node a read could not reach is asked after the other replicas by every
// read of the pool: the chunks that start at a node which never answers
// cost one deadline in all, not one each.
func TestChainRead_ANodeThatNeverAnsweredIsAskedLast(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	positions := startingAt(t, 0, 3, 4)
	good := []byte("good")
	storeAll(good, positions, head, mid, tail)
	head.silent = true
	res := chainOf(t, 1, head, mid, tail)
	const deadline = 200 * time.Millisecond
	p := newPoolOpts(t, Options{RPCTimeout: deadline})

	start := time.Now()
	readEach(t, p, res, good, positions...)
	if n := head.count("Read"); n != 1 {
		t.Errorf("head Reads = %d, want 1: asked by the first chunk starting at it", n)
	}
	if took := time.Since(start); took > 3*deadline {
		t.Errorf("%d chunks starting at a node that never answers took %v, want about one %v deadline", len(positions), took, deadline)
	}
}

// Asked last, never skipped: a node remembered unreachable that answers again
// still serves a chunk no other replica holds, asked after both found it
// EMPTY.
func TestChainRead_ANodeAskedLastServesWhatOnlyItHolds(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	positions := startingAt(t, 0, 3, 2)
	good := []byte("good")
	storeAll(good, positions[:1], mid, tail)
	storeAll(good, positions, head)
	head.silent = true
	res := chainOf(t, 1, head, mid, tail)
	p := newPoolOpts(t, Options{RPCTimeout: 200 * time.Millisecond})

	readEach(t, p, res, good, positions[0])
	head.setSilent(false)
	readEach(t, p, res, good, positions[1])
	pos := positions[1]
	if h, m, tl := head.countAt("Read", pos), mid.countAt("Read", pos), tail.countAt("Read", pos); h != 1 || m != 1 || tl != 1 {
		t.Errorf("Reads of the chunk only the head holds: head %d, mid %d, tail %d; want 1 each, the head last", h, m, tl)
	}
}

// The memory lasts UnreachableCooldown: within it the other replicas serve the
// chunks that start at the node, and past it the node is asked in its turn
// again.
func TestChainRead_ANodeIsAskedInItsTurnAgainAfterTheCooldown(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	positions := startingAt(t, 0, 3, 3)
	good := []byte("good")
	storeAll(good, positions, head, mid, tail)
	head.silent = true
	res := chainOf(t, 1, head, mid, tail)
	const cooldown = 500 * time.Millisecond
	p := newPoolOpts(t, Options{RPCTimeout: 200 * time.Millisecond, UnreachableCooldown: cooldown})

	readEach(t, p, res, good, positions[0])
	head.setSilent(false)
	readEach(t, p, res, good, positions[1])
	if n := head.countAt("Read", positions[1]); n != 0 {
		t.Errorf("head asked %d times within the cooldown, want none: the others serve", n)
	}
	time.Sleep(cooldown)
	readEach(t, p, res, good, positions[2])
	if n := head.countAt("Read", positions[2]); n != 1 {
		t.Errorf("head asked %d times past the cooldown, want once: it serves in its turn, first", n)
	}
}

// A node that answers a read is forgotten at once: the next chunk that starts
// at it asks it first, well within the cooldown.
func TestChainRead_ANodeThatAnswersIsForgotten(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	positions := startingAt(t, 0, 3, 3)
	good := []byte("good")
	storeAll(good, positions, head)
	storeAll(good, []uint64{positions[0], positions[2]}, mid, tail)
	head.silent = true
	res := chainOf(t, 1, head, mid, tail)
	p := newPoolOpts(t, Options{RPCTimeout: 200 * time.Millisecond})

	readEach(t, p, res, good, positions[0])
	head.setSilent(false)
	readEach(t, p, res, good, positions[1:]...)
	if n := mid.countAt("Read", positions[2]) + tail.countAt("Read", positions[2]); n != 0 {
		t.Errorf("mid and tail asked %d times for a chunk starting at the head, want none: the head served, first", n)
	}
}

// A negative UnreachableCooldown turns the memory off: every chunk that
// starts at a node that never answers asks it first.
func TestChainRead_ANegativeCooldownRemembersNothing(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	positions := startingAt(t, 0, 3, 2)
	good := []byte("good")
	storeAll(good, positions, head, mid, tail)
	head.silent = true
	res := chainOf(t, 1, head, mid, tail)
	p := newPoolOpts(t, Options{RPCTimeout: 100 * time.Millisecond, UnreachableCooldown: -1})

	readEach(t, p, res, good, positions...)
	if n := head.count("Read"); n != len(positions) {
		t.Errorf("head Reads = %d, want %d: one per chunk starting at it", n, len(positions))
	}
}

// The replica a read asks first is the one whose stale epoch waits for the
// others: with the head remembered unreachable, a chunk that starts at it
// asks the tail first, and the tail sealed ahead of the published epoch
// leaves the head to serve it, with no wait for the layout.
func TestChainRead_AStaleEpochFromTheReplicaAskedFirstWaitsForTheOthers(t *testing.T) {
	clk := &seqClock{}
	head, tail := newFakeUnit(clk), newFakeUnit(clk)
	positions := startingAt(t, 0, 2, 2)
	good := []byte("good")
	storeAll(good, positions, head, tail)
	head.silent = true
	res := chainOf(t, 1, head, tail)
	p := newPoolOpts(t, Options{RPCTimeout: 200 * time.Millisecond, EpochWaitTimeout: 200 * time.Millisecond, EpochWaitPoll: 10 * time.Millisecond})

	readEach(t, p, res, good, positions[0])
	head.setSilent(false)
	tail.mu.Lock()
	tail.minEpoch = 2
	tail.mu.Unlock()
	readEach(t, p, res, good, positions[1])
	if n := res.refreshes(); n != 0 {
		t.Errorf("Refresh count = %d, want 0: the head serves at the published epoch", n)
	}
}
