package placement_test

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// fakeServer is a hand-written in-process fake of the LayoutService.
// It serves a fixed layout with 2 stripes and R=3, and hands out
// monotonically increasing token start positions via NextTokens.
type fakeServer struct {
	layoutv1.UnimplementedLayoutServiceServer
	nextStart atomic.Uint64
	// auth is the authorization the last NextTokens carried.
	auth atomic.Pointer[layoutv1.RelayAuthorization]
}

// canned layout: epoch=42, R=3, chunk_size=256, two segments each with 2 stripes.
// Segment 0 starts at pos 0, segment 1 starts at pos 1000.
func (s *fakeServer) GetLayout(_ context.Context, _ *layoutv1.GetLayoutRequest) (*layoutv1.GetLayoutResponse, error) {
	return &layoutv1.GetLayoutResponse{
		Epoch:       42,
		R:           3,
		ChunkSize:   256,
		MaxFileSize: 10 << 30,
		Segments: []*layoutv1.Segment{
			{
				StartPos: 0,
				Stripes: []*layoutv1.Stripe{
					{Nodes: []*layoutv1.Node{
						{ProviderId: 1, Endpoint: "node1:9000", OperatorAddress: "0x000000000000000000000000000000000000dEaD"},
						{ProviderId: 2, Endpoint: "node2:9000", OperatorAddress: "0x000000000000000000000000000000000000BEEF"},
						{ProviderId: 3, Endpoint: "node3:9000"},
					}},
					{Nodes: []*layoutv1.Node{
						{ProviderId: 4, Endpoint: "node4:9000"},
						{ProviderId: 5, Endpoint: "node5:9000"},
						{ProviderId: 6, Endpoint: "node6:9000"},
					}},
				},
			},
			{
				StartPos: 1000,
				Stripes: []*layoutv1.Stripe{
					{Nodes: []*layoutv1.Node{
						{ProviderId: 10, Endpoint: "seg1-node1:9000"},
						{ProviderId: 11, Endpoint: "seg1-node2:9000"},
						{ProviderId: 12, Endpoint: "seg1-node3:9000"},
					}},
					{Nodes: []*layoutv1.Node{
						{ProviderId: 13, Endpoint: "seg1-node4:9000"},
						{ProviderId: 14, Endpoint: "seg1-node5:9000"},
						{ProviderId: 15, Endpoint: "seg1-node6:9000"},
					}},
				},
			},
		},
	}, nil
}

func (s *fakeServer) NextTokens(_ context.Context, req *layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
	// Like the real service, retry positions exist only for a file: a request
	// without one is refused, so a client that drops the id fails the tests.
	if req.FileId == 0 {
		return nil, status.Error(codes.InvalidArgument, "file_id is required")
	}
	s.auth.Store(req.GetAuthorization())
	start := s.nextStart.Add(uint64(req.Count)) - uint64(req.Count)
	return &layoutv1.NextTokensResponse{
		StartPos:        start,
		Epoch:           42,
		WriteCapability: []byte(fmt.Sprintf("cap-%d", start)),
	}, nil
}

// startFakeServer spins up the fake gRPC server on an ephemeral port and
// returns a connected *placement.Client plus a cleanup function.
func startFakeServer(t *testing.T) (*placement.Client, func()) {
	t.Helper()
	return startServer(t, &fakeServer{})
}

// startServer is startFakeServer serving fake.
func startServer(t *testing.T, fake *fakeServer) (*placement.Client, func()) {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	srv := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(srv, fake)
	go srv.Serve(lis) //nolint:errcheck

	conn, err := grpc.NewClient(lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		srv.Stop()
		lis.Close()
		t.Fatalf("dial: %v", err)
	}

	client := placement.New(conn)

	cleanup := func() {
		conn.Close()
		srv.GracefulStop()
	}
	return client, cleanup
}

// TestRefresh_PopulatesCache verifies that Refresh fetches the layout without
// error and that a subsequent Place works (proving the cache was set).
func TestRefresh_PopulatesCache(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()
	if err := client.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	// After Refresh, Place must succeed.
	nodes, err := client.Place(ctx, 0)
	if err != nil {
		t.Fatalf("Place after Refresh: %v", err)
	}
	if len(nodes) != 3 {
		t.Fatalf("expected R=3 nodes, got %d", len(nodes))
	}
}

// TestPlace_ReturnsCorrectStripeNodes checks that Place returns nodes from the
// correct stripe for positions mapped via pos%numStripes.
// pos 0 → stripe 0 (providers 1,2,3), pos 1 → stripe 1 (providers 4,5,6),
// pos 2 → stripe 0 again, etc.
func TestPlace_ReturnsCorrectStripeNodes(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()
	if err := client.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	cases := []struct {
		pos        uint64
		wantIDs    []uint64
		wantEndpts []string
	}{
		{0, []uint64{1, 2, 3}, []string{"node1:9000", "node2:9000", "node3:9000"}},
		{1, []uint64{4, 5, 6}, []string{"node4:9000", "node5:9000", "node6:9000"}},
		{2, []uint64{1, 2, 3}, []string{"node1:9000", "node2:9000", "node3:9000"}},
		{3, []uint64{4, 5, 6}, []string{"node4:9000", "node5:9000", "node6:9000"}},
		{100, []uint64{1, 2, 3}, []string{"node1:9000", "node2:9000", "node3:9000"}}, // 100%2==0
		{101, []uint64{4, 5, 6}, []string{"node4:9000", "node5:9000", "node6:9000"}}, // 101%2==1
	}

	for _, tc := range cases {
		nodes, err := client.Place(ctx, tc.pos)
		if err != nil {
			t.Fatalf("Place(%d): %v", tc.pos, err)
		}
		if len(nodes) != len(tc.wantIDs) {
			t.Fatalf("Place(%d): got %d nodes, want %d", tc.pos, len(nodes), len(tc.wantIDs))
		}
		for i, n := range nodes {
			if n.ProviderID != tc.wantIDs[i] || n.Endpoint != tc.wantEndpts[i] {
				t.Errorf("Place(%d) node[%d]: got {%d,%q}, want {%d,%q}",
					tc.pos, i, n.ProviderID, n.Endpoint, tc.wantIDs[i], tc.wantEndpts[i])
			}
		}
	}
}

// TestPlace_CarriesOperatorAddress verifies that a node's operator_address
// survives the GetLayout → protoToLayout → Place projection into NodeRef, so a
// secure client can verify each node's TLS binding against it. An absent
// operator_address projects to the empty string (node 3).
func TestPlace_CarriesOperatorAddress(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()
	nodes, err := client.Place(ctx, 0) // stripe 0 → providers 1,2,3
	if err != nil {
		t.Fatalf("Place(0): %v", err)
	}
	want := []string{
		"0x000000000000000000000000000000000000dEaD",
		"0x000000000000000000000000000000000000BEEF",
		"",
	}
	for i, n := range nodes {
		if n.OperatorAddress != want[i] {
			t.Errorf("node[%d].OperatorAddress: got %q, want %q", i, n.OperatorAddress, want[i])
		}
	}
}

// TestPlace_SecondSegmentRouting checks that positions ≥ 1000 are routed to
// the second segment's stripes.
func TestPlace_SecondSegmentRouting(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()
	if err := client.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	assertPlace := func(pos uint64, wantIDs []uint64, wantEndpts []string) {
		t.Helper()
		nodes, err := client.Place(ctx, pos)
		if err != nil {
			t.Fatalf("Place(%d): %v", pos, err)
		}
		if len(nodes) != len(wantIDs) {
			t.Fatalf("Place(%d): expected %d nodes, got %d", pos, len(wantIDs), len(nodes))
		}
		for i, n := range nodes {
			if n.ProviderID != wantIDs[i] || n.Endpoint != wantEndpts[i] {
				t.Errorf("Place(%d).nodes[%d]: got {%d %s}, want {%d %s}",
					pos, i, n.ProviderID, n.Endpoint, wantIDs[i], wantEndpts[i])
			}
		}
	}

	// pos 1000 → segment 1, stripe 1000%2=0 → providers 10,11,12
	assertPlace(1000, []uint64{10, 11, 12}, []string{"seg1-node1:9000", "seg1-node2:9000", "seg1-node3:9000"})
	// pos 1001 → segment 1, stripe 1001%2=1 → providers 13,14,15
	assertPlace(1001, []uint64{13, 14, 15}, []string{"seg1-node4:9000", "seg1-node5:9000", "seg1-node6:9000"})
}

// TestPlace_AutoRefreshesWhenCacheEmpty verifies that Place without a prior
// explicit Refresh still succeeds by auto-fetching the layout.
func TestPlace_AutoRefreshesWhenCacheEmpty(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()
	// Deliberately skip Refresh — Place must auto-fetch.
	nodes, err := client.Place(ctx, 0)
	if err != nil {
		t.Fatalf("Place without prior Refresh: %v", err)
	}
	if len(nodes) != 3 {
		t.Fatalf("expected R=3 nodes, got %d", len(nodes))
	}
	// Confirm it got the right stripe (pos 0 → stripe 0 → providers 1,2,3).
	if nodes[0].ProviderID != 1 {
		t.Errorf("expected provider 1, got %d", nodes[0].ProviderID)
	}
}

// TestTokens_ReturnsMonotonicStartPositions verifies that consecutive Tokens
// calls return non-overlapping monotonically increasing start positions, each
// with its own write capability.
func TestTokens_ReturnsMonotonicStartPositions(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()

	start0, cap0, err := client.Tokens(ctx, 7, 3, nil)
	if err != nil {
		t.Fatalf("Tokens(3): %v", err)
	}
	start1, cap1, err := client.Tokens(ctx, 7, 2, nil)
	if err != nil {
		t.Fatalf("Tokens(2): %v", err)
	}
	if string(cap0) != "cap-0" || string(cap1) != "cap-3" {
		t.Errorf("capabilities = %q, %q; want each grant's own", cap0, cap1)
	}

	// First call must start at 0, second at 3.
	if start0 != 0 {
		t.Errorf("first Tokens(3): want startPos=0, got %d", start0)
	}
	if start1 != 3 {
		t.Errorf("second Tokens(2): want startPos=3, got %d", start1)
	}
	if start1 <= start0 {
		t.Errorf("Tokens not monotonic: %d then %d", start0, start1)
	}
}

// TestTokens_CarriesTheAuthorization verifies that a re-token carries the
// authorization it is given: a relayer asks for positions with the file
// owner's statement, which the layout checks, and a direct client with none.
func TestTokens_CarriesTheAuthorization(t *testing.T) {
	fake := &fakeServer{}
	client, cleanup := startServer(t, fake)
	defer cleanup()

	ctx := context.Background()
	auth := &layoutv1.RelayAuthorization{DataHash: make([]byte, 32), FileSize: 512, SignedAt: 1_793_354_400, Signature: make([]byte, 65)}
	if _, _, err := client.Tokens(ctx, 7, 1, auth); err != nil {
		t.Fatalf("Tokens: %v", err)
	}
	if got := fake.auth.Load(); !proto.Equal(got, auth) {
		t.Errorf("NextTokens carried %v, want %v", got, auth)
	}
	if _, _, err := client.Tokens(ctx, 7, 1, nil); err != nil {
		t.Fatalf("Tokens: %v", err)
	}
	if got := fake.auth.Load(); got != nil {
		t.Errorf("NextTokens without an authorization carried %v", got)
	}
}

// TestEpoch_AutoRefreshesWhenCacheEmpty verifies that Epoch without a prior
// explicit Refresh still succeeds by auto-fetching the layout, and returns
// the fake server's canned epoch.
func TestEpoch_AutoRefreshesWhenCacheEmpty(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()
	// Deliberately skip Refresh — Epoch must auto-fetch.
	epoch, err := client.Epoch(ctx)
	if err != nil {
		t.Fatalf("Epoch without prior Refresh: %v", err)
	}
	if epoch != 42 {
		t.Errorf("expected epoch 42, got %d", epoch)
	}
}

// TestChunkSize_AutoRefreshesWhenCacheEmpty verifies that ChunkSize without a
// prior explicit Refresh still succeeds by auto-fetching the layout, and
// returns the fake server's canned chunk size.
func TestChunkSize_AutoRefreshesWhenCacheEmpty(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()
	// Deliberately skip Refresh — ChunkSize must auto-fetch.
	chunkSize, err := client.ChunkSize(ctx)
	if err != nil {
		t.Fatalf("ChunkSize without prior Refresh: %v", err)
	}
	if chunkSize != 256 {
		t.Errorf("expected chunk size 256, got %d", chunkSize)
	}
}

// TestInfo_AutoRefreshesWhenCacheEmpty verifies that Info, without a prior
// explicit Refresh, fetches the layout and answers its epoch, chunk size and
// replication factor and the largest file the service accepts, which a
// server tells the clients it uploads for.
func TestInfo_AutoRefreshesWhenCacheEmpty(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	info, err := client.Info(context.Background())
	if err != nil {
		t.Fatalf("Info on a cold cache: %v", err)
	}
	if want := (placement.Info{Epoch: 42, ChunkSize: 256, R: 3, MaxFileSize: 10 << 30}); info != want {
		t.Errorf("Info = %+v, want %+v", info, want)
	}
}

// TestEpochAndChunkSize_MatchAfterExplicitRefresh verifies that after an
// explicit Refresh, Epoch and ChunkSize return the fake server's canned
// values.
func TestEpochAndChunkSize_MatchAfterExplicitRefresh(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()
	if err := client.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	epoch, err := client.Epoch(ctx)
	if err != nil {
		t.Fatalf("Epoch: %v", err)
	}
	if epoch != 42 {
		t.Errorf("expected epoch 42, got %d", epoch)
	}

	chunkSize, err := client.ChunkSize(ctx)
	if err != nil {
		t.Fatalf("ChunkSize: %v", err)
	}
	if chunkSize != 256 {
		t.Errorf("expected chunk size 256, got %d", chunkSize)
	}
}

// TestConcurrent_EpochChunkSizePlace_ColdCache exercises Epoch, ChunkSize, and
// Place concurrently from many goroutines against a client with a cold cache,
// verifying there is no data race (run with -race) and that every call
// succeeds with the expected canned values.
func TestConcurrent_EpochChunkSizePlace_ColdCache(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()

	const goroutines = 20
	var wg sync.WaitGroup
	wg.Add(goroutines * 3)

	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			epoch, err := client.Epoch(ctx)
			if err != nil {
				t.Errorf("Epoch: %v", err)
				return
			}
			if epoch != 42 {
				t.Errorf("expected epoch 42, got %d", epoch)
			}
		}()
		go func() {
			defer wg.Done()
			chunkSize, err := client.ChunkSize(ctx)
			if err != nil {
				t.Errorf("ChunkSize: %v", err)
				return
			}
			if chunkSize != 256 {
				t.Errorf("expected chunk size 256, got %d", chunkSize)
			}
		}()
		go func() {
			defer wg.Done()
			nodes, err := client.Place(ctx, 0)
			if err != nil {
				t.Errorf("Place: %v", err)
				return
			}
			if len(nodes) != 3 {
				t.Errorf("expected R=3 nodes, got %d", len(nodes))
			}
		}()
	}

	wg.Wait()
}

// TestPlace_MutationDoesNotCorruptCache verifies that mutating the returned
// nodes slice does not affect a subsequent Place call (Project returns a copy).
func TestPlace_MutationDoesNotCorruptCache(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	ctx := context.Background()
	if err := client.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	nodes, err := client.Place(ctx, 0)
	if err != nil {
		t.Fatalf("Place: %v", err)
	}
	origID := nodes[0].ProviderID

	// Mutate the returned slice.
	nodes[0].ProviderID = 9999
	nodes[0].Endpoint = "corrupted"

	// A second Place for the same position must still return the original data.
	nodes2, err := client.Place(ctx, 0)
	if err != nil {
		t.Fatalf("Place (second): %v", err)
	}
	if nodes2[0].ProviderID != origID {
		t.Errorf("cache corrupted: expected provider %d, got %d", origID, nodes2[0].ProviderID)
	}
}

// TestNodes_ListsEveryNodeOnce verifies that Nodes walks every segment and
// stripe of the cached layout (refreshing a cold cache first) and carries each
// node's operator address: a client closes the connections to nodes it does
// not list.
func TestNodes_ListsEveryNodeOnce(t *testing.T) {
	client, cleanup := startFakeServer(t)
	defer cleanup()

	epoch, nodes, err := client.Nodes(context.Background())
	if err != nil {
		t.Fatalf("Nodes: %v", err)
	}
	if epoch != 42 {
		t.Errorf("Nodes reported epoch %d, want the cached layout's 42", epoch)
	}
	var ids []uint64
	for _, n := range nodes {
		ids = append(ids, n.ProviderID)
	}
	want := []uint64{1, 2, 3, 4, 5, 6, 10, 11, 12, 13, 14, 15}
	if fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Fatalf("Nodes listed providers %v, want %v", ids, want)
	}
	if nodes[0].Endpoint != "node1:9000" || nodes[0].OperatorAddress != "0x000000000000000000000000000000000000dEaD" {
		t.Errorf("Nodes()[0] = %+v, want provider 1's endpoint and operator", nodes[0])
	}
}

// stagedServer answers each GetLayout only when the test says, with the
// layout of the epoch it sends on the call's channel (one node, whose
// provider id is the epoch): the test decides the order refreshes land in.
type stagedServer struct {
	layoutv1.UnimplementedLayoutServiceServer
	calls chan chan uint64
}

func (s *stagedServer) GetLayout(context.Context, *layoutv1.GetLayoutRequest) (*layoutv1.GetLayoutResponse, error) {
	answer := make(chan uint64)
	s.calls <- answer
	epoch := <-answer
	node := &layoutv1.Node{ProviderId: epoch, Endpoint: fmt.Sprintf("node%d:9000", epoch)}
	return &layoutv1.GetLayoutResponse{Epoch: epoch, R: 1, ChunkSize: 256,
		Segments: []*layoutv1.Segment{{Stripes: []*layoutv1.Stripe{{Nodes: []*layoutv1.Node{node}}}}}}, nil
}

// TestRefresh_AnOlderLayoutNeverReplacesANewer verifies that the cache only
// moves forward: of two refreshes in flight at once, the one answered first
// with the older layout lands last and is dropped, so the cache keeps naming
// the newer layout's nodes; a later epoch still replaces it.
func TestRefresh_AnOlderLayoutNeverReplacesANewer(t *testing.T) {
	srv := &stagedServer{calls: make(chan chan uint64)}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(gs, srv)
	go gs.Serve(lis) //nolint:errcheck
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	client := placement.New(conn)
	ctx := context.Background()
	refresh := func() chan error {
		done := make(chan error, 1)
		go func() { done <- client.Refresh(ctx) }()
		return done
	}
	nodes := func() uint64 {
		t.Helper()
		_, ns, err := client.Nodes(ctx)
		if err != nil || len(ns) != 1 {
			t.Fatalf("Nodes = %v, %v; want the one node", ns, err)
		}
		return ns[0].ProviderID
	}

	slow := refresh()
	slowAnswer := <-srv.calls
	fast := refresh()
	(<-srv.calls) <- 8
	if err := <-fast; err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	slowAnswer <- 7
	if err := <-slow; err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if epoch, _ := client.Epoch(ctx); epoch != 8 || nodes() != 8 {
		t.Fatalf("after epoch 7's answer landed last the cache holds epoch %d naming node %d, want epoch 8's", epoch, nodes())
	}

	later := refresh()
	(<-srv.calls) <- 9
	if err := <-later; err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if epoch, _ := client.Epoch(ctx); epoch != 9 || nodes() != 9 {
		t.Fatalf("after a refresh to epoch 9 the cache holds epoch %d naming node %d, want epoch 9's", epoch, nodes())
	}
}
