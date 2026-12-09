package transfer

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
)

// silencer is a TCP proxy to a unit whose silence makes every connection it
// carries swallow what is sent either way without closing — a path that
// black-holes, as to a host that lost power — while later connections pass.
type silencer struct {
	lis      net.Listener
	target   string
	accepted atomic.Int64

	mu    sync.Mutex
	muted []*atomic.Bool // one per connection carried
}

func startSilencer(t *testing.T, target string) *silencer {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &silencer{lis: lis, target: target}
	t.Cleanup(func() { _ = lis.Close() })
	go func() {
		for {
			c, err := lis.Accept()
			if err != nil {
				return
			}
			s.accepted.Add(1)
			u, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			t.Cleanup(func() { _ = c.Close(); _ = u.Close() })
			muted := new(atomic.Bool)
			s.mu.Lock()
			s.muted = append(s.muted, muted)
			s.mu.Unlock()
			go pipe(u, c, muted)
			go pipe(c, u, muted)
		}
	}()
	return s
}

// pipe copies from src to dst until either closes, dropping what it reads
// once muted.
func pipe(dst io.Writer, src io.Reader, muted *atomic.Bool) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 && !muted.Load() {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// silence mutes every connection carried so far.
func (s *silencer) silence() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.muted {
		m.Store(true)
	}
}

// A kept connection that goes silent mid-RPC — its path black-holes — is
// pinged, dropped when the ping goes unanswered, and dialed afresh: the write
// completes on the new connection within the chunk's retry window, where TCP
// alone would keep every retry on the dead one. It takes gRPC's 10s floor for a
// keepalive interval to show.
func TestUnitPool_ASilentConnectionIsDroppedAndRedialed(t *testing.T) {
	t.Parallel()
	f := newFakeUnit(&seqClock{})
	proxy := startSilencer(t, startFake(t, f))
	res := &fakeResolver{epoch: 1, replicas: []layout.NodeRef{{ProviderID: 1, Endpoint: proxy.lis.Addr().String()}}}
	p := newPoolOpts(t, Options{RPCTimeout: time.Second, RetryWindow: 25 * time.Second, RetryMaxBackoff: 100 * time.Millisecond})
	if err := chainWrite(context.Background(), p, res, 1, []byte("before")); err != nil {
		t.Fatalf("write: %v", err)
	}

	proxy.silence()
	start := time.Now()
	if err := chainWrite(context.Background(), p, res, 2, []byte("after")); err != nil {
		t.Fatalf("write over a silent connection failed after %v: %v", time.Since(start), err)
	}
	if _, ok := f.stored(2); !ok {
		t.Error("the write after the silence is not stored")
	}
	if got := proxy.accepted.Load(); got != 2 {
		t.Errorf("the proxy carried %d connections, want 2: the silent one, then the redial", got)
	}
	t.Logf("written %v after the silence", time.Since(start).Round(time.Millisecond))
}
