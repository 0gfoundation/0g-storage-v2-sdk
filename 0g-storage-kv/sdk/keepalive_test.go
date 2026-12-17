package sdk

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// hangingGet is an instance whose Get takes the request and never answers.
type hangingGet struct {
	kvinstancev1.UnimplementedInstanceServer
	entered chan struct{}
}

func (h *hangingGet) Get(_ *kvinstancev1.GetRequest, st kvinstancev1.Instance_GetServer) error {
	close(h.entered)
	<-st.Context().Done()
	return st.Context().Err()
}

// silentProxy forwards one TCP connection to target until freeze, after
// which it forwards nothing either way and closes neither socket: a peer
// gone silent. Cleanup closes both.
type silentProxy struct {
	addr   string
	frozen chan struct{}
	freeze func()
}

func newSilentProxy(t *testing.T, target string) *silentProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &silentProxy{addr: ln.Addr().String(), frozen: make(chan struct{})}
	var once sync.Once
	p.freeze = func() { once.Do(func() { close(p.frozen) }) }
	done := make(chan struct{})
	var conns []net.Conn
	var mu sync.Mutex
	t.Cleanup(func() {
		close(done)
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	pipe := func(dst, src net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			select {
			case <-p.frozen:
				<-done // read, never forwarded
				return
			default:
			}
			if n > 0 {
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				_ = in.Close()
				return
			}
			mu.Lock()
			conns = append(conns, in, out)
			mu.Unlock()
			go pipe(out, in)
			go pipe(in, out)
		}
	}()
	return p
}

// §10.1: a call on a connection gone silent fails once the HTTP/2
// keepalive ping goes unanswered, keepaliveTime + keepaliveTimeout after
// the last frame, not at the call's own deadline. grpc-go raises a Time
// below 10 s to 10 s, so the test runs at 10 s + 1 s.
func TestACallOnASilentConnectionFailsAtThePingsTimeout(t *testing.T) {
	oldTime, oldTimeout := keepaliveTime, keepaliveTimeout
	keepaliveTime, keepaliveTimeout = 10*time.Second, time.Second
	t.Cleanup(func() { keepaliveTime, keepaliveTimeout = oldTime, oldTimeout })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &hangingGet{entered: make(chan struct{})}
	srv := grpc.NewServer()
	kvinstancev1.RegisterInstanceServer(srv, h)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	p := newSilentProxy(t, ln.Addr().String())

	c, err := Dial(p.addr, WithInsecure())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	go func() {
		<-h.entered // the request is through: the peer goes silent now
		p.freeze()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	_, err = c.GetTo(ctx, [16]byte{1}, []byte("k"), io.Discard)
	took := time.Since(start)
	if err == nil {
		t.Fatal("Get on a silent connection succeeded")
	}
	select {
	case <-h.entered:
	default:
		t.Fatalf("Get failed before reaching the instance: %v", err)
	}
	if took >= 15*time.Second || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("Get failed after %v (%v); want the keepalive's ~11 s, well before the 30 s deadline", took, err)
	}
}
