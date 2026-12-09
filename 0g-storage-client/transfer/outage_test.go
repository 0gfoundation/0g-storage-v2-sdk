package transfer

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// flakyFake hosts a fakeUnit at a fixed address that can go down — listener
// and connections closed, so a dial is refused as a crashed node's is — and
// come back on the same address, as a supervised restart does.
type flakyFake struct {
	t    *testing.T
	f    *fakeUnit
	mu   sync.Mutex
	addr string
	gs   *grpc.Server
	done bool
}

func startFlakyFake(t *testing.T, f *fakeUnit) *flakyFake {
	t.Helper()
	s := &flakyFake{t: t, f: f, addr: "127.0.0.1:0"}
	s.up()
	t.Cleanup(func() {
		s.mu.Lock()
		s.done = true
		s.mu.Unlock()
		s.down()
	})
	return s
}

func (s *flakyFake) up() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done || s.gs != nil {
		return
	}
	lis, err := net.Listen("tcp", s.addr)
	if err != nil {
		s.t.Errorf("flaky fake: listen %s: %v", s.addr, err)
		return
	}
	s.addr = lis.Addr().String()
	gs := grpc.NewServer(grpc.MaxRecvMsgSize(layout.MaxMessageSize))
	storagev1.RegisterStorageUnitServer(gs, s.f)
	go func() { _ = gs.Serve(lis) }()
	s.gs = gs
}

func (s *flakyFake) down() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gs != nil {
		s.gs.Stop()
		s.gs = nil
	}
}

// downFor takes the fake down now and brings it back after d.
func (s *flakyFake) downFor(d time.Duration) {
	s.down()
	time.AfterFunc(d, s.up)
}

func (s *flakyFake) endpoint() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// A replica refusing connections for a moment — a crashed node its supervisor
// restarts — is waited out: the write backs off and retries until it is back,
// instead of spending every retry in the first millisecond and failing the
// chunk. It commits soon after the replica is back: the connection is redialed
// at the retry pace, not gRPC's default (1s, then 1.6s more), which alone
// would hold this write until about 2.1s at the earliest.
func TestChainWrite_RidesOutABriefOutage(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	flaky := startFlakyFake(t, mid)
	res := &fakeResolver{epoch: 1, replicas: []layout.NodeRef{
		{ProviderID: 1, Endpoint: startFake(t, head)},
		{ProviderID: 2, Endpoint: flaky.endpoint()},
		{ProviderID: 3, Endpoint: startFake(t, tail)},
	}}
	p := newPoolOpts(t, Options{RetryBackoff: 20 * time.Millisecond, RetryMaxBackoff: 200 * time.Millisecond, RetryWindow: 5 * time.Second})
	ctx := context.Background()

	if err := chainWrite(ctx, p, res, 1, []byte("before")); err != nil {
		t.Fatalf("first write: %v", err)
	}
	const outage = 1200 * time.Millisecond
	flaky.downFor(outage)
	start := time.Now()
	payload := []byte("across the outage")
	if err := chainWrite(ctx, p, res, 2, payload); err != nil {
		t.Fatalf("a %v outage failed the write after %v: %v", outage, time.Since(start), err)
	}
	elapsed := time.Since(start)
	if elapsed < outage {
		t.Errorf("committed after %v, before the replica was back (%v)", elapsed, outage)
	}
	if elapsed > outage+800*time.Millisecond {
		t.Errorf("committed after %v, long after the replica was back at %v", elapsed, outage)
	}
	if got, ok := tail.stored(2); !ok || !bytes.Equal(got, payload) {
		t.Errorf("tail stored=%q ok=%v, want %q", got, ok, payload)
	}
}

// A non-retryable refusal fails the replica at once: no pause, however long
// the backoff, and no retry, however open the window.
func TestChainWrite_NoPauseAfterANonRetryableError(t *testing.T) {
	head := newFakeUnit(&seqClock{})
	head.writeCode = codes.Internal
	res := chainOf(t, 1, head)
	p := newPoolOpts(t, Options{RetryBackoff: time.Second, RetryWindow: 5 * time.Second})

	start := time.Now()
	err := chainWrite(context.Background(), p, res, 1, []byte("x"))
	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("want ErrNotCommitted, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("gave up after %v: it paused after a non-retryable error", elapsed)
	}
	if got := head.count("Write"); got != 1 {
		t.Errorf("head Write attempts = %d, want 1", got)
	}
}

// The retry window is the chunk's, not each attempt's: once a chunk has spent
// it on a down replica, its re-tokened attempts get only their
// RetriesPerReplica, so a stripe that stays down fails the chunk after about
// one window, not one window per attempt.
func TestUpload_RetryWindowIsPerChunk(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true
	s1[0].alwaysDown = true
	conn, _ := startClusterConn(t, 64, s0, s1)

	const window = 300 * time.Millisecond
	opts := insecureOpts
	opts.RetryWindow, opts.RetryBackoff, opts.RetryMaxBackoff, opts.ReTokenAttempts = window, 10*time.Millisecond, 10*time.Millisecond, 3
	start := time.Now()
	if _, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(64)), 64, opts); err == nil {
		t.Fatal("want an error with both heads down, got nil")
	}
	if elapsed := time.Since(start); elapsed > 2*window {
		t.Errorf("failed after %v: each of the 3 attempts had its own %v window", elapsed, window)
	}
}

// After a replica that could not be reached, the re-token waits a backoff: a
// fresh position on the same stripe would meet the same down node at once.
func TestUpload_ReTokenPausesAfterAnUnreachableReplica(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true // pos 0, the reservation, is on stripe 0
	conn, _ := startClusterConn(t, 64, s0, s1)

	const backoff = 100 * time.Millisecond
	opts := insecureOpts
	opts.RetryBackoff, opts.RetryMaxBackoff = backoff, backoff
	start := time.Now()
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(64)), 64, opts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	// Two pauses between the down head's three Writes, then one before the
	// re-token that lands the chunk on stripe 1.
	if elapsed := time.Since(start); elapsed < (DefaultRetriesPerReplica+1)*backoff {
		t.Errorf("committed at pos %v after %v: no pause before the re-token", m.Positions, elapsed)
	}
}

// A refusal no retry lifts — a full node — re-tokens at once, however long the
// backoff.
func TestUpload_ReTokensAtOnceAfterANodeFull(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysFull = true
	conn, _ := startClusterConn(t, 64, s0, s1)

	opts := insecureOpts
	opts.RetryBackoff = time.Second
	start := time.Now()
	if _, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(64)), 64, opts); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("committed after %v: it paused after a full node", elapsed)
	}
}
