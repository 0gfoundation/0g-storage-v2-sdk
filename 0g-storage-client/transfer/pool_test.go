package transfer

import (
	"context"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
)

// readFrom reads position 0 from node over p, failing the test on an RPC
// error: it makes p hold a live connection to node.
func readFrom(t *testing.T, p *fileOp, node layout.NodeRef) {
	t.Helper()
	if _, _, err := readOneReplica(context.Background(), p, 1, node, 0, 0, nil); err != nil {
		t.Fatalf("read from %s: %v", node.Endpoint, err)
	}
}

// After a layout refresh the pool keeps the connections of the nodes the new
// layout names and closes the rest: a node that moved to another endpoint is
// dialed there afresh, and its old connection does not linger.
func TestUnitPool_PruneClosesTheNodesTheLayoutNoLongerNames(t *testing.T) {
	clk := &seqClock{}
	kept, before, after := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	a := layout.NodeRef{ProviderID: 1, Endpoint: startFake(t, kept)}
	b := layout.NodeRef{ProviderID: 2, Endpoint: startFake(t, before)}
	moved := layout.NodeRef{ProviderID: 2, Endpoint: startFake(t, after)}
	p := newPool(t)
	readFrom(t, p, a)
	readFrom(t, p, b)

	p.prune(8, []layout.NodeRef{a, moved})
	waitFor(t, "the moved node's old connection to close", func() bool { return before.open.Load() == 0 })
	readFrom(t, p, a)
	readFrom(t, p, moved)
	if got := kept.dials.Load(); got != 1 {
		t.Errorf("the node the layout still names was dialed %d times, want once", got)
	}
	if got := kept.open.Load(); got != 1 {
		t.Errorf("the node the layout still names has %d connections open, want 1", got)
	}
	if got := after.dials.Load(); got != 1 {
		t.Errorf("the moved node's new endpoint was dialed %d times, want once", got)
	}
}

// Of two refreshes' prunes, the one of an older layout landing last closes
// nothing: the connection to the node the newer layout put in a replaced
// node's slot is kept, with whatever RPC is in flight on it.
func TestUnitPool_AnOlderLayoutsPruneClosesNothing(t *testing.T) {
	clk := &seqClock{}
	kept, replaced, replacement := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	a := layout.NodeRef{ProviderID: 1, Endpoint: startFake(t, kept)}
	old := layout.NodeRef{ProviderID: 2, Endpoint: startFake(t, replaced)}
	repl := layout.NodeRef{ProviderID: 3, Endpoint: startFake(t, replacement)}
	p := newPool(t)
	readFrom(t, p, a)
	readFrom(t, p, old)

	p.prune(8, []layout.NodeRef{a, repl})
	readFrom(t, p, repl)
	p.prune(7, []layout.NodeRef{a, old})
	readFrom(t, p, repl)
	if got := replacement.dials.Load(); got != 1 {
		t.Errorf("the replacement was dialed %d times, want once: epoch 7's prune closed its connection", got)
	}
	if got := kept.dials.Load(); got != 1 {
		t.Errorf("the node both layouts name was dialed %d times, want once", got)
	}
}

// A closed pool dials nothing more: a connection made after Close would have
// nothing to close it.
func TestUnitPool_ClosedDialsNothing(t *testing.T) {
	f := newFakeUnit(&seqClock{})
	node := layout.NodeRef{ProviderID: 1, Endpoint: startFake(t, f)}
	p := newPool(t)
	p.Close()
	if _, err := p.client(node); err == nil {
		t.Fatal("client on a closed pool succeeded, want an error")
	}
	if got := f.dials.Load(); got != 0 {
		t.Errorf("a closed pool dialed %d times", got)
	}
}

// A connection no RPC used for IdleConnTimeout is closed, and the next RPC to
// that node dials it again without its caller noticing.
func TestUnitPool_IdleConnectionClosesAndRedials(t *testing.T) {
	f := newFakeUnit(&seqClock{})
	node := layout.NodeRef{ProviderID: 1, Endpoint: startFake(t, f)}
	p := newPoolOpts(t, Options{IdleConnTimeout: 50 * time.Millisecond})
	readFrom(t, p, node)
	waitFor(t, "the idle connection to close", func() bool { return f.open.Load() == 0 })
	readFrom(t, p, node)
	if got := f.dials.Load(); got != 2 {
		t.Errorf("node dialed %d times, want twice: once, then again after the idle close", got)
	}
}

// A layout refresh through the resolver — the one a WRONG_EPOCH triggers —
// closes the connection of a provider the new layout no longer names and keeps
// every other; the provider that took its slot is dialed on first use.
func TestPlacementResolver_RefreshClosesARemovedProvidersConnection(t *testing.T) {
	ctx := context.Background()
	clk, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	p := newPool(t)
	res := placementResolver{pc: placement.New(conn), pool: p.unitPool}
	resolve := func(pos uint64) []layout.NodeRef {
		t.Helper()
		_, replicas, err := res.Resolve(ctx, pos)
		if err != nil {
			t.Fatalf("resolve %d: %v", pos, err)
		}
		return replicas
	}
	for _, n := range append(resolve(0), resolve(1)...) {
		readFrom(t, p, n)
	}

	replacement := newFakeUnit(clk)
	srv.replaceNode(0, 1, replacement, startFake(t, replacement))
	if err := res.Refresh(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	waitFor(t, "the removed provider's connection to close", func() bool { return s0[1].open.Load() == 0 })
	for i, u := range allUnits(s0, s1) {
		if u != s0[1] && (u.dials.Load() != 1 || u.open.Load() != 1) {
			t.Errorf("unit %d: %d dials, %d open; want its one connection kept", i, u.dials.Load(), u.open.Load())
		}
	}
	readFrom(t, p, resolve(0)[1])
	if got := replacement.dials.Load(); got != 1 {
		t.Errorf("the replacement was dialed %d times, want once", got)
	}
}
