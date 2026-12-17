package transfer

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
)

// Verified reads spread over the whole chain instead of all landing on the
// tail: any replica's bytes are as good as the tail's once they pass the
// chunk's check.
func TestChainRead_VerifiedReadsSpreadOverTheChain(t *testing.T) {
	clk := &seqClock{}
	units := []*fakeUnit{newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)}
	const n = 30
	for pos := uint64(0); pos < n; pos++ {
		for _, u := range units {
			u.store[pos] = []byte(fmt.Sprint("chunk ", pos))
		}
	}
	res := chainOf(t, 1, units...)
	p := newPool(t)

	for pos := uint64(0); pos < n; pos++ {
		want := []byte(fmt.Sprint("chunk ", pos))
		got, err := chainRead(context.Background(), p, res, pos, 0, func(b []byte) bool { return bytes.Equal(b, want) }, nil)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("pos %d: chainRead = %q, %v", pos, got, err)
		}
	}
	for i, u := range units {
		if got := u.count("Read"); got == 0 || got == n {
			t.Errorf("replica %d served %d of %d reads, want a share", i, got, n)
		}
	}
}

// posStartingAt returns a position whose verified read starts at replica k of
// a chain of r.
func posStartingAt(t *testing.T, k, r int) uint64 {
	t.Helper()
	for pos := uint64(0); pos < 1000; pos++ {
		if placement.FirstReplica(pos, r) == k {
			return pos
		}
	}
	t.Fatalf("no position starts at replica %d of %d", k, r)
	return 0
}

// A verified read that starts at a replica which is down, or which does not
// hold the chunk yet, is served by the next replica it asks.
func TestChainRead_SpreadReadFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		head func(*fakeUnit)
	}{
		{"head down", func(u *fakeUnit) { u.alwaysDown = true }},
		{"head EMPTY", func(*fakeUnit) {}},
		{"head serves other bytes", func(u *fakeUnit) { u.store[posStartingAt(t, 0, 3)] = []byte("other") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := &seqClock{}
			head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
			pos := posStartingAt(t, 0, 3)
			good := []byte("good")
			mid.store[pos], tail.store[pos] = good, good
			tc.head(head)
			res := chainOf(t, 1, head, mid, tail)

			got, err := chainRead(context.Background(), newPool(t), res, pos, 0, func(b []byte) bool { return bytes.Equal(b, good) }, nil)
			if err != nil || !bytes.Equal(got, good) {
				t.Fatalf("chainRead = %q, %v; want the chunk", got, err)
			}
			if head.count("Read") == 0 {
				t.Error("the read did not start at the head")
			}
			if n := mid.count("Read") + tail.count("Read"); n != 1 {
				t.Errorf("mid and tail Reads = %d, want 1 (the fallback)", n)
			}
		})
	}
}

// A first replica already sealed to a newer epoch does not hold up a verified
// read: another replica, still at the published epoch, serves it, with no
// wait for the layout to advance.
func TestChainRead_SpreadReadPastAHeadAheadOfTheEpoch(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	pos := posStartingAt(t, 0, 3)
	good := []byte("good")
	head.store[pos], mid.store[pos], tail.store[pos] = good, good, good
	head.minEpoch = 2
	res := chainOf(t, 1, head, mid, tail)

	got, err := chainRead(context.Background(), newPool(t), res, pos, 0, func(b []byte) bool { return bytes.Equal(b, good) }, nil)
	if err != nil || !bytes.Equal(got, good) {
		t.Fatalf("chainRead = %q, %v; want the chunk", got, err)
	}
	if n := mid.count("Read") + tail.count("Read"); head.count("Read") != 1 || n != 1 {
		t.Errorf("head Reads = %d, mid and tail Reads = %d; want the head asked once, then one other", head.count("Read"), n)
	}
	if n := res.refreshes(); n != 0 {
		t.Errorf("Refresh count = %d, want 0: the published epoch serves the read", n)
	}
}
