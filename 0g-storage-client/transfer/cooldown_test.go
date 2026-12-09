package transfer

import (
	"bytes"
	"context"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// startClusterWithFlaky is startClusterConn with stripe 0's head served by a
// flakyFake, which can go down and come back on its address.
func startClusterWithFlaky(t *testing.T, s0, s1 [3]*fakeUnit) (*grpc.ClientConn, *fakeLayout, *flakyFake) {
	t.Helper()
	flaky := startFlakyFake(t, s0[0])
	srv := &fakeLayout{epoch: 7, chunkSize: 64, units: [][]*fakeUnit{s0[:], s1[:]}, stripes: [][]string{
		{flaky.endpoint(), startFake(t, s0[1]), startFake(t, s0[2])},
		{startFake(t, s1[0]), startFake(t, s1[1]), startFake(t, s1[2])},
	}}
	return serveLayout(t, srv), srv, flaky
}

// reTokenFrom makes the fake layout re-token at start, start+step, ...: a
// step of 2 keeps every re-token on one stripe, as a layout steering
// re-tokens off a node it marked down does.
func reTokenFrom(srv *fakeLayout, start, step uint64) {
	var next atomic.Uint64
	next.Store(start)
	srv.setOnNextTokens(func(*layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
		pos := next.Add(step) - step
		return &layoutv1.NextTokensResponse{StartPos: pos, Epoch: 7, WriteCapability: fakeCap(pos, 1)}, nil
	})
}

// writePart writes chunks [from, to) of data, a file at reservation 0, cut at
// 64 bytes, through c.
func writePart(t *testing.T, c *Client, data []byte, from, to int) (Written, error) {
	t.Helper()
	up := Upload{FileID: 7, ChunkSize: 64, FileSize: int64(len(data))}
	return c.WriteChunks(context.Background(), nil, up, from, leavesOf(t, data, 64), bytes.NewReader(partOf(data, 64, from, to)))
}

// A replica that stops answering for less than the retry window, a restart,
// costs no re-token: the chunks on its stripes wait it out, and the chunks
// after it are written to it as ever.
func TestWriteCooldown_AReplicaBackWithinTheRetryWindowCostsNoReToken(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv, flaky := startClusterWithFlaky(t, s0, s1)
	srv.nextStart.Store(1000)
	opts := insecureOpts
	opts.RetryWindow, opts.RetryBackoff, opts.RetryMaxBackoff = 2*time.Second, 20*time.Millisecond, 100*time.Millisecond
	c := newTestClient(t, conn, opts)
	data := mkData(6 * 64)

	flaky.downFor(400 * time.Millisecond)
	if w, err := writePart(t, c, data, 0, 4); err != nil || w.Moved != nil {
		t.Fatalf("a part across the restart = %+v, %v; want every chunk at its position", w, err)
	}
	if w, err := writePart(t, c, data, 4, 6); err != nil || w.Moved != nil {
		t.Fatalf("a part after the restart = %+v, %v; want every chunk at its position", w, err)
	}
	if n := srv.tokenCalls.Load(); n != 0 {
		t.Errorf("re-tokens = %d, want none", n)
	}
}

// The reads' memory of a node they could not reach is theirs: it orders
// reads and never sends a write elsewhere.
func TestWriteCooldown_AReadsFailureNeverReTokensAWrite(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.nextStart.Store(1000)
	opts := insecureOpts
	opts.RPCTimeout = 200 * time.Millisecond
	c := newTestClient(t, conn, opts)
	pos := uint64(100)
	for placement.FirstReplica(pos, 3) != 0 { // a stripe 0 position whose read starts at the head
		pos += 2
	}
	good := []byte("good")
	storeAll(good, []uint64{pos}, s0[0], s0[1], s0[2])
	s0[0].setSilent(true)
	readEach(t, c.pool.op(64), c.resolver(), good, pos)
	_, replicas, err := c.resolver().Resolve(context.Background(), pos)
	if err != nil {
		t.Fatal(err)
	}
	c.pool.mu.Lock()
	_, remembered := c.pool.unreachable[replicas[0]]
	c.pool.mu.Unlock()
	if !remembered {
		t.Fatal("the read did not find the head unreachable")
	}

	if w, err := writePart(t, c, mkData(4*64), 0, 4); err != nil || w.Moved != nil {
		t.Fatalf("WriteChunks = %+v, %v; want every chunk at its position", w, err)
	}
	if n := srv.tokenCalls.Load(); n != 0 {
		t.Errorf("re-tokens = %d, want none: a read's failure is not a write's", n)
	}
}

// A replica a chunk gives up on, unanswered after its retries, makes the
// chunks after it whose chains hold it re-token at once instead of waiting it
// out each: here every even position's chain does.
func TestWriteCooldown_AReplicaGivenUpOnMakesTheNextChunksReTokenAtOnce(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true
	conn, srv := startClusterConn(t, 64, s0, s1)
	reTokenFrom(srv, 101, 2)
	const backoff = 200 * time.Millisecond
	opts := insecureOpts
	opts.UploadConcurrency, opts.RetryBackoff, opts.RetryMaxBackoff = 1, backoff, backoff
	c := newTestClient(t, conn, opts)

	start := time.Now()
	w, err := writePart(t, c, mkData(5*64), 0, 5)
	if err != nil {
		t.Fatalf("WriteChunks: %v", err)
	}
	if want := map[int]uint64{0: 101, 2: 103, 4: 105}; !reflect.DeepEqual(w.Moved, want) {
		t.Errorf("moved = %v, want %v", w.Moved, want)
	}
	if got, want := s0[0].count("Write"), 1+DefaultRetriesPerReplica; got != want || s0[0].countAt("Write", 0) != want {
		t.Errorf("the down head got %d Writes, want %d, all chunk 0's", got, want)
	}
	if took := time.Since(start); took > 5*backoff {
		t.Errorf("took %v: chunks 2 and 4 waited out the head, as chunk 0 did in about %v", took, 3*backoff)
	}
}

// A chunk re-tokens at once only once: its later attempts write as ever, the
// cooling replica's included, and it still re-tokens at most ReTokenAttempts
// - 1 times.
func TestWriteCooldown_AChunkSkipsACoolingReplicaOnce(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true
	conn, srv := startClusterConn(t, 64, s0, s1)
	reTokenFrom(srv, 100, 2) // every re-token lands on the down head's stripe
	opts := insecureOpts
	opts.ReTokenAttempts = 3
	c := newTestClient(t, conn, opts)

	if _, err := writePart(t, c, mkData(64), 0, 1); err == nil {
		t.Fatal("WriteChunks onto a stripe whose head stays down succeeded")
	}
	if n := srv.tokenCalls.Load(); n != 2 {
		t.Errorf("re-tokens = %d, want ReTokenAttempts - 1 = 2", n)
	}
	for pos, want := range map[uint64]int{0: 1 + DefaultRetriesPerReplica, 100: 0, 102: 1 + DefaultRetriesPerReplica} {
		if got := s0[0].countAt("Write", pos); got != want {
			t.Errorf("the down head got %d Writes of pos %d, want %d", got, pos, want)
		}
	}
}

// A replica that answers a write leaves the cooldown at once: the chunks
// after it are written to it again.
func TestWriteCooldown_AReplicaThatAnswersAWriteLeavesIt(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true
	conn, srv := startClusterConn(t, 64, s0, s1)
	var next atomic.Uint64
	next.Store(100)
	srv.setOnNextTokens(func(*layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
		s0[0].mu.Lock()
		s0[0].alwaysDown = false // the head is back once chunk 0 gave up on it
		s0[0].mu.Unlock()
		pos := next.Add(2) - 2
		return &layoutv1.NextTokensResponse{StartPos: pos, Epoch: 7, WriteCapability: fakeCap(pos, 1)}, nil
	})
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(3 * 64)

	if w, err := writePart(t, c, data, 0, 1); err != nil || !reflect.DeepEqual(w.Moved, map[int]uint64{0: 102}) {
		t.Fatalf("chunk 0 = %+v, %v; want it moved past the skip to 102", w, err)
	}
	if w, err := writePart(t, c, data, 2, 3); err != nil || w.Moved != nil {
		t.Fatalf("chunk 2 = %+v, %v; want it at its position: the head answered", w, err)
	}
	if n := srv.tokenCalls.Load(); n != 2 {
		t.Errorf("re-tokens = %d, want chunk 0's 2", n)
	}
}

// The write cooldown ends UnreachableCooldown after the chunk gave up: a
// replica back by then is written with no skip, though no write found it
// back.
func TestWriteCooldown_EndsAfterUnreachableCooldown(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true
	conn, srv := startClusterConn(t, 64, s0, s1)
	reTokenFrom(srv, 101, 2) // off the down head's stripe
	const cooldown = 300 * time.Millisecond
	opts := insecureOpts
	opts.UnreachableCooldown = cooldown
	c := newTestClient(t, conn, opts)
	data := mkData(3 * 64)

	if w, err := writePart(t, c, data, 0, 1); err != nil || !reflect.DeepEqual(w.Moved, map[int]uint64{0: 101}) {
		t.Fatalf("chunk 0 = %+v, %v; want it moved off the down head", w, err)
	}
	s0[0].mu.Lock()
	s0[0].alwaysDown = false
	s0[0].mu.Unlock()
	time.Sleep(cooldown)
	if w, err := writePart(t, c, data, 2, 3); err != nil || w.Moved != nil {
		t.Fatalf("chunk 2 after the cooldown = %+v, %v; want it at its position", w, err)
	}
	if n := srv.tokenCalls.Load(); n != 1 {
		t.Errorf("re-tokens = %d, want chunk 0's one", n)
	}
}

// A refresh to a layout that no longer names a cooling replica drops it from
// the write cooldown, as it closes its connection.
func TestWriteCooldown_ARefreshDropsAReplicaTheLayoutNoLongerNames(t *testing.T) {
	clk, s0, s1 := newStripes()
	s0[0].alwaysDown = true
	conn, srv := startClusterConn(t, 64, s0, s1)
	reTokenFrom(srv, 101, 2)
	c := newTestClient(t, conn, insecureOpts)
	cooling := func() int {
		c.pool.mu.Lock()
		defer c.pool.mu.Unlock()
		return len(c.pool.cooling)
	}

	if _, err := writePart(t, c, mkData(64), 0, 1); err != nil || cooling() != 1 {
		t.Fatalf("WriteChunks = %v with %d replicas cooling; want the down head cooling", err, cooling())
	}
	replacement := newFakeUnit(clk)
	srv.replaceNode(0, 0, replacement, startFake(t, replacement))
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if n := cooling(); n != 0 {
		t.Errorf("%d replicas cooling after the refresh, want none", n)
	}
}
