package transfer

import (
	"context"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
)

// A server reads what it tells its clients from the layout the Client holds:
// the chunk size, the replication factor and the largest file the layout
// accepts, with one GetLayout for the first answer and none for the next.
func TestClient_LayoutInfoComesFromTheLayoutItHolds(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.mu.Lock()
	srv.maxFileSize = 10 << 30
	srv.mu.Unlock()
	c := newTestClient(t, conn, insecureOpts)

	for range 2 {
		info, err := c.LayoutInfo(context.Background())
		if err != nil {
			t.Fatalf("LayoutInfo: %v", err)
		}
		if want := (placement.Info{Epoch: 7, ChunkSize: 64, R: 3, MaxFileSize: 10 << 30}); info != want {
			t.Fatalf("LayoutInfo = %+v, want %+v", info, want)
		}
	}
	if got := srv.layoutCalls.Load(); got != 1 {
		t.Errorf("GetLayout calls = %d, want 1: the second answer is the held layout's", got)
	}
}

// A server's periodic refresh reads the layout, so LayoutInfo follows an
// epoch change, and closes the connection of a provider the new layout no
// longer names, keeping every other.
func TestClient_RefreshReadsTheLayoutAndClosesARemovedProvider(t *testing.T) {
	clk, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	clientUpload(t, c, mkData(4*64)) // a connection to every unit

	replacement := newFakeUnit(clk)
	srv.replaceNode(0, 1, replacement, startFake(t, replacement))
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	waitFor(t, "the removed provider's connection to close", func() bool { return s0[1].open.Load() == 0 })
	for i, u := range allUnits(s0, s1) {
		if u != s0[1] && u.open.Load() != 1 {
			t.Errorf("unit %d has %d connections open, want its one kept", i, u.open.Load())
		}
	}
	if info, err := c.LayoutInfo(context.Background()); err != nil || info.Epoch != 8 {
		t.Errorf("LayoutInfo after the refresh = %+v, %v; want epoch 8", info, err)
	}
}

// A server's upload steps place positions from the layout the Client holds:
// Begin, WriteChunks and Complete ask the layout service for no layout.
func TestClient_TheUploadStepsAskNoLayout(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	if _, err := c.LayoutInfo(context.Background()); err != nil {
		t.Fatalf("LayoutInfo: %v", err)
	}
	layouts := srv.layoutCalls.Load()

	if err := relayedUpload(c, nil, testUser, mkData(3*64+5)); err != nil {
		t.Fatalf("Begin, WriteChunks, Complete: %v", err)
	}
	if got := srv.layoutCalls.Load(); got != layouts {
		t.Errorf("GetLayout calls = %d more, want none", got-layouts)
	}
}
