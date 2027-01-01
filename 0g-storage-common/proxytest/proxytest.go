// Package proxytest is a TCP proxy for tests, whose connections can go
// silent: what is sent on them, either way, is lost without an error, as when
// the far end's host lost power or the path to it black-holes.
package proxytest

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
)

// Proxy carries TCP connections to one target.
type Proxy struct {
	lis      net.Listener
	accepted atomic.Int64

	mu    sync.Mutex
	muted []*atomic.Bool // one per connection carried
}

// Start is a proxy to target, host:port, until the test ends.
func Start(t testing.TB, target string) *Proxy {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	p := &Proxy{lis: lis}
	t.Cleanup(func() { _ = lis.Close() })
	go func() {
		for {
			c, err := lis.Accept()
			if err != nil {
				return
			}
			p.accepted.Add(1)
			u, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			t.Cleanup(func() { _ = c.Close(); _ = u.Close() })
			muted := new(atomic.Bool)
			p.mu.Lock()
			p.muted = append(p.muted, muted)
			p.mu.Unlock()
			go pipe(u, c, muted)
			go pipe(c, u, muted)
		}
	}()
	return p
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

// Addr is where the proxy listens, host:port.
func (p *Proxy) Addr() string { return p.lis.Addr().String() }

// Accepted is how many connections it has carried.
func (p *Proxy) Accepted() int64 { return p.accepted.Load() }

// Silence makes every connection carried so far lose what is sent on it. It
// closes none, and later connections pass.
func (p *Proxy) Silence() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range p.muted {
		m.Store(true)
	}
}
