package layout

import (
	"fmt"
	"testing"
)

// twoStripeLayout builds a single-segment layout with 2 stripes, R=3.
// stripe0 = nodes {ProviderID: 1,2,3}; stripe1 = {4,5,6}.
func twoStripeLayout() Layout {
	return Layout{
		Epoch:     1,
		R:         3,
		ChunkSize: 256,
		Segments: []Segment{
			{
				StartPos: 0,
				Stripes: [][]NodeRef{
					{
						{ProviderID: 1, Endpoint: "node1"},
						{ProviderID: 2, Endpoint: "node2"},
						{ProviderID: 3, Endpoint: "node3"},
					},
					{
						{ProviderID: 4, Endpoint: "node4"},
						{ProviderID: 5, Endpoint: "node5"},
						{ProviderID: 6, Endpoint: "node6"},
					},
				},
			},
		},
	}
}

// TestDeterminism checks that identical (Layout, pos) calls return identical results.
func TestDeterminism(t *testing.T) {
	l := twoStripeLayout()
	for _, pos := range []uint64{0, 1, 2, 3, 100, 999} {
		idx1, nodes1 := l.Project(pos)
		idx2, nodes2 := l.Project(pos)
		if idx1 != idx2 {
			t.Errorf("pos=%d: stripeIdx mismatch %d vs %d", pos, idx1, idx2)
		}
		if len(nodes1) != len(nodes2) {
			t.Errorf("pos=%d: node count mismatch %d vs %d", pos, len(nodes1), len(nodes2))
			continue
		}
		for i := range nodes1 {
			if nodes1[i] != nodes2[i] {
				t.Errorf("pos=%d node[%d]: %+v vs %+v", pos, i, nodes1[i], nodes2[i])
			}
		}
	}
}

// TestPosMod2StripeMapping verifies pos%numStripes routing in a 2-stripe layout.
func TestPosMod2StripeMapping(t *testing.T) {
	l := twoStripeLayout()

	stripe0Nodes := []NodeRef{
		{ProviderID: 1, Endpoint: "node1"},
		{ProviderID: 2, Endpoint: "node2"},
		{ProviderID: 3, Endpoint: "node3"},
	}
	stripe1Nodes := []NodeRef{
		{ProviderID: 4, Endpoint: "node4"},
		{ProviderID: 5, Endpoint: "node5"},
		{ProviderID: 6, Endpoint: "node6"},
	}

	cases := []struct {
		pos        uint64
		wantStripe int
		wantNodes  []NodeRef
	}{
		{0, 0, stripe0Nodes},
		{2, 0, stripe0Nodes},
		{4, 0, stripe0Nodes},
		{1, 1, stripe1Nodes},
		{3, 1, stripe1Nodes},
		{5, 1, stripe1Nodes},
	}

	for _, c := range cases {
		idx, nodes := l.Project(c.pos)
		if idx != c.wantStripe {
			t.Errorf("pos=%d: want stripeIdx=%d got %d", c.pos, c.wantStripe, idx)
		}
		if len(nodes) != len(c.wantNodes) {
			t.Errorf("pos=%d: want %d nodes got %d", c.pos, len(c.wantNodes), len(nodes))
			continue
		}
		for i, want := range c.wantNodes {
			if nodes[i] != want {
				t.Errorf("pos=%d node[%d]: want %+v got %+v", c.pos, i, want, nodes[i])
			}
		}
	}
}

// TestReturnsExactlyRNodes checks len(nodes)==l.R for a well-formed layout.
func TestReturnsExactlyRNodes(t *testing.T) {
	l := twoStripeLayout()
	for _, pos := range []uint64{0, 1, 7, 100} {
		_, nodes := l.Project(pos)
		if len(nodes) != l.R {
			t.Errorf("pos=%d: want %d nodes got %d", pos, l.R, len(nodes))
		}
	}
}

// TestProjectReturnsCopy verifies that mutating Project's result does not corrupt
// the Layout's internal stripe slice (Project must return a copy).
func TestProjectReturnsCopy(t *testing.T) {
	l := twoStripeLayout()
	_, nodes := l.Project(0)
	nodes[0] = NodeRef{ProviderID: 999, Endpoint: "hijacked"}

	_, again := l.Project(0)
	if again[0].ProviderID != 1 || again[0].Endpoint != "node1" {
		t.Errorf("Project result aliases internal slice: after caller mutation got %+v, want {1 node1}", again[0])
	}
}

// TestMultiSegmentSelection verifies that the correct segment is chosen.
// Layout has two segments: StartPos=0 (stripes A,B) and StartPos=100 (stripes C,D).
func TestMultiSegmentSelection(t *testing.T) {
	seg0Stripe0 := []NodeRef{{ProviderID: 10, Endpoint: "s0n0"}, {ProviderID: 11, Endpoint: "s0n1"}}
	seg0Stripe1 := []NodeRef{{ProviderID: 12, Endpoint: "s0n2"}, {ProviderID: 13, Endpoint: "s0n3"}}
	seg1Stripe0 := []NodeRef{{ProviderID: 20, Endpoint: "s1n0"}, {ProviderID: 21, Endpoint: "s1n1"}}
	seg1Stripe1 := []NodeRef{{ProviderID: 22, Endpoint: "s1n2"}, {ProviderID: 23, Endpoint: "s1n3"}}

	l := Layout{
		Epoch:     2,
		R:         2,
		ChunkSize: 256,
		Segments: []Segment{
			{StartPos: 0, Stripes: [][]NodeRef{seg0Stripe0, seg0Stripe1}},
			{StartPos: 100, Stripes: [][]NodeRef{seg1Stripe0, seg1Stripe1}},
		},
	}

	// pos < 100 → segment 0; pos%2==0 → stripe0
	idx, nodes := l.Project(0)
	if idx != 0 {
		t.Errorf("pos=0: want stripeIdx=0 got %d", idx)
	}
	assertNodes(t, "pos=0", nodes, seg0Stripe0)

	// pos=99 < 100 → segment 0; 99%2==1 → stripe1
	idx, nodes = l.Project(99)
	if idx != 1 {
		t.Errorf("pos=99: want stripeIdx=1 got %d", idx)
	}
	assertNodes(t, "pos=99", nodes, seg0Stripe1)

	// pos=100 → segment 1; 100%2==0 → stripe0
	idx, nodes = l.Project(100)
	if idx != 0 {
		t.Errorf("pos=100: want stripeIdx=0 got %d", idx)
	}
	assertNodes(t, "pos=100", nodes, seg1Stripe0)

	// pos=201 → segment 1; 201%2==1 → stripe1
	idx, nodes = l.Project(201)
	if idx != 1 {
		t.Errorf("pos=201: want stripeIdx=1 got %d", idx)
	}
	assertNodes(t, "pos=201", nodes, seg1Stripe1)
}

func assertNodes(t *testing.T, label string, got, want []NodeRef) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: want %d nodes got %d", label, len(want), len(got))
		return
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("%s node[%d]: want %+v got %+v", label, i, w, got[i])
		}
	}
}

// An add-stripes not yet finalized leaves its tail segment at the placeholder
// StartPos 2^64-1, which must serve no position: every position below it, the
// last one included, routes to the segment before.
func TestPlaceholderTailServesNoPosition(t *testing.T) {
	base := []NodeRef{{ProviderID: 1, Endpoint: "base"}}
	l := Layout{R: 1, Segments: []Segment{
		{StartPos: 0, Stripes: [][]NodeRef{base}},
		{StartPos: ^uint64(0), Stripes: [][]NodeRef{{{ProviderID: 9, Endpoint: "placeholder"}}}},
	}}
	for _, pos := range []uint64{0, 1 << 40, ^uint64(0) - 1} {
		_, nodes := l.Project(pos)
		assertNodes(t, fmt.Sprintf("pos=%d", pos), nodes, base)
	}
}

// Two segments share a StartPos when an add-stripes is finalized at a boundary
// no position has passed since the one before. The later segment wins: it
// serves every position from that start, striped over its own stripes, and
// the earlier one serves none.
func TestEqualStartPosLaterSegmentWins(t *testing.T) {
	first := []NodeRef{{ProviderID: 1, Endpoint: "first"}}
	later0 := []NodeRef{{ProviderID: 3, Endpoint: "later0"}}
	later1 := []NodeRef{{ProviderID: 4, Endpoint: "later1"}}
	l := Layout{R: 1, Segments: []Segment{
		{StartPos: 0, Stripes: [][]NodeRef{first}},
		{StartPos: 100, Stripes: [][]NodeRef{{{ProviderID: 2, Endpoint: "shadowed"}}}},
		{StartPos: 100, Stripes: [][]NodeRef{later0, later1}},
	}}
	for _, c := range []struct {
		pos    uint64
		stripe int
		want   []NodeRef
	}{
		{99, 0, first},
		{100, 0, later0},
		{101, 1, later1},
	} {
		idx, nodes := l.Project(c.pos)
		if idx != c.stripe {
			t.Errorf("pos=%d: want stripeIdx=%d got %d", c.pos, c.stripe, idx)
		}
		assertNodes(t, fmt.Sprintf("pos=%d", c.pos), nodes, c.want)
	}
}
