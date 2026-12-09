package transfer

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
)

// hidePublicEndpoint makes the layout name stripe 0's head, provider 1, at
// an address nothing answers on, and returns the address it serves at.
func hidePublicEndpoint(srv *fakeLayout) string {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	private := srv.stripes[0][0]
	srv.stripes[0] = append([]string(nil), srv.stripes[0]...)
	srv.stripes[0][0] = "127.0.0.1:1"
	return private
}

// A node is dialed at its private endpoint in place of the one the layout
// names: here the layout's refuses every connection, and the head of stripe 0
// still stores its chunks. The connection stays keyed by the layout's node, so
// a refresh of the same layout keeps it.
func TestClient_DialsAPrivateEndpointInPlaceOfTheLayouts(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	private := hidePublicEndpoint(srv)
	opts := insecureOpts
	opts.PrivateEndpoints = map[uint64]string{1: private}
	c := newTestClient(t, conn, opts)

	m := clientUpload(t, c, mkData(4*64))
	for _, pos := range m.Positions {
		if _, ok := s0[0].stored(pos); pos%2 == 0 && !ok {
			t.Errorf("stripe 0's pos %d is not on its head, dialed at its private endpoint", pos)
		}
	}
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	clientUpload(t, c, mkData(2*64+1))
	if got := s0[0].dials.Load(); got != 1 {
		t.Errorf("the head was dialed %d times, want once: a refresh keeps the connection", got)
	}
}

// The Client keeps its own copy of PrivateEndpoints: the caller changing its
// map after NewClient changes no dial.
func TestClient_KeepsItsOwnPrivateEndpoints(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	endpoints := map[uint64]string{1: hidePublicEndpoint(srv)}
	opts := insecureOpts
	opts.PrivateEndpoints = endpoints
	c := newTestClient(t, conn, opts)
	endpoints[1] = "127.0.0.1:1"

	m := clientUpload(t, c, mkData(4*64))
	if want := []uint64{0, 1, 2, 3}; !reflect.DeepEqual(m.Positions, want) {
		t.Errorf("positions = %v, want %v: stripe 0's head dialed where NewClient was told", m.Positions, want)
	}
	if got := s0[0].dials.Load(); got != 1 {
		t.Errorf("the head was dialed %d times, want once", got)
	}
}

// A private endpoint is trusted no more than the layout's: the node there is
// verified by its binding to the operator the layout names, so an impostor at
// the private address is refused and the operator's node accepted.
func TestUnitPool_APrivateEndpointIsVerifiedByTheBinding(t *testing.T) {
	const pid = uint64(7)
	for _, tc := range []struct {
		name     string
		impostor bool
	}{{"the operator's node", false}, {"an impostor", true}} {
		t.Run(tc.name, func(t *testing.T) {
			nodeID, operator := nodeIdentity(t, pid)
			if tc.impostor {
				_, operator = nodeIdentity(t, pid) // the layout names another operator
			}
			addr := startFakeTLS(t, newFakeUnit(&seqClock{}), nodeID)
			resolved, err := Options{PrivateEndpoints: map[uint64]string{pid: addr}}.withDefaults()
			if err != nil {
				t.Fatalf("withDefaults: %v", err)
			}
			p := newUnitPool(resolved)
			t.Cleanup(p.Close)
			cli, err := p.client(layout.NodeRef{ProviderID: pid, Endpoint: "127.0.0.1:1", OperatorAddress: operator})
			if err != nil {
				t.Fatalf("client: %v", err)
			}
			if err := writeOnce(t, cli); (err != nil) != tc.impostor {
				t.Fatalf("Write at the private endpoint = %v, want refused only for an impostor", err)
			}
		})
	}
}

// A private endpoint must be a host and a port from 1 to 65535, refused
// before any dial otherwise, and the error names the provider: a typo would
// otherwise fail every write to the node at run time.
func TestOptions_APrivateEndpointMustBeAHostAndPort(t *testing.T) {
	for _, bad := range []string{"", "10.0.0.11", "https://10.0.0.11:9000", "10.0.0.11:", "10.0.0.11:900o", "10.0.0.11:99999", "10.0.0.11:0"} {
		_, err := Options{PrivateEndpoints: map[uint64]string{4: bad}}.withDefaults()
		if err == nil || !strings.Contains(err.Error(), "provider 4") {
			t.Errorf("PrivateEndpoints {4: %q}: withDefaults = %v, want an error naming provider 4", bad, err)
		}
	}
	for _, good := range []string{"10.0.0.11:9000", "10.0.0.11:1", "node-1.internal:65535", "[fd00::11]:9000"} {
		if _, err := (Options{PrivateEndpoints: map[uint64]string{4: good}}).withDefaults(); err != nil {
			t.Errorf("PrivateEndpoints {4: %q}: withDefaults = %v, want it taken", good, err)
		}
	}
}
