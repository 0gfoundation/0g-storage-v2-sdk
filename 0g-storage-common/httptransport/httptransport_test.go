package httptransport

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proxytest"
)

// client is an HTTP/2 client of h, served over TLS behind a proxy, through a
// transport pinging after after and waiting wait; each request ends by
// timeout. get is one request.
func client(t *testing.T, h http.HandlerFunc, after, wait, timeout time.Duration) (get func() error, proxy *proxytest.Proxy) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	proxy = proxytest.Start(t, srv.Listener.Addr().String())
	tr := pinged(after, wait)
	tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig // trusts srv's certificate
	t.Cleanup(tr.CloseIdleConnections)
	c := &http.Client{Transport: tr, Timeout: timeout}
	return func() error {
		resp, err := c.Get("https://" + proxy.Addr())
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.ProtoMajor != 2 {
			t.Fatalf("spoke %s, want HTTP/2, which alone keeps a connection past a timeout", resp.Proto)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}, proxy
}

// A connection that goes silent is closed once a ping on it goes unanswered,
// and the next request dials afresh; without the ping each request would time
// out on the silent one.
func TestASilentConnectionIsReplaced(t *testing.T) {
	t.Parallel()
	get, proxy := client(t, func(http.ResponseWriter, *http.Request) {}, 200*time.Millisecond, 200*time.Millisecond, 2*time.Second)
	if err := get(); err != nil {
		t.Fatal(err)
	}
	proxy.Silence()
	start := time.Now()
	for err := get(); err != nil; err = get() {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("still fails %v after the silence: %v", time.Since(start).Round(time.Second), err)
		}
	}
	if got := proxy.Accepted(); got != 2 {
		t.Errorf("the proxy carried %d connections, want 2: the silent one, then the redial", got)
	}
}

// A server that only takes long, longer than a ping and the wait for it,
// answers the pings meanwhile, so its request is not cut short.
func TestASlowAnswerKeepsItsConnection(t *testing.T) {
	t.Parallel()
	get, proxy := client(t, func(http.ResponseWriter, *http.Request) { time.Sleep(2 * time.Second) }, 50*time.Millisecond, 1500*time.Millisecond, time.Minute)
	if err := get(); err != nil {
		t.Fatal(err)
	}
	if got := proxy.Accepted(); got != 1 {
		t.Errorf("the proxy carried %d connections, want 1", got)
	}
}

// New pings by the package's own times.
func TestNewPings(t *testing.T) {
	h2 := New().HTTP2
	if h2 == nil || h2.SendPingTimeout != PingAfter || h2.PingTimeout != PingWait {
		t.Errorf("New's HTTP/2 settings = %+v, want a ping after %v waiting %v", h2, PingAfter, PingWait)
	}
}
