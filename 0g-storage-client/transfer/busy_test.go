package transfer

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
)

// A copy that answers NODE_BUSY is asked once, not retried, and the read moves
// on at once: another copy serves it.
func TestChainRead_BusyCopyIsAskedOnce(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	pos := posStartingAt(t, 0, 3)
	good := []byte("good")
	head.store[pos], mid.store[pos], tail.store[pos] = good, good, good
	head.busy = true
	res := chainOf(t, 1, head, mid, tail)

	got, err := chainRead(context.Background(), newPool(t), res, pos, 0, func(b []byte) bool { return bytes.Equal(b, good) })
	if err != nil || !bytes.Equal(got, good) {
		t.Fatalf("chainRead = %q, %v; want the chunk", got, err)
	}
	if n := head.count("Read"); n != 1 {
		t.Errorf("busy head Reads = %d, want 1: a busy node is not retried", n)
	}
	if n := mid.count("Read") + tail.count("Read"); n != 1 {
		t.Errorf("mid and tail Reads = %d, want 1: the next copy serves it", n)
	}
}

// The reads a busy copy turns away spread over the other copies instead of all
// landing on the tail.
func TestChainRead_BusySpillSpreadsOverTheChain(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const n = 90
	for pos := range uint64(n) {
		for _, u := range []*fakeUnit{head, mid, tail} {
			u.store[pos] = []byte(fmt.Sprint("chunk ", pos))
		}
	}
	head.busy = true
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	served := map[*fakeUnit]int{}
	for pos := range uint64(n) {
		want := []byte(fmt.Sprint("chunk ", pos))
		if got, err := chainRead(context.Background(), p, res, pos, 0, func(b []byte) bool { return bytes.Equal(b, want) }); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("pos %d: chainRead = %q, %v", pos, got, err)
		}
		served[[]*fakeUnit{head, mid, tail}[placement.FirstReplica(pos, 3)]]++
	}
	// What the head turned away is what mid and tail served beyond their own.
	spilled := head.count("Read")
	toMid, toTail := mid.count("Read")-served[mid], tail.count("Read")-served[tail]
	if spilled == 0 || toMid+toTail != spilled {
		t.Fatalf("head turned away %d reads, mid and tail took %d and %d", spilled, toMid, toTail)
	}
	if toMid == 0 || toTail == 0 {
		t.Errorf("the head's %d turned-away reads went %d to mid, %d to the tail; want both a share", spilled, toMid, toTail)
	}
}

// A chain whose every copy is busy is waited out: the read is tried again after
// a pause and served once a copy frees.
func TestChainRead_AllBusyIsTriedAgainAfterAPause(t *testing.T) {
	clk := &seqClock{}
	units := []*fakeUnit{newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)}
	const pos = uint64(7)
	good := []byte("good")
	for _, u := range units {
		u.store[pos], u.busyReads = good, 1
	}
	res := chainOf(t, 1, units...)
	const pause = 50 * time.Millisecond
	p := newPoolOpts(t, Options{RetryBackoff: pause})

	start := time.Now()
	got, err := chainRead(context.Background(), p, res, pos, 0, func(b []byte) bool { return bytes.Equal(b, good) })
	if err != nil || !bytes.Equal(got, good) {
		t.Fatalf("chainRead = %q, %v; want the chunk once a copy frees", got, err)
	}
	if elapsed := time.Since(start); elapsed < pause {
		t.Errorf("served after %v, want a pause of at least %v first", elapsed, pause)
	}
	// Every copy once, then the first again.
	if n := units[placement.FirstReplica(pos, 3)].count("Read"); n != 2 {
		t.Errorf("first copy Reads = %d, want 2", n)
	}
	if n := units[0].count("Read") + units[1].count("Read") + units[2].count("Read"); n != 4 {
		t.Errorf("Reads = %d, want 4", n)
	}
}

// The wait is bounded: a chain that stays busy fails the read once its retries
// are spent (no retry window here), naming every copy and why.
func TestChainRead_StaysBusyFailsAfterItsRetries(t *testing.T) {
	clk := &seqClock{}
	units := []*fakeUnit{newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)}
	const pos = uint64(7)
	for _, u := range units {
		u.store[pos], u.busy = []byte("good"), true
	}
	res := chainOf(t, 1, units...)

	_, err := chainRead(context.Background(), newPool(t), res, pos, 0, func([]byte) bool { return true })
	if err == nil {
		t.Fatal("chainRead served a chunk no copy would")
	}
	for i, u := range units {
		if n := u.count("Read"); n != 1+DefaultRetriesPerReplica {
			t.Errorf("replica %d Reads = %d, want %d: once per try", i, n, 1+DefaultRetriesPerReplica)
		}
		if ep := res.replicas[i].Endpoint; !strings.Contains(err.Error(), ep+": rpc error: code = ResourceExhausted desc = node busy") {
			t.Errorf("error %q should name %s as busy", err, ep)
		}
	}
}

// Only busy copies are waited for: a copy that answered for good (here, bytes
// failing the check) makes a read with the others busy fail at once.
func TestChainRead_BusyBesideAnAnswerIsNotWaitedFor(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const pos = uint64(7)
	head.store[pos], mid.store[pos], tail.store[pos] = []byte("other"), []byte("good"), []byte("good")
	mid.busy, tail.busy = true, true
	res := chainOf(t, 1, head, mid, tail)

	if _, err := chainRead(context.Background(), newPool(t), res, pos, 0, func(b []byte) bool { return string(b) == "good" }); err == nil {
		t.Fatal("chainRead served a chunk no copy would")
	}
	for name, u := range map[string]*fakeUnit{"head": head, "mid": mid, "tail": tail} {
		if n := u.count("Read"); n != 1 {
			t.Errorf("%s Reads = %d, want 1: no second try", name, n)
		}
	}
}

// An audit read (ReadReplica) waits out its one copy being busy too, rather
// than failing the copy for it; no other replica is asked.
func TestChainRead_ReadReplicaWaitsOutItsBusyCopy(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	const pos = uint64(4)
	good := []byte("good")
	head.store[pos], mid.store[pos], tail.store[pos] = good, good, good
	mid.busyReads = 1
	res := chainOf(t, 1, head, mid, tail)

	got, err := chainRead(context.Background(), newPoolOpts(t, Options{ReadReplica: 2}), res, pos, 0, func(b []byte) bool { return bytes.Equal(b, good) })
	if err != nil || !bytes.Equal(got, good) {
		t.Fatalf("chainRead from provider 2 = %q, %v; want the chunk", got, err)
	}
	if mid.count("Read") != 2 || len(head.methods()) != 0 || len(tail.methods()) != 0 {
		t.Fatalf("reads: head %v, mid %v, tail %v; want provider 2 (mid) alone, twice", head.methods(), mid.methods(), tail.methods())
	}
}
