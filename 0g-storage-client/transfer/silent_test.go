package transfer

import (
	"context"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proxytest"
)

// A kept connection that goes silent mid-RPC — its path black-holes — is
// pinged, dropped when the ping goes unanswered, and dialed afresh: the write
// completes on the new connection within the chunk's retry window, where TCP
// alone would keep every retry on the dead one. It takes gRPC's 10s floor for a
// keepalive interval to show.
func TestUnitPool_ASilentConnectionIsDroppedAndRedialed(t *testing.T) {
	t.Parallel()
	f := newFakeUnit(&seqClock{})
	proxy := proxytest.Start(t, startFake(t, f))
	res := &fakeResolver{epoch: 1, replicas: []layout.NodeRef{{ProviderID: 1, Endpoint: proxy.Addr()}}}
	p := newPoolOpts(t, Options{RPCTimeout: time.Second, RetryWindow: 25 * time.Second, RetryMaxBackoff: 100 * time.Millisecond})
	if err := chainWrite(context.Background(), p, res, 1, []byte("before")); err != nil {
		t.Fatalf("write: %v", err)
	}

	proxy.Silence()
	start := time.Now()
	if err := chainWrite(context.Background(), p, res, 2, []byte("after")); err != nil {
		t.Fatalf("write over a silent connection failed after %v: %v", time.Since(start), err)
	}
	if _, ok := f.stored(2); !ok {
		t.Error("the write after the silence is not stored")
	}
	if got := proxy.Accepted(); got != 2 {
		t.Errorf("the proxy carried %d connections, want 2: the silent one, then the redial", got)
	}
	t.Logf("written %v after the silence", time.Since(start).Round(time.Millisecond))
}

// The connection to the layout, one for every call of a relayer or a hot node,
// is pinged as a unit's is: once it goes silent it is dropped and the next call
// dials afresh, where TCP alone would fail every call for some 16 minutes.
func TestDialLayout_ASilentConnectionIsDroppedAndRedialed(t *testing.T) {
	t.Parallel()
	proxy := proxytest.Start(t, startLayoutFakeServer(t, nil))
	conn, err := DialLayout(proxy.Addr(), Options{InsecureTransport: true, RPCTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	call := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := layoutv1.NewLayoutServiceClient(conn).GetLayout(ctx, &layoutv1.GetLayoutRequest{})
		return err
	}
	if err := call(); err != nil {
		t.Fatalf("GetLayout: %v", err)
	}

	proxy.Silence()
	start := time.Now()
	for err := call(); err != nil; err = call() {
		if time.Since(start) > 25*time.Second {
			t.Fatalf("GetLayout still fails %v after the silence: %v", time.Since(start).Round(time.Second), err)
		}
	}
	if got := proxy.Accepted(); got != 2 {
		t.Errorf("the proxy carried %d connections, want 2: the silent one, then the redial", got)
	}
	t.Logf("answered %v after the silence", time.Since(start).Round(time.Millisecond))
}

// DialLayout takes opts unchecked, so the answer to a ping is given no less
// than DefaultRPCTimeout: a first call after gRPC's 10s without one is pinged,
// and must not fail for a negative RPCTimeout, or one under the round trip.
func TestDialLayout_AnIdleConnectionTakesItsNextCall(t *testing.T) {
	t.Parallel()
	conn, err := DialLayout(startLayoutFakeServer(t, nil), Options{InsecureTransport: true, RPCTimeout: -time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, idle := range []time.Duration{0, minKeepaliveTime + 500*time.Millisecond} {
		time.Sleep(idle)
		if err := getLayout(t, conn); err != nil {
			t.Fatalf("GetLayout after %v idle: %v", idle, err)
		}
	}
}
