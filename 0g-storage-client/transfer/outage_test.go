package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"sync"
	"syscall"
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
//
// Its socket stays bound while it is down (#744): a listening socket that is
// shut down for reading stops listening, so connects are refused, but keeps
// a port it was bound to by number, so no other listener can take it before
// the fake listens on it again. Linux behaves so, and tests using the fake
// run only there; CI runs there.
type flakyFake struct {
	t    *testing.T
	f    *fakeUnit
	mu   sync.Mutex
	sock *os.File // the bound socket, for as long as the test runs
	addr string
	gs   *grpc.Server
	lis  *abortingListener
	done bool
}

func startFlakyFake(t *testing.T, f *fakeUnit) *flakyFake {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the flaky fake holds its port while down only on Linux")
	}
	sock, addr := bindLoopback(t)
	s := &flakyFake{t: t, f: f, sock: sock, addr: addr}
	s.up()
	t.Cleanup(func() {
		s.mu.Lock()
		s.done = true
		s.mu.Unlock()
		s.down()
		sock.Close()
	})
	return s
}

// bindLoopback binds a socket to a loopback port by number, which the
// socket keeps through any shutdown, and returns it with its address. The
// port is picked free and bound at once; when another process takes it in
// between, nothing has used it yet, so another is picked.
func bindLoopback(t *testing.T) (*os.File, string) {
	t.Helper()
	for range 10 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("flaky fake: pick a port: %v", err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		l.Close()
		syscall.ForkLock.RLock() // close-on-exec at once, as package net does
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
		if err == nil {
			syscall.CloseOnExec(fd)
		}
		syscall.ForkLock.RUnlock()
		if err != nil {
			t.Fatalf("flaky fake: socket: %v", err)
		}
		err = syscall.Bind(fd, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
		if errors.Is(err, syscall.EADDRINUSE) {
			syscall.Close(fd)
			continue
		}
		if err != nil {
			t.Fatalf("flaky fake: bind %d: %v", port, err)
		}
		return os.NewFile(uintptr(fd), "flaky fake"), fmt.Sprintf("127.0.0.1:%d", port)
	}
	t.Fatal("flaky fake: every port picked was taken before it was bound")
	return nil, ""
}

func (s *flakyFake) up() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done || s.gs != nil {
		return
	}
	if err := syscall.Listen(int(s.sock.Fd()), syscall.SOMAXCONN); err != nil {
		s.t.Errorf("flaky fake: listen %s: %v", s.addr, err)
		return
	}
	fl, err := net.FileListener(s.sock) // a duplicate of the socket
	if err != nil {
		s.t.Errorf("flaky fake: listener on %s: %v", s.addr, err)
		return
	}
	lis := &abortingListener{Listener: fl}
	gs := grpc.NewServer(grpc.MaxRecvMsgSize(layout.MaxMessageSize))
	storagev1.RegisterStorageUnitServer(gs, s.f)
	go func() { _ = gs.Serve(lis) }()
	s.gs, s.lis = gs, lis
}

// down stops listening, so connects are refused, and closes the server and
// its connections; the socket keeps the port. The connections are reset, as
// a crash resets them: one closed gracefully could leave a TIME_WAIT on the
// port, which keeps the socket from listening again.
func (s *flakyFake) down() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gs != nil {
		if err := syscall.Shutdown(int(s.sock.Fd()), syscall.SHUT_RD); err != nil {
			s.t.Errorf("flaky fake: stop listening on %s: %v", s.addr, err)
		}
		s.lis.abort()
		s.gs.Stop()
		s.gs, s.lis = nil, nil
	}
}

// abortingListener remembers the connections it accepts, so that abort can
// make their close a reset.
type abortingListener struct {
	net.Listener
	mu    sync.Mutex
	conns []*net.TCPConn
}

func (l *abortingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if tc, ok := c.(*net.TCPConn); ok {
		l.mu.Lock()
		l.conns = append(l.conns, tc)
		l.mu.Unlock()
	}
	return c, err
}

// abort makes closing each connection accepted so far send a reset.
func (l *abortingListener) abort() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		_ = c.SetLinger(0) // fails only for one already closed
	}
	l.conns = nil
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

// The fake keeps its address while it is down (#744): a dial is refused, as
// a crashed node's is, yet no other listener — another suite's, picking a
// free port — can take the port, so the fake always comes back on it.
func TestFlakyFake_HoldsItsAddressWhileDown(t *testing.T) {
	s := startFlakyFake(t, newFakeUnit(&seqClock{}))
	addr := s.endpoint()
	s.down()
	if c, err := net.Dial("tcp", addr); err == nil {
		c.Close()
		t.Fatalf("a dial to the fake while down connected")
	} else if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a dial to the fake while down = %v, want refused", err)
	}
	if thief, err := net.Listen("tcp", addr); err == nil {
		t.Cleanup(func() { thief.Close() })
		t.Errorf("another listener took %s while the fake was down", addr)
	}
	s.up()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("the fake did not come back on %s: %v", addr, err)
	}
	c.Close()
}

// A connection the fake served leaves no TIME_WAIT on its port when the
// fake goes down, whatever the client does: one would keep the held socket
// from listening again (#744). A bare TCP client that answers the fake's
// close with its own leaves one behind a close the fake made first.
func TestFlakyFake_ComesBackAfterAClientClosedLast(t *testing.T) {
	s := startFlakyFake(t, newFakeUnit(&seqClock{}))
	c, err := net.Dial("tcp", s.endpoint())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// HTTP/2's client preface and an empty SETTINGS frame: gRPC serves the
	// connection, as a transport the fake's Stop closes, once it has them.
	if _, err := c.Write([]byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n\x00\x00\x00\x04\x00\x00\x00\x00\x00")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err != nil { // the server's settings
		t.Fatalf("read the fake's preface: %v", err)
	}
	s.down()
	for buf := make([]byte, 512); err == nil; {
		_, err = c.Read(buf)
	}
	c.Close()
	time.Sleep(100 * time.Millisecond) // the close reaches the fake
	s.up()
	if c, err := net.Dial("tcp", s.endpoint()); err != nil {
		t.Errorf("the fake did not come back on %s: %v", s.endpoint(), err)
	} else {
		c.Close()
	}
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
