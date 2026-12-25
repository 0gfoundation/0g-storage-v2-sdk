package transfer

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// ---------------------------------------------------------------------------
// Fake LayoutService + real placement.Client harness
// ---------------------------------------------------------------------------

// fakeLayout is an in-process LayoutService serving a single segment (StartPos 0)
// of R=3 stripes at a fixed epoch and chunk size. NextTokens hands out
// monotonically increasing, non-overlapping reservations. Call counts are
// exported via atomics so tests can assert, e.g., that an empty upload never
// reserves tokens.
//
// SubmitUpload and CompleteUpload are likewise faked, per the layout.v1
// contract: onSubmit/onComplete are optional test-supplied hooks (nil selects
// a small built-in default — see SubmitUpload/CompleteUpload below). GetFile is
// not faked. ListFiles answers through
// onListFiles, GetStanding through onGetStanding and GetPrices through
// onGetPrices, which a listing, a standing or a prices test sets. Every call
// to the seven faked RPCs and to GetFileByHash is recorded for assertions; the mu-guarded fields
// below are read AND written only through methods that take mu, including the
// setters tests use to configure hooks after startCluster has already started
// serving — so configuring a fake from the test goroutine after the server
// goroutine is live is race-free.
type fakeLayout struct {
	layoutv1.UnimplementedLayoutServiceServer

	// epoch, stripes and units are read under mu where replaceNode may
	// change them.
	epoch       uint64
	chunkSize   int64
	maxFileSize int64             // GetLayout's max_file_size
	stripes     [][]string        // stripe index -> ordered endpoints (head..tail)
	units       [][]*fakeUnit     // the units behind stripes, which CompleteUpload probes
	ids         map[string]uint64 // provider id of an endpoint replaceNode added
	operators   map[string]string // operator address of an endpoint, for secure dials

	nextStart   atomic.Uint64
	tokenCalls  atomic.Int64
	layoutCalls atomic.Int64
	// layoutBlips is how many more GetLayout calls fail as Unavailable.
	layoutBlips atomic.Int64

	mu            sync.Mutex
	nextFileID    uint64
	submitCalls   []*layoutv1.SubmitUploadRequest
	tokenReqs     []*layoutv1.NextTokensRequest
	completeCalls []*layoutv1.CompleteUploadRequest
	onSubmit      func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error)
	onComplete    func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error)
	onNextTokens  func(*layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error)
	listReqs      []*layoutv1.ListFilesRequest
	onListFiles   func(*layoutv1.ListFilesRequest) (*layoutv1.ListFilesResponse, error)
	standingReqs  []*layoutv1.GetStandingRequest
	onGetStanding func(*layoutv1.GetStandingRequest) (*layoutv1.GetStandingResponse, error)
	pricesReqs    []*layoutv1.GetPricesRequest
	onGetPrices   func(*layoutv1.GetPricesRequest) (*layoutv1.GetPricesResponse, error)
	byHash        map[string]*layoutv1.GetFileByHashResponse // hex data hash -> answer
	byHashReqs    []*layoutv1.GetFileByHashRequest
	ticketReqs    []*layoutv1.GetReadTicketsRequest
	onReadTickets func(*layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error)
}

// GetReadTickets records the call and answers with onReadTickets,
// Unimplemented when none is set.
func (s *fakeLayout) GetReadTickets(_ context.Context, req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
	s.mu.Lock()
	s.ticketReqs = append(s.ticketReqs, req)
	on := s.onReadTickets
	s.mu.Unlock()
	if on == nil {
		return nil, status.Error(codes.Unimplemented, "fake: no GetReadTickets")
	}
	return on(req)
}

func (s *fakeLayout) setOnReadTickets(f func(*layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onReadTickets = f
}

func (s *fakeLayout) readTicketCalls() []*layoutv1.GetReadTicketsRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ticketReqs)
}

// serveFileByHash makes GetFileByHash answer the copies' data hash with the
// first copy's size, chunk size and chunk hashes and every copy's positions,
// in order; any other hash is NotFound. The copies are uploads of one file.
func (s *fakeLayout) serveFileByHash(copies ...stored) {
	resp := &layoutv1.GetFileByHashResponse{FileSize: copies[0].FileSize, ChunkSize: copies[0].ChunkSize, ChunkHashes: copies[0].ChunkHashes}
	for i, m := range copies {
		resp.Copies = append(resp.Copies, &layoutv1.FileCopy{FileId: uint64(100 + i), Positions: m.positions})
	}
	hash, err := hex.DecodeString(copies[0].DataHash)
	if err != nil {
		panic(err)
	}
	s.serveByHash(hash, resp)
}

// serveByHash makes GetFileByHash answer hash with resp as given: copies,
// positions and tickets the test chose.
func (s *fakeLayout) serveByHash(hash []byte, resp *layoutv1.GetFileByHashResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byHash == nil {
		s.byHash = map[string]*layoutv1.GetFileByHashResponse{}
	}
	s.byHash[hex.EncodeToString(hash)] = resp
}

func (s *fakeLayout) GetFileByHash(_ context.Context, req *layoutv1.GetFileByHashRequest) (*layoutv1.GetFileByHashResponse, error) {
	s.mu.Lock()
	s.byHashReqs = append(s.byHashReqs, req)
	resp := s.byHash[hex.EncodeToString(req.DataHash)]
	s.mu.Unlock()
	if resp == nil {
		return nil, status.Error(codes.NotFound, "fake: no available file has that data hash")
	}
	return resp, nil
}

func (s *fakeLayout) byHashRequests() []*layoutv1.GetFileByHashRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.byHashReqs)
}

// ListFiles records the call and answers with onListFiles.
func (s *fakeLayout) ListFiles(_ context.Context, req *layoutv1.ListFilesRequest) (*layoutv1.ListFilesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listReqs = append(s.listReqs, req)
	return s.onListFiles(req)
}

// GetStanding records the call and answers with onGetStanding.
func (s *fakeLayout) GetStanding(_ context.Context, req *layoutv1.GetStandingRequest) (*layoutv1.GetStandingResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.standingReqs = append(s.standingReqs, req)
	return s.onGetStanding(req)
}

// GetPrices records the call and answers with onGetPrices.
func (s *fakeLayout) GetPrices(_ context.Context, req *layoutv1.GetPricesRequest) (*layoutv1.GetPricesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pricesReqs = append(s.pricesReqs, req)
	return s.onGetPrices(req)
}

func (s *fakeLayout) GetLayout(_ context.Context, _ *layoutv1.GetLayoutRequest) (*layoutv1.GetLayoutResponse, error) {
	s.layoutCalls.Add(1)
	if s.layoutBlips.Add(-1) >= 0 {
		return nil, status.Error(codes.Unavailable, "layout restarting")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	stripes := make([]*layoutv1.Stripe, len(s.stripes))
	for i, eps := range s.stripes {
		nodes := make([]*layoutv1.Node, len(eps))
		for j, ep := range eps {
			id, ok := s.ids[ep]
			if !ok {
				id = uint64(i*100 + j + 1)
			}
			nodes[j] = &layoutv1.Node{ProviderId: id, Endpoint: ep, OperatorAddress: s.operators[ep]}
		}
		stripes[i] = &layoutv1.Stripe{Nodes: nodes}
	}
	return &layoutv1.GetLayoutResponse{
		Epoch:       s.epoch,
		R:           3,
		ChunkSize:   s.chunkSize,
		MaxFileSize: s.maxFileSize,
		Segments:    []*layoutv1.Segment{{StartPos: 0, Stripes: stripes}},
	}, nil
}

// NextTokens records the call and, absent an onNextTokens hook, hands out the
// next reservation off nextStart.
func (s *fakeLayout) NextTokens(_ context.Context, req *layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
	s.tokenCalls.Add(1)
	s.mu.Lock()
	s.tokenReqs = append(s.tokenReqs, req)
	hook := s.onNextTokens
	s.mu.Unlock()

	if hook != nil {
		return hook(req)
	}
	start := s.nextStart.Add(uint64(req.Count)) - uint64(req.Count)
	return &layoutv1.NextTokensResponse{StartPos: start, Epoch: s.epoch, WriteCapability: fakeCap(start, uint64(req.Count))}, nil
}

// replaceNode puts u, serving at endpoint, in slot j of stripe i under a
// provider id the layout never named, and moves the epoch on: the node that
// held the slot is gone from the layout, as after a replacement.
func (s *fakeLayout) replaceNode(i, j int, u *fakeUnit, endpoint string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids == nil {
		s.ids = make(map[string]uint64)
	}
	s.ids[endpoint] = uint64(1000 + len(s.ids))
	s.stripes[i] = append([]string(nil), s.stripes[i]...)
	s.stripes[i][j] = endpoint
	s.units[i] = append([]*fakeUnit(nil), s.units[i]...)
	s.units[i][j] = u
	s.epoch++
}

// setOnSubmit/setOnComplete configure the SubmitUpload/CompleteUpload hooks.
// Safe to call any time (even after the gRPC server is already serving,
// which is the normal case: startCluster returns *fakeLayout already wired
// into a running server) because both the setter and the handler take mu.
func (s *fakeLayout) setOnSubmit(f func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onSubmit = f
}

func (s *fakeLayout) setOnComplete(f func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onComplete = f
}

// setOnNextTokens configures the NextTokens hook; same mu-guarded pattern as
// setOnSubmit/setOnComplete, so it is safe to call on a live server.
func (s *fakeLayout) setOnNextTokens(f func(*layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onNextTokens = f
}

// SubmitUpload records the call and, absent an onSubmit hook, behaves like a
// trivial always-fresh allocator: a new file_id and a token reservation off
// the same nextStart counter NextTokens uses (so positions never collide
// across the two RPCs), with no dedup/resume.
func (s *fakeLayout) SubmitUpload(_ context.Context, req *layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
	s.mu.Lock()
	s.submitCalls = append(s.submitCalls, req)
	hook := s.onSubmit
	s.mu.Unlock()

	if hook != nil {
		return hook(req)
	}
	return s.allocate(req)
}

// allocate is SubmitUpload's default answer: a new file and a reservation off
// nextStart.
func (s *fakeLayout) allocate(req *layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
	n, err := NumChunks(req.FileSize, s.chunkSize)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}
	var start uint64
	if n > 0 {
		start = s.nextStart.Add(uint64(n)) - uint64(n)
	}

	s.mu.Lock()
	s.nextFileID++
	fileID := s.nextFileID
	s.mu.Unlock()

	return &layoutv1.SubmitUploadResponse{FileId: fileID, StartPos: start, ChunkSize: s.chunkSize, WriteCapability: fakeCap(start, uint64(n))}, nil
}

// fakeCap is the capability the fake layout grants for count positions from
// start: opaque to the client, legible to a test.
func fakeCap(start, count uint64) []byte {
	return []byte(fmt.Sprintf("cap:%d+%d", start, count))
}

// CompleteUpload records the call and, absent an onComplete hook, probes the
// units as the layout does: AVAILABLE when every replica of every position
// holds DATA whose leaf is the file's chunk hash there (those of the last
// SubmitUpload), else PENDING naming each replica that does not.
func (s *fakeLayout) CompleteUpload(_ context.Context, req *layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
	s.mu.Lock()
	s.completeCalls = append(s.completeCalls, req)
	hook := s.onComplete
	var packed []byte
	if n := len(s.submitCalls); n > 0 {
		packed = s.submitCalls[n-1].ChunkHashes
	}
	stripes, units := s.stripes, s.units
	s.mu.Unlock()

	if hook != nil {
		return hook(req)
	}
	leaves, err := datahash.Unpack(packed)
	if err != nil || len(leaves) != len(req.Positions) {
		return nil, status.Errorf(codes.InvalidArgument, "fake: %d positions for %d chunk hashes", len(req.Positions), len(leaves))
	}
	var failures []*layoutv1.ProbeFailure
	for i, pos := range req.Positions {
		stripe := pos % uint64(len(units))
		for j, u := range units[stripe] {
			f := &layoutv1.ProbeFailure{Position: pos, Endpoint: stripes[stripe][j]}
			u.mu.Lock()
			data, ok := u.store[pos]
			switch {
			case u.alwaysDown:
				f.Unreachable = true
			case ok && datahash.Leaf(data) == leaves[i]:
				f = nil
			case ok:
				f.State, f.HashMismatch = "DATA", true
			case u.holes[pos]:
				f.State = "HOLE"
			default:
				f.State = "EMPTY"
			}
			u.mu.Unlock()
			if f != nil {
				failures = append(failures, f)
			}
		}
	}
	if len(failures) > 0 {
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_PENDING, Failures: failures}, nil
	}
	return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE}, nil
}

// --- read helpers on the Submit/Complete call logs (take mu) ---

func (s *fakeLayout) submitCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.submitCalls)
}

func (s *fakeLayout) lastSubmit() *layoutv1.SubmitUploadRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.submitCalls) == 0 {
		return nil
	}
	return s.submitCalls[len(s.submitCalls)-1]
}

func (s *fakeLayout) tokenRequests() []*layoutv1.NextTokensRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*layoutv1.NextTokensRequest(nil), s.tokenReqs...)
}

func (s *fakeLayout) completeCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.completeCalls)
}

func (s *fakeLayout) completeCallAt(i int) *layoutv1.CompleteUploadRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.completeCalls[i]
}

// startCluster starts the six units as two stripes of three (head, mid, tail)
// and a real placement.Client backed by a fakeLayout wired to their endpoints.
// Units are started as-is: configure knobs (e.g. alwaysDown) on the *fakeUnit
// values before calling. Even positions route to stripe 0, odd to stripe 1.
func startCluster(t *testing.T, chunkSize int64, s0, s1 [3]*fakeUnit) (*placement.Client, *fakeLayout) {
	t.Helper()
	conn, srv := startClusterConn(t, chunkSize, s0, s1)
	return placement.New(conn), srv
}

// startClusterConn does exactly what startCluster does, but returns the raw
// *grpc.ClientConn to the layout service instead of wrapping it in a
// *placement.Client — UploadFile takes a grpc.ClientConnInterface directly
// (it builds its own placement.Client internally), so its tests need the
// connection itself rather than an already-wrapped one.
func startClusterConn(t *testing.T, chunkSize int64, s0, s1 [3]*fakeUnit) (*grpc.ClientConn, *fakeLayout) {
	t.Helper()
	stripe0 := []string{startFake(t, s0[0]), startFake(t, s0[1]), startFake(t, s0[2])}
	stripe1 := []string{startFake(t, s1[0]), startFake(t, s1[1]), startFake(t, s1[2])}
	srv := &fakeLayout{epoch: 7, chunkSize: chunkSize, stripes: [][]string{stripe0, stripe1}, units: [][]*fakeUnit{s0[:], s1[:]}}
	return serveLayout(t, srv), srv
}

// serveLayout serves srv on 127.0.0.1:0 and returns a plaintext connection to
// it, both torn down on cleanup.
func serveLayout(t testing.TB, srv *fakeLayout) *grpc.ClientConn {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.GracefulStop)

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial layout: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// newStripes returns two fresh stripes of three units sharing one seqClock.
func newStripes() (clk *seqClock, s0, s1 [3]*fakeUnit) {
	clk = &seqClock{}
	for i := range s0 {
		s0[i] = newFakeUnit(clk)
		s1[i] = newFakeUnit(clk)
	}
	return clk, s0, s1
}

// insecureOpts dials the plaintext fake cluster: the fake units and layout are
// plain gRPC servers with no TLS identity, so these end-to-end tests opt out of
// the verified-TLS default. The secure node/layout dials are covered separately
// (secure_transport_test.go) against authtls.ServerTLS fakes.
// CompleteRetryBackoff is tiny so the PENDING-path tests do not sit out the
// production pause (a second, doubling); the backoff itself has its own test.
// Likewise testRetry: a scripted-down unit is given up on after its
// RetriesPerReplica retries, a millisecond apart.
var insecureOpts = testRetry(Options{InsecureTransport: true, CompleteRetryBackoff: time.Millisecond})

// testRetry gives opts, where unset, no data-path retry window and a 1ms
// backoff: a unit scripted down is given up on after exactly its
// RetriesPerReplica retries, the counts the tests assert, at no wall-clock
// cost. The window and the backoff have their own tests (outage_test.go).
func testRetry(opts Options) Options {
	if opts.RetryWindow == 0 {
		opts.RetryWindow = -1
	}
	if opts.RetryBackoff == 0 {
		opts.RetryBackoff = time.Millisecond
	}
	return opts
}

// testUser is the address the transfer unit tests bill their uploads to; the
// fake layout accepts any user.
const testUser = "0x00000000000000000000000000000000000000a1"

// stored is an upload's manifest and the positions it completed with, which
// the tests read and the manifest does not record.
type stored struct {
	Manifest
	positions []uint64
}

// uploadAs uploads r as user's file through a Client made for it and closed
// after, as the package-level UploadFile does, answering the positions too.
func uploadAs(ctx context.Context, conn grpc.ClientConnInterface, user string, r io.ReadSeeker, size int64, opts Options) (uint64, stored, error) {
	opts, err := resolveOptions([]Options{opts})
	if err != nil {
		return 0, stored{}, err
	}
	c := newClient(layoutv1.NewLayoutServiceClient(conn), placement.New(conn), opts)
	defer c.Close()
	id, m, positions, err := c.upload(ctx, user, As{}, r, size, nil)
	return id, stored{Manifest: m, positions: positions}, err
}

// uploadForTest uploads r as testUser's file through the fake layout, as
// UploadFile does. The fake's SubmitUpload reserves from the same counter
// NextTokens uses, so a file's first positions are the same ones a bare
// reservation would have produced.
func uploadForTest(ctx context.Context, conn grpc.ClientConnInterface, r io.ReadSeeker, size int64, opts Options) (stored, error) {
	_, m, err := uploadAs(ctx, conn, testUser, r, size, opts)
	return m, err
}

// readHash reads the stored file with dataHash whole as a hot node does,
// FileByHash then ReadRange, over a Client made for it and closed after.
func readHash(ctx context.Context, conn grpc.ClientConnInterface, dataHash []byte, w io.Writer, opts Options) error {
	opts, err := resolveOptions([]Options{opts})
	if err != nil {
		return err
	}
	c := newClient(layoutv1.NewLayoutServiceClient(conn), placement.New(conn), opts)
	defer c.Close()
	f, err := c.FileByHash(ctx, dataHash, nil)
	if err != nil {
		return err
	}
	return c.ReadRange(ctx, f, 0, f.FileSize, w)
}

// readStored makes srv answer m's data hash with m as its one copy and reads
// it whole with readHash.
func readStored(ctx context.Context, conn grpc.ClientConnInterface, srv *fakeLayout, m stored, w io.Writer, opts Options) error {
	srv.serveFileByHash(m)
	dh, err := hex.DecodeString(m.DataHash)
	if err != nil {
		return err
	}
	return readHash(ctx, conn, dh, w, opts)
}

// mkData returns n deterministic bytes so a round-trip can be compared exactly.
func mkData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + 13)
	}
	return b
}

func allUnits(s0, s1 [3]*fakeUnit) []*fakeUnit {
	return []*fakeUnit{s0[0], s0[1], s0[2], s1[0], s1[1], s1[2]}
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// 1. A five-chunk upload over two stripes commits at contiguous positions 0..4;
// every chunk's bytes reach the tail of its stripe and the manifest validates.
func TestUpload_HappyMultiChunk_ContiguousPositions(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)

	const size = 5 * 64
	data := mkData(size)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	if want := []uint64{0, 1, 2, 3, 4}; !reflect.DeepEqual(m.positions, want) {
		t.Errorf("positions = %v, want %v", m.positions, want)
	}
	if m.ChunkSize != 64 || m.FileSize != size {
		t.Errorf("manifest header = {ChunkSize:%d FileSize:%d}, want {64 %d}", m.ChunkSize, m.FileSize, size)
	}
	if err := m.Validate(); err != nil {
		t.Errorf("manifest should validate: %v", err)
	}

	for i, pos := range m.positions {
		tail := s0[2]
		if pos%2 == 1 {
			tail = s1[2]
		}
		got, ok := tail.stored(pos)
		want := data[i*64 : i*64+64]
		if !ok || !bytes.Equal(got, want) {
			t.Errorf("chunk %d at pos %d: stripe tail stored=%q ok=%v, want %q", i, pos, got, ok, want)
		}
	}
}

// 2. Upload then a read back reproduces the file byte-for-byte, in order, with more
// chunks than downloadConcurrency (so the concurrent read path is exercised —
// run under -race) and a short tail chunk.
func TestUploadDownload_RoundTrip(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 9*64 + 40 // 10 chunks (> downloadConcurrency+1), tail = 40 bytes
	data := mkData(size)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if len(m.positions) != 10 {
		t.Fatalf("expected 10 chunks, got %d", len(m.positions))
	}

	var out bytes.Buffer
	if err := readStored(context.Background(), conn, srv, m, &out, insecureOpts); err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(out.Bytes(), data) {
		t.Errorf("round-trip mismatch: got %d bytes, want %d", out.Len(), size)
	}
}

// 3. Stripe 0's head is permanently down. Every even position (routed to
// stripe 0) fails to commit and is re-tokened onto an odd position (stripe 1),
// so all committed positions are odd; the failed even positions are left to the
// layout; the file still round-trips.
func TestUpload_Stripe0HeadDown_ReTokensToStripe1(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true // stripe 0 head permanently down
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 5 * 64
	data := mkData(size)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	for i, pos := range m.positions {
		if pos%2 != 1 {
			t.Errorf("chunk %d committed to even pos %d (dead stripe 0)", i, pos)
		}
		got, ok := s1[2].stored(pos)
		want := data[i*64 : i*64+64]
		if !ok || !bytes.Equal(got, want) {
			t.Errorf("chunk %d at pos %d not on stripe 1 tail: stored=%q ok=%v", i, pos, got, ok)
		}
	}

	// The failed even positions stay issued to the file and the layout releases
	// them at completion; the client never fills a node (node Fill is
	// layout-only).
	for i, u := range s0 {
		if got := u.count("Fill"); got != 0 {
			t.Errorf("stripe 0 replica %d received %d client Fill calls, want 0 (layout-only now)", i, got)
		}
	}

	var out bytes.Buffer
	if err := readStored(context.Background(), conn, srv, m, &out, insecureOpts); err != nil {
		t.Fatalf("read after re-token: %v", err)
	}
	if !bytes.Equal(out.Bytes(), data) {
		t.Error("round-trip mismatch after re-token")
	}
}

// 3a. Capacity: stripe 0's head is FULL (the node's structured
// CAPACITY_EXHAUSTED rejection), not down. Every even position fails
// non-committally after exactly ONE Write on the full head — capacity is never
// retried per-replica, unlike the down head in test 3, which burns
// 1+DefaultRetriesPerReplica attempts per position — and the chunk is
// re-tokened onto stripe 1 through uploadChunk's re-token path. The failed
// even positions are left to the layout; the file still round-trips.
func TestUpload_Stripe0HeadFull_ReTokensWithoutPerReplicaRetry(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysFull = true // stripe 0 head at quota: even positions cannot commit
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 3 * 64
	data := mkData(size)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	for i, pos := range m.positions {
		if pos%2 != 1 {
			t.Errorf("chunk %d committed to even pos %d (stripe 0 head is full)", i, pos)
		}
		got, ok := s1[2].stored(pos)
		want := data[i*64 : (i+1)*64]
		if !ok || !bytes.Equal(got, want) {
			t.Errorf("chunk %d at pos %d not on stripe 1 tail: stored=%q ok=%v", i, pos, got, ok)
		}
	}

	// Chunk 0 gives up reserved pos 0; chunk 2 gives up reserved pos 2, then
	// the re-tokened (still even) pos 4, before committing at pos 5. Each even
	// position cost the full head exactly ONE Write: the capacity rejection is
	// decided on the first attempt, never retried per-replica.
	head := s0[0]
	for _, pos := range []uint64{0, 2, 4} {
		if got := head.countAt("Write", pos); got != 1 {
			t.Errorf("full head Write count at pos %d = %d, want exactly 1 (no per-replica retry on capacity)", pos, got)
		}
	}
	if got := head.count("Write"); got != 3 {
		t.Errorf("full head total Write count = %d, want 3 (one per failed even position)", got)
	}

	// The layout releases the failed positions; the client fills nothing itself.
	if got := head.count("Fill"); got != 0 {
		t.Errorf("full head received %d client Fill calls, want 0 (layout-only now)", got)
	}

	var out bytes.Buffer
	if err := readStored(context.Background(), conn, srv, m, &out, insecureOpts); err != nil {
		t.Fatalf("read after capacity re-token: %v", err)
	}
	if !bytes.Equal(out.Bytes(), data) {
		t.Error("round-trip mismatch after capacity re-token")
	}
}

// 3b. Deterministic wiring proof for the #212 fix: uploadChunk re-tokens
// through retoken, so a seal wave hitting the re-token NextTokens call — the
// exact transient FailedPrecondition the layout's SEALING gate emits — is
// ridden through instead of failing the upload. Stripe 0's head is down, so
// the initial position 0 cannot commit; the FIRST re-token call is rejected
// with reconfig-pending and the SECOND is granted position 1 (stripe 1),
// where the chunk commits. A bare pc.Tokens call at uploadChunk's re-token
// site fails this test on the first rejection.
func TestUpload_ReTokenRidesThroughSealWave(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true // stripe 0 head down: even positions cannot commit
	conn, srv := startClusterConn(t, 64, s0, s1)

	var tokenCalls atomic.Int64
	srv.setOnNextTokens(func(req *layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
		switch tokenCalls.Add(1) {
		case 1: // the FIRST re-token: reject exactly as the SEALING gate does
			return nil, placement.Refuse(codes.FailedPrecondition, layoutv1.RefusalReason_REFUSAL_REASON_RECONFIG_PENDING, reconfigPendingMsg)
		default: // call 2: the retried re-token (the initial reservation is SubmitUpload's)
			start := srv.nextStart.Add(uint64(req.Count)) - uint64(req.Count)
			return &layoutv1.NextTokensResponse{StartPos: start, Epoch: srv.epoch}, nil
		}
	})

	const size = 64 // one chunk
	data := mkData(size)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), size,
		testRetry(Options{InsecureTransport: true, EpochWaitPoll: time.Millisecond, EpochWaitTimeout: time.Second}))
	if err != nil {
		t.Fatalf("Upload should ride through the seal wave, got: %v", err)
	}
	if want := []uint64{1}; !reflect.DeepEqual(m.positions, want) {
		t.Errorf("positions = %v, want %v (the freshly granted post-wave position)", m.positions, want)
	}
	if got := tokenCalls.Load(); got != 2 {
		t.Errorf("NextTokens calls = %d, want 2 (rejected re-token + granted re-token)", got)
	}
	if got, ok := s1[2].stored(1); !ok || !bytes.Equal(got, data) {
		t.Errorf("chunk not committed at re-tokened pos 1 on stripe 1 tail: ok=%v", ok)
	}
}

// 3c. A re-token rides out a transient control-plane failure the way
// SubmitUpload and CompleteUpload do. Stripe 0's head is down, so position 0
// cannot commit; the re-token NextTokens answers Unavailable once (a layout
// mid-restart) and the retry is granted position 1 (stripe 1), where the chunk
// commits. A re-token outside retryControlPlane fails the upload on that one
// Unavailable.
func TestUpload_ReTokenRetriesThroughATransientOutage(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true // stripe 0 head down: even positions cannot commit
	conn, srv := startClusterConn(t, 64, s0, s1)

	var tokenCalls atomic.Int64
	srv.setOnNextTokens(func(req *layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
		if tokenCalls.Add(1) == 1 { // the first re-token: the layout is restarting
			return nil, status.Error(codes.Unavailable, "layout restarting")
		}
		start := srv.nextStart.Add(uint64(req.Count)) - uint64(req.Count)
		return &layoutv1.NextTokensResponse{StartPos: start, Epoch: srv.epoch}, nil
	})

	const size = 64 // one chunk
	data := mkData(size)
	opts := insecureOpts
	opts.ControlPlaneBackoff = 5 * time.Millisecond
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), size, opts)
	if err != nil {
		t.Fatalf("Upload should ride out a transient re-token failure, got: %v", err)
	}
	if want := []uint64{1}; !reflect.DeepEqual(m.positions, want) {
		t.Errorf("positions = %v, want %v (the position the retried re-token was granted)", m.positions, want)
	}
	if got := tokenCalls.Load(); got != 2 {
		t.Errorf("NextTokens calls = %d, want 2 (one Unavailable, then granted)", got)
	}
	if got, ok := s1[2].stored(1); !ok || !bytes.Equal(got, data) {
		t.Errorf("chunk not committed at re-tokened pos 1 on stripe 1 tail: ok=%v", ok)
	}
}

// V-11: a re-token refused for a stripe down, which the layout marks retried,
// rides it out within control_plane_wait: a layout answering STRIPE_DOWN
// twice, then granting, completes the upload.
func TestUpload_ReTokenRidesThroughAStripeDown(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true // stripe 0 head down: even positions cannot commit
	conn, srv := startClusterConn(t, 64, s0, s1)
	var tokenCalls atomic.Int64
	srv.setOnNextTokens(func(req *layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
		if tokenCalls.Add(1) <= 2 {
			return nil, layoutRefusalErr(codes.Unavailable, layoutv1.RefusalReason_REFUSAL_REASON_STRIPE_DOWN)
		}
		start := srv.nextStart.Add(uint64(req.Count)) - uint64(req.Count)
		return &layoutv1.NextTokensResponse{StartPos: start, Epoch: srv.epoch}, nil
	})

	opts := insecureOpts
	opts.ControlPlaneBackoff = 5 * time.Millisecond
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(64)), 64, opts)
	if err != nil {
		t.Fatalf("Upload should ride out a stripe down that clears, got: %v", err)
	}
	if want := []uint64{1}; !reflect.DeepEqual(m.positions, want) || tokenCalls.Load() != 3 {
		t.Errorf("positions = %v after %d NextTokens calls, want %v after 3", m.positions, tokenCalls.Load(), want)
	}
}

// V-11: a stripe down that outlasts control_plane_wait fails the upload,
// naming the layout's refusal.
func TestUpload_AStripeDownPastTheWaitFailsNamingIt(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.setOnNextTokens(func(*layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
		return nil, layoutRefusalErr(codes.Unavailable, layoutv1.RefusalReason_REFUSAL_REASON_STRIPE_DOWN)
	})

	opts := insecureOpts
	opts.ControlPlaneWait = 200 * time.Millisecond
	opts.ControlPlaneBackoff = 5 * time.Millisecond
	_, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(64)), 64, opts)
	if r, ok := placement.RefusalOf(err); !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_STRIPE_DOWN {
		t.Fatalf("Upload = %v, want it to name the stripe down", err)
	}
	if got := srv.tokenCalls.Load(); got < 2 {
		t.Errorf("NextTokens calls = %d, want the stripe down retried within the wait", got)
	}
}

// 3d. A re-token refused by the file's retry budget fails the chunk at once
// with both causes: the layout's refusal, not retried and not called "still
// unavailable", and the full node that sent the chunk to re-token. Stripe 0's
// head is full, so position 0 fails, and the budget refuses the re-token.
func TestUpload_RetryBudgetRefusalKeepsTheNodeError(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysFull = true
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.setOnNextTokens(func(*layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
		return nil, layoutRefusalErr(codes.ResourceExhausted, layoutv1.RefusalReason_REFUSAL_REASON_RETRY_BUDGET)
	})

	opts := insecureOpts
	opts.ControlPlaneWait = 500 * time.Millisecond
	opts.ControlPlaneBackoff = 5 * time.Millisecond
	_, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(64)), 64, opts)
	if r, ok := placement.RefusalOf(err); !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_RETRY_BUDGET {
		t.Fatalf("Upload = %v, want the layout's retry-budget refusal", err)
	}
	if got := srv.tokenCalls.Load(); got != 1 {
		t.Errorf("NextTokens calls = %d, want 1: the retry budget is not retried", got)
	}
	if !IsNodeFull(err) {
		t.Errorf("Upload error %q dropped the full node that sent the chunk to re-token", err)
	}
	var nc ErrNotCommitted
	if !errors.As(err, &nc) || nc.Pos != 0 {
		t.Errorf("Upload error %q does not wrap pos 0's ErrNotCommitted", err)
	}
}

// 4. Both stripe heads are down, so no position can ever commit: the re-token
// budget is exhausted and Upload fails with an error naming the failing chunk
// and returns no manifest.
//
// This test passes the zero-value Options{}, so the combined per-head Write
// count doubles as proof that it resolves to DefaultReTokenAttempts (4): each
// of the 4 chain-write attempts burns 1+DefaultRetriesPerReplica Write RPCs
// against whichever head it lands on (see
// TestUpload_ReTokenAttempts_NonDefault_ExhaustsAfterOneAttempt for the same
// proof with a configured, non-default budget). The write cooldown is off:
// with it a chunk skips one write to a head given up on, and re-tokens at
// once instead (cooldown_test.go).
func TestUpload_BothHeadsDown_ReTokenExhausted(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true
	s1[0].alwaysDown = true
	conn, _ := startClusterConn(t, 64, s0, s1)

	const size = 64 // one chunk
	opts := insecureOpts
	opts.UnreachableCooldown = -1
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(size)), size, opts)
	if err == nil {
		t.Fatal("want error when re-token budget is exhausted, got nil")
	}
	if !strings.Contains(err.Error(), "chunk 0") {
		t.Errorf("error %q should name the failing chunk (chunk 0)", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("after %d attempts", DefaultReTokenAttempts)) {
		t.Errorf("error %q should report DefaultReTokenAttempts (%d) attempts", err, DefaultReTokenAttempts)
	}
	if status.Code(err) != codes.Unavailable {
		t.Errorf("error %q has code %v, want the down head's Unavailable", err, status.Code(err))
	}
	if m.FileSize != 0 || m.positions != nil {
		t.Errorf("no manifest should be returned on failure, got %+v", m)
	}
	wantWrites := DefaultReTokenAttempts * (1 + DefaultRetriesPerReplica)
	if got := s0[0].count("Write") + s1[0].count("Write"); got != wantWrites {
		t.Errorf("combined head Write attempts = %d, want %d (%d re-token attempts x %d writes each, proving Options{} resolved to DefaultReTokenAttempts)",
			got, wantWrites, DefaultReTokenAttempts, 1+DefaultRetriesPerReplica)
	}
}

// 4a. When every attempt fails, the upload's error wraps the last attempt's
// ErrNotCommitted: the replica that refused and why reach the caller. Both
// heads are full, so the caller sees the node's CAPACITY_EXHAUSTED refusal on
// the head of the last position tried (pos 3, stripe 1), not a bare "not
// committed".
func TestUpload_ReTokenExhausted_KeepsTheNodeError(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysFull = true
	s1[0].alwaysFull = true
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 64 // one chunk
	_, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(size)), size, insecureOpts)
	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("Upload error %v does not wrap the last attempt's ErrNotCommitted", err)
	}
	if nc.Pos != 3 || nc.Replica != srv.stripes[1][0] {
		t.Errorf("ErrNotCommitted = pos %d replica %s, want pos 3 on stripe 1's head %s", nc.Pos, nc.Replica, srv.stripes[1][0])
	}
	if !isCapacityExhausted(err) {
		t.Errorf("Upload error %v does not carry the node's CAPACITY_EXHAUSTED refusal", err)
	}
}

// 4b. Options.ReTokenAttempts configures the re-token budget: set to 1 (below
// DefaultReTokenAttempts' 4), Upload gives up after exactly one chain-write
// attempt instead of retrying at re-tokened positions three more times.
func TestUpload_ReTokenAttempts_NonDefault_ExhaustsAfterOneAttempt(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].alwaysDown = true
	s1[0].alwaysDown = true
	conn, _ := startClusterConn(t, 64, s0, s1)

	const size = 64 // one chunk
	const wantAttempts = 1
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(size)), size, testRetry(Options{InsecureTransport: true, ReTokenAttempts: wantAttempts}))
	if err == nil {
		t.Fatal("want error when re-token budget is exhausted, got nil")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("after %d attempts", wantAttempts)) {
		t.Errorf("error %q should report the configured ReTokenAttempts (%d), not DefaultReTokenAttempts (%d)", err, wantAttempts, DefaultReTokenAttempts)
	}
	if m.FileSize != 0 || m.positions != nil {
		t.Errorf("no manifest should be returned on failure, got %+v", m)
	}
	wantWrites := wantAttempts * (1 + DefaultRetriesPerReplica)
	if got := s0[0].count("Write") + s1[0].count("Write"); got != wantWrites {
		t.Errorf("combined head Write attempts = %d, want %d (%d re-token attempt x %d writes, proving ReTokenAttempts=%d took effect instead of the default %d)",
			got, wantWrites, wantAttempts, 1+DefaultRetriesPerReplica, wantAttempts, DefaultReTokenAttempts)
	}
}

// 5. An empty file yields {ChunkSize, 0, []} without ever calling NextTokens or
// contacting a unit; reading it back writes nothing.
func TestUpload_EmptyFile_NoTokensNoWrites(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(nil), 0, insecureOpts)
	if err != nil {
		t.Fatalf("Upload empty: %v", err)
	}
	if m.ChunkSize != 64 || m.FileSize != 0 || len(m.positions) != 0 {
		t.Errorf("empty manifest = %+v, want {64 0 []}", m)
	}
	if err := m.Validate(); err != nil {
		t.Errorf("empty manifest should validate: %v", err)
	}
	if got := srv.tokenCalls.Load(); got != 0 {
		t.Errorf("NextTokens called %d times for an empty file, want 0", got)
	}
	for _, u := range allUnits(s0, s1) {
		if got := u.methods(); len(got) != 0 {
			t.Errorf("empty upload must not contact a unit, got %v", got)
		}
	}

	var out bytes.Buffer
	if err := readStored(context.Background(), conn, srv, m, &out, insecureOpts); err != nil {
		t.Fatalf("read empty: %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("read of empty manifest wrote %d bytes, want 0", out.Len())
	}
}

// 7a. A reader that ends before the declared size is a clear error.
func TestUpload_ReaderShorterThanSize_Error(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)

	_, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(10)), 64, insecureOpts)
	if err == nil {
		t.Fatal("want error for a reader shorter than the declared size, got nil")
	}
	if !strings.Contains(err.Error(), "want declared size") {
		t.Errorf("error %q should report a short reader", err)
	}
}

// 7b. A reader with more data than the declared size is a clear error.
func TestUpload_ReaderLongerThanSize_Error(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)

	_, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(64)), 10, insecureOpts)
	if err == nil {
		t.Fatal("want error for a reader longer than the declared size, got nil")
	}
	if !strings.Contains(err.Error(), "more than the declared size") {
		t.Errorf("error %q should report a long reader", err)
	}
}

// Read error composition: a chunk lost on every replica (EMPTY at the
// commit point too) must surface ErrMissingChunk through the concurrent fetch —
// exercising the cancel-on-first-error machinery — and, as it is the first
// chunk, write nothing.
func TestReadRange_ChunkFetchFailure_SurfacesError(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 6 * 64 // 6 chunks, > downloadConcurrency
	data := mkData(size)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), int64(size), insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	// Tamper: wipe the FIRST chunk's bytes from every replica of its stripe:
	// a verified read may start at any of them.
	pos := m.positions[0]
	for _, u := range stripeOf(pos, s0, s1) {
		u.mu.Lock()
		delete(u.store, pos)
		u.mu.Unlock()
	}

	var out bytes.Buffer
	err = readStored(context.Background(), conn, srv, m, &out, insecureOpts)
	if err == nil {
		t.Fatal("read: expected error for missing chunk, got nil")
	}
	var mc ErrMissingChunk
	if !errors.As(err, &mc) {
		t.Fatalf("read error = %v, want ErrMissingChunk", err)
	}
	if mc.Pos != pos {
		t.Errorf("ErrMissingChunk.Pos = %d, want %d", mc.Pos, pos)
	}
	if out.Len() != 0 {
		t.Errorf("read wrote %d bytes despite error, want 0", out.Len())
	}
}

// ---------------------------------------------------------------------------
// UploadFile tests
// ---------------------------------------------------------------------------

// 8. Full flow: Submit is recorded with the user and the uploaded bytes' data
// hash and chunk hashes; chunks are chain-written starting at
// SubmitUpload's start_pos; CompleteUpload is called once with exactly the
// committed positions and reports AVAILABLE; the returned fileID and manifest
// reflect the write.
func TestUploadFile_HappyFlow_SubmitWriteComplete_Available(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 5 * 64
	data := mkData(size)
	fileID, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if fileID == 0 {
		t.Error("fileID should be non-zero")
	}

	if got := srv.submitCallCount(); got != 1 {
		t.Fatalf("submit calls = %d, want 1", got)
	}
	sub := srv.lastSubmit()
	if sub.User != "0xabc" {
		t.Errorf("submit user = %q, want 0xabc", sub.User)
	}
	if sub.FileSize != size {
		t.Errorf("submit file_size = %d, want %d", sub.FileSize, size)
	}
	wantHash, err := datahash.Compute(bytes.NewReader(data), size, 64)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(sub.DataHash, wantHash.DataHash[:]) {
		t.Errorf("submit data_hash = %x, want %x", sub.DataHash, wantHash.DataHash)
	}
	if !bytes.Equal(sub.ChunkHashes, datahash.Pack(wantHash.Leaves)) {
		t.Errorf("submit chunk_hashes = %x, want %x", sub.ChunkHashes, datahash.Pack(wantHash.Leaves))
	}

	if want := []uint64{0, 1, 2, 3, 4}; !reflect.DeepEqual(m.positions, want) {
		t.Errorf("positions = %v, want %v", m.positions, want)
	}
	for i, pos := range m.positions {
		tail := s0[2]
		if pos%2 == 1 {
			tail = s1[2]
		}
		got, ok := tail.stored(pos)
		want := data[i*64 : i*64+64]
		if !ok || !bytes.Equal(got, want) {
			t.Errorf("chunk %d at pos %d: stripe tail stored=%q ok=%v, want %q", i, pos, got, ok, want)
		}
	}

	if got := srv.completeCallCount(); got != 1 {
		t.Fatalf("complete calls = %d, want 1", got)
	}
	completed := srv.completeCallAt(0)
	if completed.FileId != fileID {
		t.Errorf("complete file_id = %d, want %d", completed.FileId, fileID)
	}
	if !reflect.DeepEqual(completed.Positions, m.positions) {
		t.Errorf("complete positions = %v, want %v", completed.Positions, m.positions)
	}
}

// A layout outage of several seconds — an upgrade, a host reboot — is ridden
// out by default: submits keep retrying Unavailable for
// DefaultControlPlaneWait rather than failing the upload.
func TestUploadFile_RidesOutALayoutOutageByDefault(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	back := time.Now().Add(6 * time.Second) // longer than a crash restart
	srv.setOnSubmit(func(req *layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		if time.Now().After(back) {
			return srv.allocate(req)
		}
		return nil, status.Error(codes.Unavailable, "layout restarting")
	})
	const size = 2 * 64
	opts := Options{InsecureTransport: true}
	if _, _, err := UploadFile(context.Background(), conn, testUser, bytes.NewReader(mkData(size)), size, opts); err != nil {
		t.Fatalf("UploadFile across a 6s layout outage: %v", err)
	}
	// Retries stay a couple of seconds apart however long the outage, so the
	// upload goes on soon after the layout is back.
	if late := time.Since(back); late > 3*time.Second {
		t.Fatalf("the upload went on %v after the layout was back, want within 3s", late)
	}
}

// 9. A dedup hit (SubmitUpload returns Dedup:true) performs no chunking at
// all: no unit is contacted, CompleteUpload is never called, and the
// returned manifest is the one the client computed while hashing, marked
// Dedup: the data hash commits to the chunk size, the size and the leaves,
// so it is the stored file's, and no lookup is made; fileID still comes back.
func TestUploadFile_DedupAnswersTheComputedManifest(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	const size = 5*64 + 10
	data := mkData(size)
	_, fresh, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	units := allUnits(s0, s1)
	before := make([]int, len(units))
	for i, u := range units {
		before[i] = len(u.methods())
	}

	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: 42, ChunkSize: 64, Dedup: true}, nil
	})
	completes := srv.completeCallCount()
	fileID, m, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if fileID != 42 {
		t.Errorf("fileID = %d, want 42", fileID)
	}
	if !m.Dedup || m.ChunkSize != 64 || m.FileSize != size || m.DataHash != fresh.DataHash || !bytes.Equal(m.ChunkHashes, fresh.ChunkHashes) {
		t.Errorf("manifest = %+v, want the fresh upload's chunking and hashes, marked Dedup", m)
	}
	for i, u := range units {
		if got := u.methods(); len(got) != before[i] {
			t.Errorf("dedup upload must not contact a unit, got %v", got[before[i]:])
		}
	}
	if got := srv.completeCallCount(); got != completes {
		t.Errorf("complete calls = %d, want none on dedup", got-completes)
	}
}

// 10. A resume (SubmitUpload returns the ORIGINAL start_pos of an interrupted
// prior attempt) asks the layout which chunks are already stored and writes
// only the rest: a chunk every replica holds is not sent again. Here the
// prior attempt committed chunks 0-2, reached only the head with chunk 3, and
// never got to chunk 4.
func TestUploadFile_Resume_SkipsStoredChunks(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 5 * 64
	const resumeFileID = 7
	data := mkData(size)
	preload := func(u *fakeUnit, pos int) {
		u.mu.Lock()
		u.store[uint64(pos)] = append([]byte(nil), data[pos*64:pos*64+64]...)
		u.mu.Unlock()
	}
	for pos := 0; pos < 3; pos++ {
		for _, u := range stripeOf(uint64(pos), s0, s1) {
			preload(u, pos)
		}
	}
	preload(stripeOf(3, s0, s1)[0], 3)

	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: resumeFileID, StartPos: 0, ChunkSize: 64}, nil
	})

	fileID, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if fileID != resumeFileID {
		t.Errorf("fileID = %d, want %d", fileID, resumeFileID)
	}
	if want := []uint64{0, 1, 2, 3, 4}; !reflect.DeepEqual(m.positions, want) {
		t.Errorf("positions = %v, want %v", m.positions, want)
	}
	for _, u := range allUnits(s0, s1) {
		for pos := uint64(0); pos < 3; pos++ {
			if n := u.countAt("Write", pos); n != 0 {
				t.Errorf("stored chunk at pos %d was written %d more times", pos, n)
			}
		}
	}
	for pos := uint64(3); pos < 5; pos++ {
		for _, u := range stripeOf(pos, s0, s1) {
			if got, ok := u.stored(pos); !ok || !bytes.Equal(got, data[pos*64:pos*64+64]) {
				t.Errorf("pos %d: a replica does not hold the chunk", pos)
			}
		}
	}
	if got := srv.completeCallCount(); got != 2 {
		t.Fatalf("complete calls = %d, want 2 (the question, then the completion)", got)
	}
	if completed := srv.completeCallAt(1); !reflect.DeepEqual(completed.Positions, m.positions) {
		t.Errorf("complete positions = %v, want %v", completed.Positions, m.positions)
	}
}

// 10'. A resume whose every chunk is already stored writes nothing: the
// layout's answer to the question is AVAILABLE, and that finishes the upload.
func TestUploadFile_Resume_EverythingStored_NoWrites(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 3*64 + 10
	data := mkData(size)
	for pos := 0; pos < 4; pos++ {
		for _, u := range stripeOf(uint64(pos), s0, s1) {
			u.mu.Lock()
			u.store[uint64(pos)] = append([]byte(nil), data[pos*64:min(pos*64+64, size)]...)
			u.mu.Unlock()
		}
	}
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: 9, StartPos: 0, ChunkSize: 64}, nil
	})

	_, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if want := []uint64{0, 1, 2, 3}; !reflect.DeepEqual(m.positions, want) || m.FileSize != size || m.DataHash == "" {
		t.Errorf("manifest = %+v, want positions %v, size %d and the data hash", m, want, size)
	}
	for _, u := range allUnits(s0, s1) {
		if n := u.count("Write"); n != 0 {
			t.Errorf("a replica got %d Writes, want none", n)
		}
	}
}

// 10a. Another writer's DATA at one of the upload's positions fails the
// upload as corruption: with every write under a capability, it means the
// position was issued twice, which a re-token would hide.
func TestUploadFile_ForeignDataAtAPosition_IsCorruption(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)

	const size = 3 * 64
	foreign := []byte("another upload's chunk")
	s0[0].mu.Lock()
	s0[0].store[0] = foreign // the head of position 0's chain
	s0[0].mu.Unlock()

	_, _, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(mkData(size)), size, insecureOpts)
	if err == nil || !strings.Contains(err.Error(), "corruption") {
		t.Fatalf("UploadFile over foreign DATA = %v, want a corruption error", err)
	}
	if got, _ := s0[0].stored(0); !bytes.Equal(got, foreign) {
		t.Errorf("the foreign DATA at pos 0 was disturbed: %q", got)
	}
}

// A secure upload needs the user's key: a secure node writes only for the user
// a capability names, proven by the key's certificate on the node dial. Without
// one, UploadFile refuses before submitting, rather than having every write
// refused.
func TestUploadFile_SecureNeedsUserKey(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	_, _, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(mkData(64)), 64, Options{})
	if err == nil || !strings.Contains(err.Error(), "UserKey") {
		t.Fatalf("UploadFile without a UserKey = %v, want an error naming Options.UserKey", err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.submitCalls) != 0 {
		t.Errorf("%d SubmitUpload calls, want none", len(srv.submitCalls))
	}
}

// Every write carries the capability of the range its position came from:
// the reservation's for the chunks written where they were reserved, the
// re-token's for a chunk moved off a fenced position.
func TestUploadFile_EachWriteCarriesItsRangesCapability(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)
	s0[0].mu.Lock()
	s0[0].holes[0] = true // position 0 is fenced: chunk 0 is re-tokened
	s0[0].mu.Unlock()

	const size = 3 * 64
	_, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(mkData(size)), size, insecureOpts)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if m.positions[0] != 3 {
		t.Fatalf("chunk 0 at pos %d, want the re-tokened 3", m.positions[0])
	}
	want := map[uint64]string{0: "cap:0+3", 1: "cap:0+3", 2: "cap:0+3", 3: "cap:3+1"}
	for pos, cap := range want {
		u := s0[0]
		if pos%2 == 1 {
			u = s1[0]
		}
		u.mu.Lock()
		got := u.caps[pos]
		u.mu.Unlock()
		if got != cap {
			t.Errorf("the write at pos %d carried %q, want %q", pos, got, cap)
		}
	}
}

// 10b. A resume whose reservation reads as FENCED (HOLEs) still completes: the
// fenced positions are re-tokened past.
//
// This is #268. Write-once makes a HOLE permanent. Treating one as corruption
// (which is what a HOLE read-back looked like) failed the upload outright, and
// since the error was fatal, every later retry failed identically until the
// PENDING record aged out.
func TestUploadFile_Resume_FencedReservation_ReTokens(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 3 * 64
	const resumeFileID = 11
	const resumeStart = 0
	data := mkData(size)

	// Every replica holds a HOLE at [0..2] — nothing stored, and nothing ever
	// can be.
	for _, u := range allUnits(s0, s1) {
		u.mu.Lock()
		for pos := 0; pos < 3; pos++ {
			u.holes[uint64(resumeStart+pos)] = true
		}
		u.mu.Unlock()
	}
	// The write frontier moved on during that failed attempt — the sequencer is
	// monotonic, so it can never hand the reservation's positions out again.
	// Without this the fake would re-issue the very positions it fenced.
	srv.nextStart.Store(3)

	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: resumeFileID, StartPos: resumeStart, ChunkSize: 64}, nil
	})

	fileID, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("UploadFile over a fenced reservation: %v", err)
	}
	if fileID != resumeFileID {
		t.Errorf("fileID = %d, want %d", fileID, resumeFileID)
	}

	// Every chunk landed somewhere OTHER than its fenced reservation slot, and
	// the bytes are really there.
	for i, pos := range m.positions {
		if pos < 3 {
			t.Fatalf("chunk %d committed at pos %d, which was fenced — want a re-tokened position", i, pos)
		}
		stripe := s0
		if pos%2 == 1 {
			stripe = s1
		}
		for _, u := range stripe {
			got, ok := u.stored(pos)
			if !ok || !bytes.Equal(got, data[i*64:i*64+64]) {
				t.Fatalf("chunk %d at pos %d: replica does not hold the bytes", i, pos)
			}
		}
	}

	// The fences are untouched: releasing them is the layout's business, not the
	// writer's.
	for _, u := range allUnits(s0, s1) {
		for pos := uint64(0); pos < 3; pos++ {
			if !u.holeAt(pos) {
				t.Errorf("fence at pos %d was disturbed", pos)
			}
		}
	}

	// The resume asks first (the head of pos 0 holds a fence), then completes.
	if got := srv.completeCallCount(); got != 2 {
		t.Fatalf("complete calls = %d, want 2", got)
	}
	if completed := srv.completeCallAt(1); !reflect.DeepEqual(completed.Positions, m.positions) {
		t.Errorf("complete positions = %v, want %v", completed.Positions, m.positions)
	}
}

// 11. CompleteUpload reporting PENDING (with a transient-looking failure) is
// retried; a third attempt reporting AVAILABLE succeeds the whole upload, for
// exactly 3 CompleteUpload calls total.
func TestUploadFile_CompleteRetries_PendingThenAvailable(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	var calls atomic.Int64
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		if calls.Add(1) < 3 {
			return &layoutv1.CompleteUploadResponse{
				Status:   layoutv1.FileStatus_FILE_STATUS_PENDING,
				Failures: []*layoutv1.ProbeFailure{{Position: 0, Endpoint: "127.0.0.1:9", Unreachable: true}},
			}, nil
		}
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE}, nil
	})

	const size = 3 * 64
	data := mkData(size)
	fileID, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if fileID == 0 {
		t.Error("fileID should be non-zero")
	}
	if len(m.positions) != 3 {
		t.Errorf("positions = %v, want 3 entries", m.positions)
	}
	if got := srv.completeCallCount(); got != 3 {
		t.Errorf("complete calls = %d, want 3 (2 PENDING + 1 AVAILABLE)", got)
	}
}

// 11b. A probe that only failed to reach a replica — a node restarting or
// partitioned while the upload completes — is retried for as long as the
// control-plane wait, not just CompleteAttempts times: every chunk is written,
// and on the testnet a 21 s partition at completion failed a whole upload.
func TestUploadFile_CompleteRidesOutAnUnreachableReplica(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	back := time.Now().Add(2500 * time.Millisecond)
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		if time.Now().Before(back) {
			return &layoutv1.CompleteUploadResponse{
				Status:   layoutv1.FileStatus_FILE_STATUS_PENDING,
				Failures: []*layoutv1.ProbeFailure{{Position: 0, Endpoint: "127.0.0.1:9", Unreachable: true}},
			}, nil
		}
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE}, nil
	})

	const size = 3 * 64
	if _, _, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(mkData(size)), size, insecureOpts); err != nil {
		t.Fatalf("UploadFile with a replica unreachable for 2.5s at completion: %v", err)
	}
	if late := time.Since(back); late > 3*time.Second {
		t.Fatalf("completed %v after the replica was back, want within the retry pause cap", late)
	}
}

// 12. CompleteUpload reporting PENDING on every one of the 3 allowed attempts
// exhausts the retry budget: UploadFile returns ErrNotAvailable (via
// errors.As) carrying the returned fileID and the last attempt's failures,
// but still returns the manifest (the chunks WERE written; only the
// availability probe failed, so the manifest is useful for a manual retry).
// Each failure keeps its kind: a state, an unreachable replica, one behind
// the published epoch, or one holding other bytes than the data hash commits to.
func TestUploadFile_CompleteExhausted_ErrNotAvailable(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	wantFailures := []*layoutv1.ProbeFailure{
		{Position: 0, Endpoint: "127.0.0.1:1", State: "EMPTY"},
		{Position: 1, Endpoint: "127.0.0.1:2", Unreachable: true},
		{Position: 1, Endpoint: "127.0.0.1:3", EpochBehind: true},
		{Position: 0, Endpoint: "127.0.0.1:4", State: "DATA", HashMismatch: true},
	}
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_PENDING, Failures: wantFailures}, nil
	})

	const size = 2 * 64
	data := mkData(size)
	fileID, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(data), size, insecureOpts)
	if err == nil {
		t.Fatal("want ErrNotAvailable, got nil")
	}
	var notAvail ErrNotAvailable
	if !errors.As(err, &notAvail) {
		t.Fatalf("err = %v, want ErrNotAvailable", err)
	}
	if fileID == 0 {
		t.Error("fileID should be set even on ErrNotAvailable")
	}
	if notAvail.FileID != fileID {
		t.Errorf("ErrNotAvailable.FileID = %d, want %d (matching returned fileID)", notAvail.FileID, fileID)
	}
	if len(notAvail.Failures) != len(wantFailures) {
		t.Fatalf("Failures = %+v, want %d entries", notAvail.Failures, len(wantFailures))
	}
	for i, f := range notAvail.Failures {
		want := wantFailures[i]
		if f.Position != want.Position || f.Endpoint != want.Endpoint || f.State != want.State ||
			f.Unreachable != want.Unreachable || f.EpochBehind != want.EpochBehind || f.HashMismatch != want.HashMismatch {
			t.Errorf("Failures[%d] = %+v, want %+v", i, f, want)
		}
	}
	if len(m.positions) != 2 {
		t.Errorf("manifest positions = %v, want 2 entries even though not available", m.positions)
	}
	if got := srv.completeCallCount(); got != DefaultCompleteAttempts {
		t.Errorf("complete calls = %d, want %d", got, DefaultCompleteAttempts)
	}
}

// 13. A reader that yields fewer bytes than the declared size fails the
// hashing pass before SubmitUpload is called.
func TestUploadFile_HashMismatch_ErrorBeforeSubmit(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	_, _, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(mkData(10)), 64, insecureOpts)
	if err == nil {
		t.Fatal("want error for a reader shorter than declared size, got nil")
	}
	if !strings.Contains(err.Error(), "yielded") {
		t.Errorf("error %q should report the byte-count mismatch", err)
	}
	if got := srv.submitCallCount(); got != 0 {
		t.Errorf("submit calls = %d, want 0 (hash mismatch must be caught before Submit)", got)
	}
}

// CompleteAttempts is configurable: with Options{CompleteAttempts: 1} the
// PENDING path gives up after exactly one CompleteUpload call, and the typed
// error carries the configured attempt count.
func TestUploadFile_CompleteAttemptsConfigurable(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_PENDING}, nil
	})

	data := mkData(2 * 64)
	_, _, err := UploadFile(context.Background(), conn, "0xabc",
		bytes.NewReader(data), int64(len(data)), Options{InsecureTransport: true, CompleteAttempts: 1})
	var notAvail ErrNotAvailable
	if !errors.As(err, &notAvail) {
		t.Fatalf("err = %v, want ErrNotAvailable", err)
	}
	if notAvail.Attempts != 1 {
		t.Errorf("Attempts = %d, want 1", notAvail.Attempts)
	}
	if got := srv.completeCallCount(); got != 1 {
		t.Errorf("complete calls = %d, want 1", got)
	}
}

// A negative CompleteAttempts is rejected like every other Options field.
func TestOptions_NegativeCompleteAttemptsRejected(t *testing.T) {
	_, err := Options{CompleteAttempts: -1}.withDefaults()
	if err == nil {
		t.Fatal("withDefaults: expected error for negative CompleteAttempts")
	}
}

// SubmitUpload goes through the control-plane retry: a transient failure on
// the first call — a layout mid-restart — is ridden out and the upload runs
// to completion on the second answer, rather than a blip failing the file
// before a byte is written. The helper's own tests cover the retry policy;
// this pins that the call is actually wrapped in it.
func TestUploadFile_SubmitRetriesThroughATransientOutage(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	var calls atomic.Int64
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		if calls.Add(1) == 1 {
			return nil, status.Error(codes.Unavailable, "layout restarting")
		}
		return &layoutv1.SubmitUploadResponse{FileId: 7, StartPos: 0, ChunkSize: 64}, nil
	})

	const size = 3 * 64
	data := mkData(size)
	opts := insecureOpts
	opts.ControlPlaneBackoff = 5 * time.Millisecond
	fileID, m, err := uploadAs(context.Background(), conn, testUser, bytes.NewReader(data), size, opts)
	if err != nil {
		t.Fatalf("UploadFile across a transient SubmitUpload failure: %v", err)
	}
	if fileID != 7 {
		t.Errorf("fileID = %d, want 7 (the retried SubmitUpload's answer)", fileID)
	}
	if got := srv.submitCallCount(); got != 2 {
		t.Errorf("submit calls = %d, want 2 (one Unavailable, then success)", got)
	}
	if want := []uint64{0, 1, 2}; !reflect.DeepEqual(m.positions, want) {
		t.Errorf("positions = %v, want %v", m.positions, want)
	}
	if got := srv.completeCallCount(); got != 1 {
		t.Errorf("complete calls = %d, want 1 (the upload ran to completion)", got)
	}
}

// SubmitUpload refused at the user's pending cap fails the upload at once,
// with the layout's refusal: it is ResourceExhausted, but a limit, not an
// overloaded layout, so it is not retried for ControlPlaneWait and not
// reported as "still unavailable".
func TestUploadFile_PendingCapRefusedAtOnce(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return nil, layoutRefusalErr(codes.ResourceExhausted, layoutv1.RefusalReason_REFUSAL_REASON_PENDING_CAP)
	})

	opts := insecureOpts
	opts.ControlPlaneWait = 500 * time.Millisecond
	opts.ControlPlaneBackoff = 5 * time.Millisecond
	_, _, err := UploadFile(context.Background(), conn, testUser, bytes.NewReader(mkData(64)), 64, opts)
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("UploadFile = %v, want the layout's ResourceExhausted", err)
	}
	if strings.Contains(err.Error(), "still unavailable") {
		t.Errorf("error %q reports a refusal as an outage", err)
	}
	if got := srv.submitCallCount(); got != 1 {
		t.Errorf("submit calls = %d, want 1: the pending cap is not retried", got)
	}
}

// The manifest written at upload carries the data hash and the leaves, and
// the data hash is the one the layout received: the hash is what lets
// a reader detect corrupted or substituted bytes.
func TestUploadFile_ManifestCarriesTheDataHash(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	data := mkData(150)
	_, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(data), 150, insecureOpts)
	if err != nil {
		t.Fatal(err)
	}
	want, err := datahash.Compute(bytes.NewReader(data), 150, 64)
	if err != nil {
		t.Fatal(err)
	}
	if m.DataHash != hex.EncodeToString(want.DataHash[:]) || !bytes.Equal(m.ChunkHashes, datahash.Pack(want.Leaves)) {
		t.Fatalf("manifest = %s / %d bytes of leaves; want %x / %d", m.DataHash, len(m.ChunkHashes), want.DataHash, 32*len(want.Leaves))
	}
	if got := srv.lastSubmit(); !bytes.Equal(got.DataHash, want.DataHash[:]) || !bytes.Equal(got.ChunkHashes, m.ChunkHashes) {
		t.Fatalf("SubmitUpload carried %x, want %x", got.DataHash, want.DataHash)
	}
}

// Round trip: an honest cluster returns the bytes, and verification passes.
func TestReadRange_VerifiesHonestBytes(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 5 * 64
	data := mkData(size)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), int64(size), insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	var out bytes.Buffer
	if err := readStored(context.Background(), conn, srv, m, &out, insecureOpts); err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(out.Bytes(), data) {
		t.Fatal("downloaded bytes differ from the uploaded ones")
	}
}

// A single flipped byte on a stored chunk is caught. Every replica of that
// position is tampered with, so the read cannot simply fall back to an honest
// one — this is the "a node serves wrong bytes" case, not "a node is down".
// Each chunk is checked against its leaf before it is written, so the
// download fails on that chunk, naming it, and the writer receives at most the
// verified chunks before it — never a byte of the tampered one.
func TestReadRange_DetectsAFlippedByte(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	const size = 5 * 64
	data := mkData(size)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), int64(size), insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	pos := m.positions[2]
	for _, u := range stripeOf(pos, s0, s1) {
		u.mu.Lock()
		stored := u.store[pos]
		if len(stored) == 0 {
			u.mu.Unlock()
			t.Fatalf("replica holds nothing at pos %d", pos)
		}
		tampered := append([]byte(nil), stored...)
		tampered[0] ^= 0x01 // one bit
		u.store[pos] = tampered
		u.mu.Unlock()
	}

	var out bytes.Buffer
	err = readStored(context.Background(), conn, srv, m, &out, insecureOpts)
	var unavailable ErrChunkUnavailable
	if !errors.As(err, &unavailable) || unavailable.Index != 2 || len(unavailable.Tried) != 3 {
		t.Fatalf("read = %v, want ErrChunkUnavailable for chunk 2 naming its 3 replicas", err)
	}
	if out.Len() > 2*64 || !bytes.Equal(out.Bytes(), data[:out.Len()]) {
		t.Errorf("read wrote %d bytes before failing, want at most chunks 0-1 of the file", out.Len())
	}
}

// A replica serving a chunk of the wrong length (a mid chunk cut short, or the
// tail padded up to ChunkSize) fails the chunk's leaf check, so the chunk is
// reported unavailable rather than passed through as the file.
func TestReadRange_RefusesAChunkOfTheWrongLength(t *testing.T) {
	const size = 2*64 + 40 // two full chunks and a 40-byte tail
	for _, tc := range []struct {
		name   string
		chunk  int // index of the chunk to resize
		newLen int
	}{
		{name: "mid chunk cut short", chunk: 1, newLen: 30},
		{name: "tail padded to ChunkSize", chunk: 2, newLen: 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, s0, s1 := newStripes()
			conn, srv := startClusterConn(t, 64, s0, s1)

			data := mkData(size)
			m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), size, insecureOpts)
			if err != nil {
				t.Fatalf("Upload: %v", err)
			}

			// Resize the stored chunk on every replica of its stripe
			// (truncating or zero-padding).
			pos := m.positions[tc.chunk]
			for _, u := range stripeOf(pos, s0, s1) {
				u.mu.Lock()
				resized := make([]byte, tc.newLen)
				copy(resized, u.store[pos])
				u.store[pos] = resized
				u.mu.Unlock()
			}

			var out bytes.Buffer
			err = readStored(context.Background(), conn, srv, m, &out, insecureOpts)
			var unavailable ErrChunkUnavailable
			if !errors.As(err, &unavailable) || unavailable.Index != tc.chunk {
				t.Fatalf("read = %v, want ErrChunkUnavailable for chunk %d", err, tc.chunk)
			}
			if out.Len() > tc.chunk*64 || !bytes.Equal(out.Bytes(), data[:out.Len()]) {
				t.Errorf("read wrote %d bytes, want at most the chunks before %d", out.Len(), tc.chunk)
			}
		})
	}
}

// A data hash whose leaves commit to chunks of other lengths than the file's
// sizes give them (an uploader cut the file otherwise) passes every leaf
// check, yet is not the file it claims: each chunk's length is checked before
// its bytes reach w, whether the cut changes the file's length or keeps it.
func TestReadRange_RefusesLeavesThatCutTheFileOtherwise(t *testing.T) {
	const size = 2*64 + 40 // two full chunks and a 40-byte tail
	data := mkData(size)
	for name, tc := range map[string]struct {
		cuts    [][]byte // the chunks as stored, in order
		chunk   int      // the first chunk whose length is wrong
		written int      // bytes of the chunks before it
	}{
		"middle chunk short": {[][]byte{data[:64], data[64:94], data[128:]}, 1, 64},
		"same total length":  {[][]byte{data[:40], data[40:104], data[104:]}, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			_, s0, s1 := newStripes()
			conn, srv := startClusterConn(t, 64, s0, s1)
			m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), size, insecureOpts)
			if err != nil {
				t.Fatalf("Upload: %v", err)
			}

			// Store the cut chunks everywhere, and commit the manifest to them.
			leaves := make([]datahash.Hash, len(tc.cuts))
			for i, b := range tc.cuts {
				for _, u := range stripeOf(m.positions[i], s0, s1) {
					u.mu.Lock()
					u.store[m.positions[i]] = append([]byte(nil), b...)
					u.mu.Unlock()
				}
				leaves[i] = datahash.Leaf(b)
			}
			dh := datahash.Of(64, size, datahash.Root(leaves))
			m.DataHash, m.ChunkHashes = hex.EncodeToString(dh[:]), datahash.Pack(leaves)

			var out bytes.Buffer
			err = readStored(context.Background(), conn, srv, m, &out, insecureOpts)
			want := fmt.Sprintf("download chunk %d: length %d, want %d", tc.chunk, len(tc.cuts[tc.chunk]), min(64, size-64*tc.chunk))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("read = %v, want %q", err, want)
			}
			if !bytes.Equal(out.Bytes(), data[:tc.written]) {
				t.Errorf("read wrote %d bytes, want the %d of the chunks before %d", out.Len(), tc.written, tc.chunk)
			}
		})
	}
}

// An upload that starts during a seal wave meets the layout's transient
// "reconfiguration in progress" FailedPrecondition at SubmitUpload itself, not
// only at a re-token. The sentinel's contract is that clients wait it out, so
// UploadFile rides through it within the epoch-wait budget instead of failing.
func TestUploadFile_SubmitRidesThroughSealWave(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	var submits atomic.Int64
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		submits.Add(1)
		srv.setOnSubmit(nil) // the wave ends: the next call takes the default path
		return nil, placement.Refuse(codes.FailedPrecondition, layoutv1.RefusalReason_REFUSAL_REASON_RECONFIG_PENDING, reconfigPendingMsg)
	})

	const size = 64
	data := mkData(size)
	_, _, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(data), size,
		Options{InsecureTransport: true, EpochWaitPoll: time.Millisecond, EpochWaitTimeout: time.Second})
	if err != nil {
		t.Fatalf("UploadFile should ride through the seal wave at SubmitUpload, got: %v", err)
	}
	if got := submits.Load(); got != 1 {
		t.Errorf("rejected SubmitUpload calls = %d, want 1 (then the default path succeeded)", got)
	}
}

// PENDING answers from CompleteUpload are spaced out: a replica that was
// unreachable for the probe needs a moment, and three attempts within
// milliseconds spend the whole budget on the same instant.
func TestUploadFile_CompletePendingAttemptsBackOff(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)

	var (
		mu    sync.Mutex
		calls []time.Time
	)
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		mu.Lock()
		calls = append(calls, time.Now())
		n := len(calls)
		mu.Unlock()
		if n < 3 {
			return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_PENDING,
				Failures: []*layoutv1.ProbeFailure{{Position: 0, Endpoint: "127.0.0.1:1", Unreachable: true}}}, nil
		}
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE}, nil
	})

	const size = 64
	data := mkData(size)
	const backoff = 40 * time.Millisecond
	_, _, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(data), size,
		Options{InsecureTransport: true, CompleteRetryBackoff: backoff})
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("CompleteUpload calls = %d, want 3", len(calls))
	}
	if gap := calls[1].Sub(calls[0]); gap < backoff {
		t.Errorf("gap before attempt 2 = %v, want at least %v", gap, backoff)
	}
	if gap := calls[2].Sub(calls[1]); gap < 2*backoff {
		t.Errorf("gap before attempt 3 = %v, want at least %v (doubling)", gap, 2*backoff)
	}
}

// A ResourceExhausted from CompleteUpload is gRPC refusing a positions list
// above the layout's receive limit — the layout never answers Complete with one
// itself — and the same list is refused the same way every time. UploadFile
// returns it at once rather than retrying out the control-plane budget after
// every chunk was written.
func TestUploadFile_CompleteMessageTooLargeIsNotRetried(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		return nil, status.Error(codes.ResourceExhausted, "grpc: received message larger than max (4194316 vs. 4194304)")
	})

	const size = 3 * 64
	opts := insecureOpts
	opts.ControlPlaneWait = 500 * time.Millisecond
	opts.ControlPlaneBackoff = 5 * time.Millisecond
	_, _, err := UploadFile(context.Background(), conn, testUser, bytes.NewReader(mkData(size)), size, opts)
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("UploadFile = %v, want the ResourceExhausted", err)
	}
	if got := srv.completeCallCount(); got != 1 {
		t.Errorf("complete calls = %d, want 1: a list over the limit is refused on every retry", got)
	}
}

// A chunk of the largest configurable size travels as one Read response: the
// client's node dials must admit layout.MaxChunkSize plus framing, not gRPC's
// 4 MiB default, or every download of such a file fails with a bare
// ResourceExhausted after the upload succeeded.
func TestUploadDownload_ChunkOfTheMaximumSize(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, layout.MaxChunkSize, s0, s1)

	const size = layout.MaxChunkSize // one chunk
	data := mkData(size)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), size, insecureOpts)
	if err != nil {
		t.Fatalf("Upload of a %d-byte chunk: %v", size, err)
	}
	var out bytes.Buffer
	if err := readStored(context.Background(), conn, srv, m, &out, insecureOpts); err != nil {
		t.Fatalf("read of a %d-byte chunk: %v", size, err)
	}
	if !bytes.Equal(out.Bytes(), data) {
		t.Errorf("round-trip mismatch: got %d bytes, want %d", out.Len(), size)
	}
}

// changingFile yields first on the hashing pass and second after the rewind:
// a file someone edits while it uploads.
type changingFile struct {
	*bytes.Reader
	second []byte
}

func (f *changingFile) Seek(off int64, whence int) (int64, error) {
	f.Reader = bytes.NewReader(f.second)
	return f.Reader.Seek(off, whence)
}

// A chunk whose bytes changed between the hashing pass and the upload pass is
// refused before it is written: positions are write-once, and bytes the data
// hash does not describe could never complete the file.
func TestUploadFile_RefusesAChunkThatChangedSinceHashing(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	first := mkData(3 * 64)
	second := append([]byte(nil), first...)
	second[64+5] ^= 0xff // chunk 1 changes
	_, _, err := UploadFile(context.Background(), conn, "0xabc", &changingFile{Reader: bytes.NewReader(first), second: second}, 3*64, insecureOpts)
	if err == nil || !strings.Contains(err.Error(), "changed since it was hashed") {
		t.Fatalf("UploadFile = %v, want the changed-chunk refusal", err)
	}
	for _, u := range append(s0[:], s1[:]...) {
		u.mu.Lock()
		for pos, stored := range u.store {
			if bytes.Equal(stored, second[64:128]) {
				t.Errorf("the changed chunk was written at position %d", pos)
			}
		}
		u.mu.Unlock()
	}
	if got := srv.completeCallCount(); got != 0 {
		t.Errorf("complete calls = %d, want 0", got)
	}
}

// The data hash commits to the chunk size it was computed at; a layout that
// answers SubmitUpload with another one would cut chunks the hash does not
// describe, so the upload stops before writing anything.
func TestUploadFile_RefusesALayoutCuttingAtAnotherChunkSize(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: 7, StartPos: 0, ChunkSize: 128}, nil
	})
	_, _, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(mkData(150)), 150, insecureOpts)
	if err == nil || !strings.Contains(err.Error(), "the layout cut at 128 bytes") {
		t.Fatalf("UploadFile = %v, want the chunk-size refusal", err)
	}
	for _, u := range append(s0[:], s1[:]...) {
		u.mu.Lock()
		if n := len(u.store); n != 0 {
			t.Errorf("a replica holds %d chunks, want none", n)
		}
		u.mu.Unlock()
	}
}

// The chunk-size fetch before SubmitUpload rides through a transient layout
// error like every control-plane call, instead of failing the upload.
func TestUploadFile_ChunkSizeFetchRidesThroughABlip(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.layoutBlips.Store(1)
	if _, _, err := UploadFile(context.Background(), conn, "0xabc", bytes.NewReader(mkData(150)), 150, insecureOpts); err != nil {
		t.Fatalf("UploadFile through one GetLayout blip: %v", err)
	}
	if got := srv.layoutCalls.Load(); got < 2 {
		t.Errorf("GetLayout calls = %d, want the failed one retried", got)
	}
}

// writeChunks checks every chunk against its leaf, so a leaf list that does
// not cover every chunk is refused up front rather than leaving the uncovered
// chunks unchecked.
func TestWriteChunks_RefusesALeafListThatDoesNotCoverEveryChunk(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)
	pc := placement.New(conn)
	opts, err := resolveOptions([]Options{insecureOpts})
	if err != nil {
		t.Fatal(err)
	}
	pool := newUnitPool(opts)
	defer pool.Close()
	p := pool.op(64)
	data := mkData(3 * 64)
	sum, err := datahash.Compute(bytes.NewReader(data), 3*64, 64)
	if err != nil {
		t.Fatal(err)
	}
	_, err = writeChunks(context.Background(), pc, p, placementResolver{pc: pc}, Upload{FileID: 1, ChunkSize: 64, FileSize: 3 * 64}, 0, sum.Leaves[:2], bytes.NewReader(data))
	if err == nil || !strings.Contains(err.Error(), "2 leaves for 3 chunks") {
		t.Fatalf("writeChunks with 2 leaves for 3 chunks = %v, want the leaf-count refusal", err)
	}
	for _, u := range append(s0[:], s1[:]...) {
		u.mu.Lock()
		if n := len(u.store); n != 0 {
			t.Errorf("a replica holds %d chunks, want none", n)
		}
		u.mu.Unlock()
	}
}

// stripeOf returns the stripe whose replicas hold pos in the two-stripe fake
// cluster: positions alternate between the stripes.
func stripeOf(pos uint64, s0, s1 [3]*fakeUnit) [3]*fakeUnit {
	if pos%2 == 1 {
		return s1
	}
	return s0
}

// One replica serving other bytes for a chunk is skipped: the chunk is checked
// against its leaf and read from another replica of the same copy.
func TestReadRange_SkipsABadReplica(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	data := mkData(200)
	_, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(data), 200, insecureOpts)
	if err != nil {
		t.Fatal(err)
	}
	srv.serveFileByHash(m)
	first := stripeOf(m.positions[0], s0, s1)[placement.FirstReplica(m.positions[0], 3)]
	first.corrupt(m.positions[0]) // the replica chunk 0's read starts at now serves other bytes
	var out bytes.Buffer
	dh, _ := hex.DecodeString(m.DataHash)
	if err := readHash(context.Background(), conn, dh, &out, insecureOpts); err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(out.Bytes(), data) {
		t.Fatal("downloaded bytes differ from the uploaded file")
	}
	if first.countAt("Read", m.positions[0]) == 0 {
		t.Fatal("the corrupted replica was never read; the test proves nothing")
	}
}

// A chunk no replica can serve with matching bytes fails the download naming
// the chunk and every replica tried, and nothing reaches the writer.
func TestReadRange_NamesAChunkNoCopyCanServe(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	_, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(mkData(200)), 200, insecureOpts)
	if err != nil {
		t.Fatal(err)
	}
	srv.serveFileByHash(m)
	stripe := stripeOf(m.positions[0], s0, s1)
	for _, u := range stripe {
		u.corrupt(m.positions[0])
	}
	dh, _ := hex.DecodeString(m.DataHash)
	var out bytes.Buffer
	err = readHash(context.Background(), conn, dh, &out, insecureOpts)
	var unavailable ErrChunkUnavailable
	if !errors.As(err, &unavailable) || unavailable.Index != 0 || len(unavailable.Tried) != 3 {
		t.Fatalf("err = %v, want ErrChunkUnavailable for chunk 0 naming 3 replicas", err)
	}
	for i, tried := range unavailable.Tried {
		if !strings.Contains(tried, "leaf hash") || !strings.Contains(tried, fmt.Sprint(m.positions[0])) {
			t.Errorf("Tried[%d] = %q, want the position and the leaf-hash mismatch", i, tried)
		}
	}
	if out.Len() != 0 {
		t.Errorf("read wrote %d bytes before failing, want 0", out.Len())
	}
}

// A chunk no replica of the first copy can serve is read from the same chunk
// of the next copy; when no copy can, every replica of every copy is named.
func TestReadRange_FallsBackToTheNextCopy(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	data := mkData(200)
	var copies []stored
	for range 2 {
		_, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(data), 200, insecureOpts)
		if err != nil {
			t.Fatal(err)
		}
		copies = append(copies, m)
	}
	srv.serveFileByHash(copies...)
	for _, u := range stripeOf(copies[0].positions[1], s0, s1) {
		u.corrupt(copies[0].positions[1])
	}
	dh, _ := hex.DecodeString(copies[0].DataHash)
	var out bytes.Buffer
	if err := readHash(context.Background(), conn, dh, &out, insecureOpts); err != nil {
		t.Fatalf("read with chunk 1 lost on the first copy: %v", err)
	}
	if !bytes.Equal(out.Bytes(), data) {
		t.Fatal("downloaded bytes differ from the uploaded file")
	}

	for _, u := range stripeOf(copies[1].positions[1], s0, s1) {
		u.corrupt(copies[1].positions[1])
	}
	err := readHash(context.Background(), conn, dh, io.Discard, insecureOpts)
	var unavailable ErrChunkUnavailable
	if !errors.As(err, &unavailable) || unavailable.Index != 1 || len(unavailable.Tried) != 6 {
		t.Fatalf("err = %v, want ErrChunkUnavailable for chunk 1 naming 3 replicas of each copy", err)
	}
}

func TestFileByHash_RefusesATamperedHashList(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	_, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(mkData(200)), 200, insecureOpts)
	if err != nil {
		t.Fatal(err)
	}
	m.ChunkHashes[0] ^= 1
	srv.serveFileByHash(m)
	dh, _ := hex.DecodeString(m.DataHash)
	units := append(s0[:], s1[:]...)
	readsBefore := make([]int, len(units))
	for i, u := range units {
		readsBefore[i] = u.count("Read")
	}
	err = readHash(context.Background(), conn, dh, io.Discard, insecureOpts)
	if err == nil || !strings.Contains(err.Error(), "the layout's chunk hashes do not match") {
		t.Fatalf("read = %v, want the layout's chunk hashes refused", err)
	}
	// Refused against the hash the caller asked for, before any chunk is read:
	// a list trusted as given would only fail later, chunk by chunk.
	for i, u := range units {
		if n := u.count("Read") - readsBefore[i]; n != 0 {
			t.Errorf("a replica was read %d times, want 0", n)
		}
	}
}

// A copy listing a different number of positions than the file has chunks is
// refused before any read.
func TestFileByHash_RefusesACopyOfTheWrongShape(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	_, m, err := uploadAs(context.Background(), conn, "0xabc", bytes.NewReader(mkData(200)), 200, insecureOpts)
	if err != nil {
		t.Fatal(err)
	}
	m.positions = m.positions[:len(m.positions)-1]
	srv.serveFileByHash(m)
	dh, _ := hex.DecodeString(m.DataHash)
	if err := readHash(context.Background(), conn, dh, io.Discard, insecureOpts); err == nil || !strings.Contains(err.Error(), "positions for") {
		t.Fatalf("read = %v, want the copy's position count refused", err)
	}
}

// No AVAILABLE copy of the hash: the layout's NotFound reaches the caller.
func TestFileByHash_NotFound(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)
	err := readHash(context.Background(), conn, make([]byte, 32), io.Discard, insecureOpts)
	if status.Code(err) != codes.NotFound {
		t.Fatalf("read of an unknown hash = %v, want NotFound", err)
	}
}

func TestReadRange_EmptyFile(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	res, err := datahash.Compute(bytes.NewReader(nil), 0, 64)
	if err != nil {
		t.Fatal(err)
	}
	srv.serveFileByHash(stored{Manifest: Manifest{ChunkSize: 64, FileSize: 0, DataHash: hex.EncodeToString(res.DataHash[:])}})
	var out bytes.Buffer
	if err := readHash(context.Background(), conn, res.DataHash[:], &out, insecureOpts); err != nil || out.Len() != 0 {
		t.Fatalf("empty file: %d bytes, %v; want 0, nil", out.Len(), err)
	}
}

// When every replica of a chunk is down, no bytes reached the leaf check, so
// the error must not claim a leaf-hash mismatch: it names the chunk and each
// replica with its real answer.
func TestReadRange_ReportsUnreachableReplicasAsSuch(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(mkData(2*64)), 2*64, insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	for _, u := range stripeOf(m.positions[0], s0, s1) {
		u.mu.Lock()
		u.alwaysDown = true
		u.mu.Unlock()
	}
	err = readStored(context.Background(), conn, srv, m, io.Discard, insecureOpts)
	var unavailable ErrChunkUnavailable
	if !errors.As(err, &unavailable) || unavailable.Index != 0 || len(unavailable.Tried) != 3 {
		t.Fatalf("read = %v, want ErrChunkUnavailable for chunk 0 naming 3 replicas", err)
	}
	if strings.Contains(err.Error(), "leaf hash") {
		t.Errorf("error %q claims a leaf-hash mismatch for replicas that served nothing", err)
	}
	if !strings.Contains(err.Error(), "Unavailable") {
		t.Errorf("error %q should carry the replicas' real answer", err)
	}
}

// unreadable fails its test on any read: a file that must be refused before
// anyone hashes it.
type unreadable struct{ t *testing.T }

func (u unreadable) Read([]byte) (int, error) {
	u.t.Error("the file was read")
	return 0, io.EOF
}

func (u unreadable) Seek(int64, int) (int64, error) { return 0, nil }

// A file of more chunks than layout.MaxChunksPerFile cannot travel: its
// chunk-hash list alone outgrows one SubmitUpload. UploadFile refuses it before
// reading a byte, naming the limit, instead of hashing it all and meeting a
// bare ResourceExhausted at the transport.
func TestUploadFile_RefusesAFileOfTooManyChunksBeforeHashing(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	size := int64(layout.MaxChunksPerFile+1) * 64
	_, _, err := UploadFile(context.Background(), conn, "0xabc", unreadable{t}, size, insecureOpts)
	if err == nil || !strings.Contains(err.Error(), "layout.MaxChunksPerFile") || !strings.Contains(err.Error(), fmt.Sprint(int64(layout.MaxChunksPerFile)*64)) {
		t.Fatalf("UploadFile of %d chunks = %v, want a refusal naming layout.MaxChunksPerFile and the largest size", layout.MaxChunksPerFile+1, err)
	}
	if got := srv.submitCallCount(); got != 0 {
		t.Errorf("submit calls = %d, want 0", got)
	}
}

// The widest message a file's lists travel in is GetFileByHash's response for a
// file of layout.MaxChunksPerFile chunks: above gRPC's 4 MiB default, within
// layout.MaxMessageSize. DialLayout's connection must receive it.
func TestDialLayout_ReceivesTheWidestGetFileByHashResponse(t *testing.T) {
	widest := make([]uint64, layout.MaxChunksPerFile)
	for i := range widest {
		widest[i] = math.MaxUint64
	}
	resp := &layoutv1.GetFileByHashResponse{FileSize: math.MaxInt64, ChunkSize: math.MaxInt64, ChunkHashes: make([]byte, layout.MaxChunksPerFile*datahash.Size)}
	for range layout.MaxCopiesPerLookup {
		resp.Copies = append(resp.Copies, &layoutv1.FileCopy{FileId: math.MaxUint64, Positions: widest})
	}
	hash := make([]byte, datahash.Size)
	srv := &fakeLayout{byHash: map[string]*layoutv1.GetFileByHashResponse{hex.EncodeToString(hash): resp}}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	// A connection with gRPC's default receive limit cannot take it, or the
	// test would prove nothing.
	plain, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if _, err := layoutv1.NewLayoutServiceClient(plain).GetFileByHash(context.Background(), &layoutv1.GetFileByHashRequest{DataHash: hash}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("GetFileByHash under gRPC's default limit = %v, want ResourceExhausted", err)
	}

	conn, err := DialLayout(lis.Addr().String(), Options{InsecureTransport: true})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	got, err := layoutv1.NewLayoutServiceClient(conn).GetFileByHash(context.Background(), &layoutv1.GetFileByHashRequest{DataHash: hash})
	if err != nil {
		t.Fatalf("GetFileByHash of the widest response: %v", err)
	}
	if len(got.Copies) != layout.MaxCopiesPerLookup || len(got.Copies[0].Positions) != layout.MaxChunksPerFile {
		t.Fatalf("response = %d copies of %d positions", len(got.Copies), len(got.Copies[0].Positions))
	}
}
