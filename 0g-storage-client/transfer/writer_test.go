package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/rpcdetail"
)

// ---------------------------------------------------------------------------
// Fake StorageUnit server
// ---------------------------------------------------------------------------

// inFlight counts the Writes under way across units, and the most at once.
type inFlight struct{ now, most atomic.Int64 }

func (g *inFlight) enter() {
	n := g.now.Add(1)
	for m := g.most.Load(); n > m && !g.most.CompareAndSwap(m, n); m = g.most.Load() {
	}
}

// seqClock is a process-wide monotonic counter shared by all fakes in a test so
// that call arrival order can be compared across independent servers.
type seqClock struct{ n atomic.Int64 }

func (c *seqClock) next() int64 { return c.n.Add(1) }

// callRecord is one entry in a fake's call log.
type callRecord struct {
	method string
	pos    uint64
	seq    int64
}

// fakeUnit is a programmable in-memory StorageUnit server. All behaviour knobs
// are read under mu; every RPC is appended to the call log. It refuses as the
// node does, a storage.v1.Refusal under each reason's code: WRONG_EPOCH for a
// stale epoch, OVERWRITE for a write-once violation.
type fakeUnit struct {
	storagev1.UnimplementedStorageUnitServer

	clock *seqClock

	mu         sync.Mutex
	alwaysDown bool                            // every RPC returns Unavailable
	alwaysFull bool                            // Write returns the structured CAPACITY_EXHAUSTED rejection (node at quota); Fill still accepts
	outOfSpace bool                            // Write returns the structured OUT_OF_SPACE refusal (the node's disk is full)
	writeCode  codes.Code                      // if non-zero, every Write returns this bare status code (no Refusal)
	readCode   codes.Code                      // if non-zero, every Read returns this bare status code
	busy       bool                            // every Read returns the structured NODE_BUSY refusal
	silent     bool                            // every Read goes unanswered until its caller gives up
	busyReads  int                             // leading Read calls that return it
	failWrites int                             // leading Write calls that fail transiently
	failReads  int                             // leading Read calls that fail transiently
	minEpoch   uint64                          // Write/Read/Fill with Epoch < minEpoch -> WRONG_EPOCH
	store      map[uint64][]byte               // committed DATA payloads by position
	holes      map[uint64]bool                 // junk-filled positions
	caps       map[uint64]string               // the capability the last Write at each position carried
	tickets    map[uint64][]byte               // the read ticket the last Read at each position carried
	onRead     func(pos uint64, ticket []byte) // called after each Read, outside mu
	// refuseTicket, if set, is a secure node's read gate: a Read whose ticket
	// it answers a reason for is refused with that reason (UNSPECIFIED admits).
	refuseTicket func(pos uint64, ticket []byte) storagev1.RefusalReason
	capRefusal   storagev1.RefusalReason // if set, Write refuses its capability with this reason
	// overwriteCode, if set, is the code a write-once violation is refused
	// under, in place of AlreadyExists.
	overwriteCode codes.Code
	calls         []callRecord

	// writeDelay, set before the unit serves, is how long each Write takes,
	// counted in writes if set: Writes in flight across the units sharing it.
	writeDelay time.Duration
	writes     *inFlight

	// dials counts the connections the unit accepted, and open those not yet
	// closed: a client reusing its connection dials once.
	dials, open atomic.Int64
}

func newFakeUnit(clock *seqClock) *fakeUnit {
	return &fakeUnit{
		clock:   clock,
		store:   make(map[uint64][]byte),
		holes:   make(map[uint64]bool),
		caps:    make(map[uint64]string),
		tickets: make(map[uint64][]byte),
	}
}

// ticketAt is the read ticket the last Read of pos carried, nil for none.
func (f *fakeUnit) ticketAt(pos uint64) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tickets[pos]
}

// record appends a call; the caller must hold mu.
func (f *fakeUnit) record(method string, pos uint64) {
	f.calls = append(f.calls, callRecord{method: method, pos: pos, seq: f.clock.next()})
}

// wrongEpochErr is the node's WRONG_EPOCH refusal at a unit sealed at current
// (see 0g-storage-node/node/server/src/errors.rs).
func wrongEpochErr(current uint64) error {
	return rpcdetail.Status(codes.FailedPrecondition, fmt.Sprintf("unit: wrong epoch (current=%d)", current),
		&storagev1.Refusal{Reason: storagev1.RefusalReason_REFUSAL_REASON_WRONG_EPOCH, CurrentEpoch: current})
}

// capacityExhaustedErr is the node's refusal of a Write past its quota (see
// 0g-storage-node/node/server/src/errors.rs).
func capacityExhaustedErr(used, quota uint64) error {
	return rpcdetail.Status(codes.ResourceExhausted, fmt.Sprintf("unit: capacity exhausted (used=%d quota=%d)", used, quota),
		&storagev1.Refusal{Reason: storagev1.RefusalReason_REFUSAL_REASON_CAPACITY_EXHAUSTED})
}

// capabilityRefusalErr is a secure node refusing a write's capability for
// reason (see 0g-storage-node/node/server/src/errors.rs).
func capabilityRefusalErr(reason storagev1.RefusalReason) error {
	return rpcdetail.Status(codes.PermissionDenied, "write capability refused", &storagev1.Refusal{Reason: reason})
}

// readRefusalErr is a secure node's read gate refusing a Read's ticket or
// capability for reason (see 0g-storage-node/node/server/src/errors.rs).
func readRefusalErr(reason storagev1.RefusalReason) error {
	return rpcdetail.Status(codes.PermissionDenied, "read refused", &storagev1.Refusal{Reason: reason})
}

// outOfSpaceErr is the node's refusal of a Write once its disk filled (see
// 0g-storage-node/node/server/src/errors.rs).
func outOfSpaceErr() error {
	return rpcdetail.Status(codes.ResourceExhausted, "unit: out of space",
		&storagev1.Refusal{Reason: storagev1.RefusalReason_REFUSAL_REASON_OUT_OF_SPACE})
}

// nodeBusyErr is the node turning a Read away at its concurrent-read cap (see
// 0g-storage-node/node/server/src/errors.rs).
func nodeBusyErr() error {
	return rpcdetail.Status(codes.ResourceExhausted, "node busy: too many reads in flight",
		&storagev1.Refusal{Reason: storagev1.RefusalReason_REFUSAL_REASON_NODE_BUSY, Retry: true})
}

// overwrite is the node's refusal of a write-once violation (see
// 0g-storage-node/node/server/src/errors.rs), under overwriteCode if set.
func (f *fakeUnit) overwrite() error {
	code := codes.AlreadyExists
	if f.overwriteCode != codes.OK {
		code = f.overwriteCode
	}
	return rpcdetail.Status(code, "unit: overwrite rejected (write-once)",
		&storagev1.Refusal{Reason: storagev1.RefusalReason_REFUSAL_REASON_OVERWRITE})
}

func (f *fakeUnit) Write(_ context.Context, req *storagev1.WriteRequest) (*storagev1.WriteResponse, error) {
	if f.writes != nil {
		f.writes.enter()
		defer f.writes.now.Add(-1)
	}
	time.Sleep(f.writeDelay)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Write", req.Position)
	f.caps[req.Position] = string(req.Capability)
	if f.capRefusal != storagev1.RefusalReason_REFUSAL_REASON_UNSPECIFIED {
		return nil, capabilityRefusalErr(f.capRefusal)
	}
	if f.alwaysDown {
		return nil, status.Error(codes.Unavailable, "fake: down")
	}
	if f.alwaysFull {
		return nil, capacityExhaustedErr(100, 100)
	}
	if f.outOfSpace {
		return nil, outOfSpaceErr()
	}
	if f.writeCode != codes.OK {
		return nil, status.Error(f.writeCode, "fake: scripted write error")
	}
	if f.minEpoch != 0 && req.Epoch < f.minEpoch {
		return nil, wrongEpochErr(f.minEpoch)
	}
	if f.failWrites > 0 {
		f.failWrites--
		return nil, status.Error(codes.Unavailable, "fake: transient write failure")
	}
	if _, ok := f.store[req.Position]; ok {
		return nil, f.overwrite()
	}
	if f.holes[req.Position] {
		// Write-once counts a HOLE as an entry, so the real node's Append
		// rejects this exactly like a DATA conflict (see 0g-storage-node/node/
		// storage/src/unit.rs). The fenced-position case below depends on it.
		return nil, f.overwrite()
	}
	f.store[req.Position] = append([]byte(nil), req.Payload...)
	return &storagev1.WriteResponse{}, nil
}

func (f *fakeUnit) Read(ctx context.Context, req *storagev1.ReadRequest) (*storagev1.ReadResponse, error) {
	resp, err := f.read(ctx, req)
	f.mu.Lock()
	on := f.onRead
	f.mu.Unlock()
	if on != nil {
		on(req.Position, req.Ticket)
	}
	return resp, err
}

func (f *fakeUnit) read(ctx context.Context, req *storagev1.ReadRequest) (*storagev1.ReadResponse, error) {
	f.mu.Lock()
	f.record("Read", req.Position)
	f.tickets[req.Position] = req.Ticket
	if f.silent {
		f.mu.Unlock()
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	defer f.mu.Unlock()
	if f.alwaysDown {
		return nil, status.Error(codes.Unavailable, "fake: down")
	}
	if f.readCode != codes.OK {
		return nil, status.Error(f.readCode, "fake: scripted read error")
	}
	if f.failReads > 0 {
		f.failReads--
		return nil, status.Error(codes.Unavailable, "fake: transient read failure")
	}
	if f.refuseTicket != nil {
		if reason := f.refuseTicket(req.Position, req.Ticket); reason != storagev1.RefusalReason_REFUSAL_REASON_UNSPECIFIED {
			return nil, readRefusalErr(reason)
		}
	}
	if f.busy {
		return nil, nodeBusyErr()
	}
	if f.busyReads > 0 {
		f.busyReads--
		return nil, nodeBusyErr()
	}
	if f.minEpoch != 0 && req.Epoch < f.minEpoch {
		return nil, wrongEpochErr(f.minEpoch)
	}
	if data, ok := f.store[req.Position]; ok {
		return &storagev1.ReadResponse{State: storagev1.EntryState_ENTRY_STATE_DATA, Payload: data}, nil
	}
	if f.holes[req.Position] {
		return &storagev1.ReadResponse{State: storagev1.EntryState_ENTRY_STATE_HOLE}, nil
	}
	return &storagev1.ReadResponse{State: storagev1.EntryState_ENTRY_STATE_EMPTY}, nil
}

func (f *fakeUnit) Fill(_ context.Context, req *storagev1.FillRequest) (*storagev1.FillResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Fill", req.Position)
	if f.alwaysDown {
		return nil, status.Error(codes.Unavailable, "fake: down")
	}
	// No alwaysFull gate: the real node's Fill never checks the quota — HOLEs
	// are metadata-only (see 0g-storage-node/node/storage/src/unit.rs), so a node
	// at quota still accepts junk-fills.
	if f.minEpoch != 0 && req.Epoch < f.minEpoch {
		return nil, wrongEpochErr(f.minEpoch)
	}
	if _, ok := f.store[req.Position]; ok {
		return nil, f.overwrite() // position already holds DATA
	}
	if f.holes[req.Position] {
		return nil, f.overwrite() // already filled
	}
	f.holes[req.Position] = true
	return &storagev1.FillResponse{}, nil
}

// setSilent makes every Read go unanswered, or answer again, from now on.
func (f *fakeUnit) setSilent(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.silent = on
}

// --- read helpers on the call log (take the lock) ---

func (f *fakeUnit) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.method
	}
	return out
}

func (f *fakeUnit) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.method == method {
			n++
		}
	}
	return n
}

// countAt counts the calls of method at exactly pos.
func (f *fakeUnit) countAt(method string, pos uint64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.method == method && c.pos == pos {
			n++
		}
	}
	return n
}

// firstSeq returns the seq of the first matching call, or -1 if none.
func (f *fakeUnit) firstSeq(method string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.method == method {
			return c.seq
		}
	}
	return -1
}

// lastSeq returns the seq of the last matching call, or -1 if none.
func (f *fakeUnit) lastSeq(method string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].method == method {
			return f.calls[i].seq
		}
	}
	return -1
}

func (f *fakeUnit) stored(pos uint64) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.store[pos]
	return data, ok
}

// corrupt replaces the payload stored at pos with as many 0xFF bytes, keeping
// its DATA state: a replica serving other bytes than were written to it.
func (f *fakeUnit) corrupt(pos uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.store[pos] = bytes.Repeat([]byte{0xFF}, len(f.store[pos]))
}

func (f *fakeUnit) holeAt(pos uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.holes[pos]
}

// startFake starts a gRPC server hosting f on 127.0.0.1:0 and returns its
// address; teardown is registered via t.Cleanup.
func startFake(t *testing.T, f *fakeUnit) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	// As a real node does: a Write carries a whole chunk.
	gs := grpc.NewServer(grpc.MaxRecvMsgSize(layout.MaxMessageSize))
	storagev1.RegisterStorageUnitServer(gs, f)
	go func() { _ = gs.Serve(countingListener{lis, f}) }()
	t.Cleanup(gs.GracefulStop)
	return lis.Addr().String()
}

// countingListener counts f's accepted connections in f.dials and f.open.
type countingListener struct {
	net.Listener
	f *fakeUnit
}

func (l countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.f.dials.Add(1)
	l.f.open.Add(1)
	return &countedConn{Conn: c, f: l.f}, nil
}

// countedConn takes itself off f.open when the server closes it, as it does
// once the client has.
type countedConn struct {
	net.Conn
	f    *fakeUnit
	once sync.Once
}

func (c *countedConn) Close() error {
	c.once.Do(func() { c.f.open.Add(-1) })
	return c.Conn.Close()
}

// waitFor polls cond until it holds, failing the test after 5s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// Fake Resolver
// ---------------------------------------------------------------------------

type fakeResolver struct {
	mu       sync.Mutex
	epoch    uint64
	replicas []layout.NodeRef
	bumpTo   uint64 // if non-zero (and epochAfter is unset), epoch is set to this on Refresh
	// epochAfter, if non-empty, drives a scripted sequence of post-Refresh
	// epochs: the Nth Refresh sets epoch to epochAfter[N-1], clamped at the last
	// element. This models a reconfiguration seal wave that publishes the new
	// epoch only after several polls (repeat the stale epoch to delay it), and
	// several back-to-back reconfigurations (e.g. {1,2,3}). It takes precedence
	// over bumpTo.
	epochAfter   []uint64
	refreshCount int
}

func (r *fakeResolver) Resolve(_ context.Context, _ uint64) (uint64, []layout.NodeRef, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.epoch, append([]layout.NodeRef(nil), r.replicas...), nil
}

func (r *fakeResolver) Refresh(_ context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshCount++
	switch {
	case len(r.epochAfter) > 0:
		i := r.refreshCount - 1
		if i >= len(r.epochAfter) {
			i = len(r.epochAfter) - 1
		}
		r.epoch = r.epochAfter[i]
	case r.bumpTo != 0:
		r.epoch = r.bumpTo
	}
	return nil
}

func (r *fakeResolver) refreshes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refreshCount
}

// newPool returns a file's use of a unit pool with default Options and Close
// registered on cleanup.
func newPool(t *testing.T) *fileOp {
	t.Helper()
	return newPoolOpts(t, Options{})
}

// newPoolOpts returns a file's use of a unit pool with opts resolved via
// withDefaults (failing the test on an invalid opts) and Close registered on
// cleanup. Tests that want to prove a non-default Options field takes effect
// use this instead of newPool.
//
// It applies testRetry, and forces InsecureTransport: these fakes are plaintext gRPC servers with no
// TLS identity, so the pool must dial them plaintext. The verified-TLS path is
// exercised separately (see the secure-dial tests, which build their own pool
// over authtls.ServerTLS fake nodes).
func newPoolOpts(t *testing.T, opts Options) *fileOp {
	t.Helper()
	opts.InsecureTransport = true
	resolved, err := testRetry(opts).withDefaults()
	if err != nil {
		t.Fatalf("withDefaults(%+v): %v", opts, err)
	}
	p := newUnitPool(resolved)
	t.Cleanup(p.Close)
	return p.op(0)
}

// chainOf starts n fakes, returns them and a resolver wired to their endpoints
// at the given epoch.
func chainOf(t *testing.T, epoch uint64, fakes ...*fakeUnit) *fakeResolver {
	t.Helper()
	replicas := make([]layout.NodeRef, len(fakes))
	for i, f := range fakes {
		replicas[i] = layout.NodeRef{ProviderID: uint64(i + 1), Endpoint: startFake(t, f)}
	}
	return &fakeResolver{epoch: epoch, replicas: replicas}
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// 1. Happy chain: all replicas receive the bytes, head→tail order proven by the
// global sequence numbers of each replica's first Write.
func TestChainWrite_HappyChain_HeadToTail(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	const pos = uint64(7)
	payload := []byte("hello-corfu")
	if err := chainWrite(context.Background(), p, res, pos, payload); err != nil {
		t.Fatalf("chainWrite: unexpected error: %v", err)
	}

	for name, f := range map[string]*fakeUnit{"head": head, "mid": mid, "tail": tail} {
		got, ok := f.stored(pos)
		if !ok || !bytes.Equal(got, payload) {
			t.Errorf("%s: stored=%q ok=%v, want %q", name, got, ok, payload)
		}
	}
	// head Write happened before mid Write happened before tail Write.
	hs, ms, ts := head.firstSeq("Write"), mid.firstSeq("Write"), tail.firstSeq("Write")
	if !(hs < ms && ms < ts) {
		t.Errorf("chain order not head→tail: head=%d mid=%d tail=%d", hs, ms, ts)
	}
}

// 2. Tail always down → ErrNotCommitted naming the tail; head+mid may hold the
// bytes but the write is NOT reported successful.
func TestChainWrite_TailDown_NotCommitted(t *testing.T) {
	clk := &seqClock{}
	head, mid := newFakeUnit(clk), newFakeUnit(clk)
	tail := newFakeUnit(clk)
	tail.alwaysDown = true
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	const pos = uint64(3)
	err := chainWrite(context.Background(), p, res, pos, []byte("data"))

	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("want ErrNotCommitted, got %v", err)
	}
	if nc.Pos != pos || nc.Replica != res.replicas[2].Endpoint {
		t.Errorf("ErrNotCommitted = %+v, want pos=%d replica=%s", nc, pos, res.replicas[2].Endpoint)
	}
	// Head and mid did hold the bytes (write reached them) but success is only
	// reported when the tail acks.
	if _, ok := head.stored(pos); !ok {
		t.Error("head should have received the bytes")
	}
	if _, ok := mid.stored(pos); !ok {
		t.Error("mid should have received the bytes")
	}
}

// 3. Head always down → ErrNotCommitted naming the head; chain order respected
// so mid and tail are never contacted. Uses newPool's default Options, so this
// also proves the zero-value Options resolves to DefaultRetriesPerReplica
// retries (see TestChainWrite_RetriesPerReplica_NonDefault for a configured
// budget).
func TestChainWrite_HeadDown_NoLaterReplicas(t *testing.T) {
	clk := &seqClock{}
	head := newFakeUnit(clk)
	head.alwaysDown = true
	mid, tail := newFakeUnit(clk), newFakeUnit(clk)
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	const pos = uint64(1)
	err := chainWrite(context.Background(), p, res, pos, []byte("x"))

	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("want ErrNotCommitted, got %v", err)
	}
	if nc.Replica != res.replicas[0].Endpoint {
		t.Errorf("ErrNotCommitted.Replica = %s, want head %s", nc.Replica, res.replicas[0].Endpoint)
	}
	if got := head.count("Write"); got != 1+DefaultRetriesPerReplica {
		t.Errorf("head Write attempts = %d, want %d", got, 1+DefaultRetriesPerReplica)
	}
	if len(mid.methods()) != 0 {
		t.Errorf("mid should not be contacted, got %v", mid.methods())
	}
	if len(tail.methods()) != 0 {
		t.Errorf("tail should not be contacted, got %v", tail.methods())
	}
}

// 3b. Options.RetriesPerReplica configures the write-retry budget: a value
// below the default (1, vs. DefaultRetriesPerReplica's 2) shortens the number
// of attempts made against a permanently unavailable replica before
// ErrNotCommitted is returned.
func TestChainWrite_RetriesPerReplica_NonDefault(t *testing.T) {
	clk := &seqClock{}
	head := newFakeUnit(clk)
	head.alwaysDown = true
	mid, tail := newFakeUnit(clk), newFakeUnit(clk)
	res := chainOf(t, 1, head, mid, tail)
	p := newPoolOpts(t, Options{RetriesPerReplica: 1})

	const pos = uint64(1)
	err := chainWrite(context.Background(), p, res, pos, []byte("x"))

	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("want ErrNotCommitted, got %v", err)
	}
	const wantRetries = 1
	if got := head.count("Write"); got != 1+wantRetries {
		t.Errorf("head Write attempts = %d, want %d (1 initial + %d configured retries, not DefaultRetriesPerReplica=%d)",
			got, 1+wantRetries, wantRetries, DefaultRetriesPerReplica)
	}
}

// 4. Transient failure on the head, once, then success — the retry budget
// covers it and the whole chain commits.
func TestChainWrite_TransientRetry_Succeeds(t *testing.T) {
	clk := &seqClock{}
	head := newFakeUnit(clk)
	head.failWrites = 1 // fail once, then succeed
	mid, tail := newFakeUnit(clk), newFakeUnit(clk)
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	const pos = uint64(9)
	payload := []byte("retry-me")
	if err := chainWrite(context.Background(), p, res, pos, payload); err != nil {
		t.Fatalf("chainWrite: unexpected error: %v", err)
	}
	if got := head.count("Write"); got != 2 {
		t.Errorf("head Write attempts = %d, want 2 (1 fail + 1 success)", got)
	}
	if got, ok := tail.stored(pos); !ok || !bytes.Equal(got, payload) {
		t.Errorf("tail stored=%q ok=%v, want %q", got, ok, payload)
	}
}

// 5. OVERWRITE with identical bytes on every replica (pre-loaded) → success
// without rewriting: each replica sees a Write (rejected) then a read-back, and
// the stored bytes are untouched.
func TestChainWrite_OverwriteSameBytes_Succeeds(t *testing.T) {
	clk := &seqClock{}
	payload := []byte("idempotent")
	const pos = uint64(4)
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	for _, f := range []*fakeUnit{head, mid, tail} {
		f.store[pos] = append([]byte(nil), payload...) // pre-load identical bytes
	}
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	if err := chainWrite(context.Background(), p, res, pos, payload); err != nil {
		t.Fatalf("chainWrite: unexpected error: %v", err)
	}
	for name, f := range map[string]*fakeUnit{"head": head, "mid": mid, "tail": tail} {
		if got := f.methods(); len(got) != 2 || got[0] != "Write" || got[1] != "Read" {
			t.Errorf("%s calls = %v, want [Write Read]", name, got)
		}
		if got, _ := f.stored(pos); !bytes.Equal(got, payload) {
			t.Errorf("%s stored=%q, want unchanged %q", name, got, payload)
		}
	}
}

// A lost Write reply: chunk 4 is already ours on every replica, and the
// nodes admit a Read only with the position's write capability. The retried
// Write is refused OVERWRITE; the read-back carries the capability, reads our
// bytes, and the chunk counts as written.
func TestALostWriteReplyIsResolvedByAReadBackWithTheCapability(t *testing.T) {
	clk := &seqClock{}
	payload := []byte("ours already")
	const pos = uint64(4)
	capA := []byte("capability for 4")
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	for _, f := range []*fakeUnit{head, mid, tail} {
		f.store[pos] = append([]byte(nil), payload...)
		f.refuseTicket = func(_ uint64, ticket []byte) storagev1.RefusalReason {
			if !bytes.Equal(ticket, capA) {
				return storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_MISSING
			}
			return storagev1.RefusalReason_REFUSAL_REASON_UNSPECIFIED
		}
	}
	p := newPool(t)
	p.grant(pos, 1, capA)
	if err := chainWrite(context.Background(), p, chainOf(t, 1, head, mid, tail), pos, payload); err != nil {
		t.Fatalf("chainWrite = %v, want nil: the read-back finds our bytes", err)
	}
	for name, f := range map[string]*fakeUnit{"head": head, "mid": mid, "tail": tail} {
		if got := f.ticketAt(pos); !bytes.Equal(got, capA) {
			t.Errorf("%s read back with ticket %q, want the position's capability %q", name, got, capA)
		}
	}
}

// A re-tokened position's read-back carries the newest capability covering it.
func TestRetokenedReadBackSendsNewCapability(t *testing.T) {
	clk := &seqClock{}
	payload := []byte("ours")
	const pos = uint64(4)
	head := newFakeUnit(clk)
	head.store[pos] = append([]byte(nil), payload...)
	p := newPool(t)
	p.grant(pos, 1, []byte("cap-old"))
	p.grant(pos, 1, []byte("cap-new"))
	if err := chainWrite(context.Background(), p, chainOf(t, 1, head), pos, payload); err != nil {
		t.Fatalf("chainWrite: %v", err)
	}
	if got := head.ticketAt(pos); string(got) != "cap-new" {
		t.Errorf("read back with %q, want cap-new", got)
	}
}

// An insecure layout grants no capability: the read-back sends no ticket, and
// an insecure node serves it.
func TestReadBackOnAnInsecureLayoutSendsNoTicket(t *testing.T) {
	clk := &seqClock{}
	payload := []byte("ours")
	const pos = uint64(4)
	head := newFakeUnit(clk)
	head.store[pos] = append([]byte(nil), payload...)
	if err := chainWrite(context.Background(), newPool(t), chainOf(t, 1, head), pos, payload); err != nil {
		t.Fatalf("chainWrite: %v", err)
	}
	if head.countAt("Read", pos) != 1 {
		t.Fatalf("head read %d times at %d, want one read-back", head.countAt("Read", pos), pos)
	}
	if got := head.ticketAt(pos); len(got) != 0 {
		t.Errorf("read back with %q, want no ticket", got)
	}
}

// 6. FOREIGN DATA at the head is corruption: the layout issued this position to
// this upload alone, and a secure node writes only under its capability, so
// DATA that is not ours means the position was issued twice. That must stay
// loud: the write fails, not as ErrNotCommitted (no re-token papers over it).
// Mid/tail are never contacted, and the foreign bytes are left alone.
func TestChainWrite_ForeignData_IsCorruption(t *testing.T) {
	clk := &seqClock{}
	const pos = uint64(2)
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	head.store[pos] = []byte("OTHER-BYTES") // another upload's chunk
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	err := chainWrite(context.Background(), p, res, pos, []byte("my-bytes"))
	var nc ErrNotCommitted
	if err == nil || errors.As(err, &nc) || !strings.Contains(err.Error(), "corruption") {
		t.Fatalf("chainWrite over foreign DATA = %v, want a corruption error, not ErrNotCommitted", err)
	}
	if len(mid.methods()) != 0 || len(tail.methods()) != 0 {
		t.Errorf("mid/tail must not be contacted after the head refused: mid=%v tail=%v", mid.methods(), tail.methods())
	}
	if got, _ := head.stored(pos); !bytes.Equal(got, []byte("OTHER-BYTES")) {
		t.Errorf("the head's foreign DATA was disturbed: %q", got)
	}
}

// 6b. A FENCED position (a HOLE, left by a layout release) is NOT corruption.
// Nothing is stored there and nothing ever can be, but nobody wrote conflicting
// data either, so this is the non-committal case: the chain must report
// ErrNotCommitted and let the caller re-token. Treating it as
// corruption made a retry fail permanently until the PENDING record aged out
// (#268).
func TestChainWrite_FencedPosition_NotCommitted(t *testing.T) {
	clk := &seqClock{}
	const pos = uint64(8)
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	head.holes[pos] = true // released and re-fenced by the layout
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	err := chainWrite(context.Background(), p, res, pos, []byte("my-bytes"))
	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("chainWrite over a fenced position = %v, want ErrNotCommitted so the caller re-tokens", err)
	}
	if nc.Pos != pos {
		t.Errorf("ErrNotCommitted.Pos = %d, want %d", nc.Pos, pos)
	}
	// The head refused, so the chain stops there — nothing downstream is touched.
	if len(mid.methods()) != 0 || len(tail.methods()) != 0 {
		t.Errorf("mid/tail must not be contacted: mid=%v tail=%v", mid.methods(), tail.methods())
	}
	// And the fence is left alone: releasing it is the layout's business.
	if !head.holeAt(pos) {
		t.Error("the head's HOLE was disturbed; the writer must not touch a fence")
	}
}

// 7. WRONG_EPOCH until epoch 2: the units reject epoch 1, the resolver bumps to
// epoch 2 on Refresh, and the chain restarts from the head and commits. Refresh
// is called exactly once.
func TestChainWrite_WrongEpochRestart_Succeeds(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	for _, f := range []*fakeUnit{head, mid, tail} {
		f.minEpoch = 2 // reject epoch < 2
	}
	res := chainOf(t, 1, head, mid, tail)
	res.bumpTo = 2 // Refresh advances the resolver to epoch 2
	p := newPool(t)

	const pos = uint64(5)
	payload := []byte("epoch-bump")
	if err := chainWrite(context.Background(), p, res, pos, payload); err != nil {
		t.Fatalf("chainWrite: unexpected error: %v", err)
	}
	if got := res.refreshes(); got != 1 {
		t.Errorf("Refresh count = %d, want 1", got)
	}
	// Head saw two Writes (epoch-1 rejected, epoch-2 accepted): chain restarted
	// from the head.
	if got := head.count("Write"); got != 2 {
		t.Errorf("head Write attempts = %d, want 2 (restart from head)", got)
	}
	if got, ok := tail.stored(pos); !ok || !bytes.Equal(got, payload) {
		t.Errorf("tail stored=%q ok=%v, want %q", got, ok, payload)
	}
}

// chainWrite rides through a seal wave that publishes the new epoch only after
// several refreshes: the units accept only epoch 2, but the resolver keeps
// reporting the stale epoch 1 for the first two Refreshes before it flips to 2.
// A one-shot refresh-and-retry would fail here; the epoch-wait loop polls
// until the layout lands and then commits. More than one Refresh proves the
// retry is not one-shot.
func TestChainWrite_RidesThroughDelayedSwap(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	for _, f := range []*fakeUnit{head, mid, tail} {
		f.minEpoch = 2 // reject epoch < 2
	}
	res := chainOf(t, 1, head, mid, tail)
	res.epochAfter = []uint64{1, 1, 2} // stale for two refreshes, then advance
	p := newPoolOpts(t, Options{EpochWaitTimeout: 200 * time.Millisecond, EpochWaitPoll: 10 * time.Millisecond})

	const pos = uint64(21)
	payload := []byte("delayed-swap")
	if err := chainWrite(context.Background(), p, res, pos, payload); err != nil {
		t.Fatalf("chainWrite: unexpected error: %v", err)
	}
	if got := res.refreshes(); got <= 1 {
		t.Errorf("Refresh count = %d, want > 1 (a one-shot refresh would have failed)", got)
	}
	if got, ok := tail.stored(pos); !ok || !bytes.Equal(got, payload) {
		t.Errorf("tail stored=%q ok=%v, want %q", got, ok, payload)
	}
}

// chainWrite gives up when the epoch never advances, bounded by
// EpochWaitTimeout: it neither succeeds nor spins forever, and the error names
// the position and the stuck epoch.
func TestChainWrite_EpochNeverAdvances_TimesOut(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	for _, f := range []*fakeUnit{head, mid, tail} {
		f.minEpoch = 2
	}
	res := chainOf(t, 1, head, mid, tail) // epochAfter/bumpTo unset: Refresh never advances
	p := newPoolOpts(t, Options{EpochWaitTimeout: 200 * time.Millisecond, EpochWaitPoll: 10 * time.Millisecond})

	const pos = uint64(6)
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- chainWrite(context.Background(), p, res, pos, []byte("stuck")) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want error when the epoch never advances, got nil")
		}
		msg := err.Error()
		if !strings.Contains(msg, fmt.Sprint(pos)) || !strings.Contains(msg, "epoch") {
			t.Errorf("error %q should name pos %d and the stuck epoch", msg, pos)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("chainWrite spun past its wait budget instead of timing out")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("chainWrite took %v, want to give up near EpochWaitTimeout (200ms)", elapsed)
	}
	if got := res.refreshes(); got <= 1 {
		t.Errorf("Refresh count = %d, want > 1 (polled the resolver while waiting)", got)
	}
}

// chainWrite rides through several back-to-back reconfigurations. The units
// accept only epoch 3, and the resolver climbs 1→2→3 across refreshes, so the
// chain must restart more than once — proving the restart guard allows every
// advance, not just the first (a one-shot guard would stop after one).
func TestChainWrite_MultiReconfig_RidesThrough(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	for _, f := range []*fakeUnit{head, mid, tail} {
		f.minEpoch = 3 // only epoch >= 3 is accepted
	}
	res := chainOf(t, 1, head, mid, tail)
	// Two advances, each after a stale poll: 1 (stale) → 2 (stale) → 3.
	res.epochAfter = []uint64{1, 2, 2, 3}
	p := newPoolOpts(t, Options{EpochWaitTimeout: 500 * time.Millisecond, EpochWaitPoll: 10 * time.Millisecond})

	const pos = uint64(31)
	payload := []byte("multi-reconfig")
	if err := chainWrite(context.Background(), p, res, pos, payload); err != nil {
		t.Fatalf("chainWrite: unexpected error: %v", err)
	}
	if got, ok := tail.stored(pos); !ok || !bytes.Equal(got, payload) {
		t.Errorf("tail stored=%q ok=%v, want %q", got, ok, payload)
	}
	// The head saw three write passes: epoch 1 and 2 rejected, epoch 3 accepted
	// — two restarts, i.e. more than a one-shot guard would permit.
	if got := head.count("Write"); got != 3 {
		t.Errorf("head Write attempts = %d, want 3 (epochs 1,2 rejected, 3 accepted)", got)
	}
}

// 7b. Wrong-epoch restart where the head already committed on the first pass:
// the restart's re-write to the head hits OVERWRITE-same (not a fresh write)
// and is reconciled via read-back, exercising the double-write reconciliation
// path that TestChainWrite_WrongEpochRestart_Succeeds does not (there, nothing
// is stored before the restart because every replica rejects epoch 1).
func TestChainWrite_WrongEpochRestart_ReconcilesCommittedHead(t *testing.T) {
	clk := &seqClock{}
	head, mid, tail := newFakeUnit(clk), newFakeUnit(clk), newFakeUnit(clk)
	mid.minEpoch = 2 // reject epoch 1 (WRONG_EPOCH), accept epoch 2
	res := chainOf(t, 1, head, mid, tail)
	res.bumpTo = 2 // Refresh advances the resolver to epoch 2
	p := newPool(t)

	const pos = uint64(11)
	payload := []byte("reconcile-me")
	if err := chainWrite(context.Background(), p, res, pos, payload); err != nil {
		t.Fatalf("chainWrite: unexpected error: %v", err)
	}
	if got := res.refreshes(); got != 1 {
		t.Errorf("Refresh count = %d, want exactly 1", got)
	}
	// Head committed the bytes on the first pass (epoch 1, before mid rejected
	// it). The restart's second Write at epoch 2 hits OVERWRITE-same and is
	// reconciled by a read-back rather than a fresh write.
	if got := head.methods(); len(got) != 3 || got[0] != "Write" || got[1] != "Write" || got[2] != "Read" {
		t.Errorf("head calls = %v, want [Write Write Read] (initial write, restart write -> AlreadyExists, read-back reconcile)", got)
	}
	if got, ok := mid.stored(pos); !ok || !bytes.Equal(got, payload) {
		t.Errorf("mid stored=%q ok=%v, want %q", got, ok, payload)
	}
	if got, ok := tail.stored(pos); !ok || !bytes.Equal(got, payload) {
		t.Errorf("tail stored=%q ok=%v, want %q", got, ok, payload)
	}
}

// 7c. A permanent (non-transient) error, e.g. Internal, fails fast without
// burning the retry budget: ErrNotCommitted names the replica after exactly
// one attempt, unlike a transient Unavailable which is retried (see
// TestChainWrite_TransientRetry_Succeeds).
func TestChainWrite_PermanentErrorFailsFast(t *testing.T) {
	clk := &seqClock{}
	head := newFakeUnit(clk)
	head.writeCode = codes.Internal
	mid, tail := newFakeUnit(clk), newFakeUnit(clk)
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	const pos = uint64(12)
	err := chainWrite(context.Background(), p, res, pos, []byte("x"))

	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("want ErrNotCommitted, got %v", err)
	}
	if nc.Replica != res.replicas[0].Endpoint {
		t.Errorf("ErrNotCommitted.Replica = %s, want head %s", nc.Replica, res.replicas[0].Endpoint)
	}
	if got := head.count("Write"); got != 1 {
		t.Errorf("head Write attempts = %d, want 1 (no retries for a permanent error)", got)
	}
	if len(mid.methods()) != 0 || len(tail.methods()) != 0 {
		t.Errorf("mid/tail should not be contacted after head's permanent error: mid=%v tail=%v", mid.methods(), tail.methods())
	}
}

// 7d. A capacity-exhausted head (the node's structured CAPACITY_EXHAUSTED
// rejection) fails fast and non-committally: exactly ONE Write — a full node
// frees no space on retry, so the per-replica budget is never burned — then
// ErrNotCommitted naming the replica, which is precisely the shape uploadChunk
// turns into a re-token. Later replicas are never contacted.
func TestChainWrite_CapacityExhausted_NotRetried_NotCommitted(t *testing.T) {
	clk := &seqClock{}
	head := newFakeUnit(clk)
	head.alwaysFull = true
	mid, tail := newFakeUnit(clk), newFakeUnit(clk)
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	const pos = uint64(13)
	err := chainWrite(context.Background(), p, res, pos, []byte("x"))

	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("want ErrNotCommitted, got %v", err)
	}
	if nc.Pos != pos || nc.Replica != res.replicas[0].Endpoint {
		t.Errorf("ErrNotCommitted = %+v, want pos=%d replica=%s", nc, pos, res.replicas[0].Endpoint)
	}
	if got := head.count("Write"); got != 1 {
		t.Errorf("head Write attempts = %d, want 1 (a capacity rejection must never be retried per-replica)", got)
	}
	if len(mid.methods()) != 0 || len(tail.methods()) != 0 {
		t.Errorf("mid/tail must not be contacted after the head's capacity rejection: mid=%v tail=%v", mid.methods(), tail.methods())
	}
}

// 7d'. A head whose disk is full (the node's OUT_OF_SPACE refusal) is treated
// as a full node: exactly ONE Write, then ErrNotCommitted, which IsNodeFull
// recognises. Later replicas are never contacted.
func TestChainWrite_OutOfSpace_NotRetried_NotCommitted(t *testing.T) {
	clk := &seqClock{}
	head := newFakeUnit(clk)
	head.outOfSpace = true
	mid, tail := newFakeUnit(clk), newFakeUnit(clk)
	res := chainOf(t, 1, head, mid, tail)

	err := chainWrite(context.Background(), newPool(t), res, 15, []byte("x"))
	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("want ErrNotCommitted, got %v", err)
	}
	if !IsNodeFull(err) {
		t.Errorf("IsNodeFull(%v) = false, want true for a full disk", err)
	}
	if got := head.count("Write"); got != 1 {
		t.Errorf("head Write attempts = %d, want 1 (a full disk is never retried per-replica)", got)
	}
	if len(mid.methods()) != 0 || len(tail.methods()) != 0 {
		t.Errorf("mid/tail must not be contacted after the head's refusal: mid=%v tail=%v", mid.methods(), tail.methods())
	}
}

// 7e. A bare ResourceExhausted (no Refusal) keeps its transient treatment:
// the full per-replica retry budget is spent before ErrNotCommitted. Pinned
// alongside 7d so a full node is decided by the refusal's reason, never by
// the bare code.
func TestChainWrite_BareResourceExhausted_StillRetriedTransient(t *testing.T) {
	clk := &seqClock{}
	head := newFakeUnit(clk)
	head.writeCode = codes.ResourceExhausted // bare code, no Refusal
	mid, tail := newFakeUnit(clk), newFakeUnit(clk)
	res := chainOf(t, 1, head, mid, tail)
	p := newPool(t)

	const pos = uint64(14)
	err := chainWrite(context.Background(), p, res, pos, []byte("x"))

	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("want ErrNotCommitted, got %v", err)
	}
	if got := head.count("Write"); got != 1+DefaultRetriesPerReplica {
		t.Errorf("head Write attempts = %d, want %d (bare ResourceExhausted keeps the transient retry budget)",
			got, 1+DefaultRetriesPerReplica)
	}
}

// 7f. ErrNotCommitted carries why the replica did not ack, and unwraps to it:
// the node's capacity refusal, a permanent error, the last transient error once
// the retries are spent, or the overwrite refusal of a fenced position. A full
// node, a broken one and a down one are then told apart by the caller.
func TestChainWrite_NotCommittedKeepsTheNodeError(t *testing.T) {
	const pos = uint64(21)
	cases := []struct {
		name     string
		setup    func(f *fakeUnit)
		wantCode codes.Code
		wantText string
	}{
		{"capacity", func(f *fakeUnit) { f.alwaysFull = true }, codes.ResourceExhausted, "capacity exhausted"},
		{"permanent", func(f *fakeUnit) { f.writeCode = codes.Internal }, codes.Internal, "scripted write error"},
		{"down", func(f *fakeUnit) { f.alwaysDown = true }, codes.Unavailable, "fake: down"},
		{"fenced", func(f *fakeUnit) { f.holes[pos] = true }, codes.AlreadyExists, "fenced"},
		{"read-back fails", func(f *fakeUnit) {
			f.store[pos] = []byte("x")
			f.readCode = codes.Unavailable
		}, codes.Unavailable, "reading it back"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := &seqClock{}
			head := newFakeUnit(clk)
			tc.setup(head)
			res := chainOf(t, 1, head, newFakeUnit(clk), newFakeUnit(clk))

			err := chainWrite(context.Background(), newPool(t), res, pos, []byte("x"))
			var nc ErrNotCommitted
			if !errors.As(err, &nc) {
				t.Fatalf("want ErrNotCommitted, got %v", err)
			}
			if got := status.Code(err); got != tc.wantCode {
				t.Errorf("status.Code = %v, want %v: ErrNotCommitted must unwrap to the node's error", got, tc.wantCode)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error %q should carry the node's error (%q)", err, tc.wantText)
			}
		})
	}
}

// 7g. A replica the client could not even dial is not committed either, and
// the dial error is the cause: in secure mode a node with no operator address
// fails closed before any connection is made.
func TestChainWrite_DialErrorIsTheCause(t *testing.T) {
	res := &fakeResolver{epoch: 1, replicas: []layout.NodeRef{{ProviderID: 42, Endpoint: "127.0.0.1:1"}}}
	err := chainWrite(context.Background(), securePool(t).op(0), res, 5, []byte("x"))
	var nc ErrNotCommitted
	if !errors.As(err, &nc) {
		t.Fatalf("want ErrNotCommitted, got %v", err)
	}
	if !strings.Contains(err.Error(), "node 42: no operator address") {
		t.Errorf("error %q should carry the dial error", err)
	}
}

// 8. Releasing a failed position is the layout's job, so there are no
// client-side fill tests: the two re-token tests in transfer_test.go assert that
// no replica receives a client Fill.

// NR-06: an OVERWRITE refusal leads to the read-back under whatever code it
// arrives, so a position already holding our bytes is written.
func TestChainWrite_OverwriteUnderAnotherCodeIsReadBack(t *testing.T) {
	head := newFakeUnit(&seqClock{})
	head.store[3] = []byte("data")
	head.overwriteCode = codes.Internal
	res := chainOf(t, 1, head)
	if err := chainWrite(context.Background(), newPool(t), res, 3, []byte("data")); err != nil {
		t.Fatalf("chainWrite = %v, want nil: the position holds our bytes", err)
	}
	if n := head.count("Read"); n != 1 {
		t.Errorf("%d reads, want the one read-back", n)
	}
}

// An expired capability leaves the position to a re-token, which mints a fresh
// one; any other capability refusal fails the write at once and names its
// reason, since no retry or re-token can fix it.
func TestChainWrite_CapabilityRefusals(t *testing.T) {
	for _, tc := range []struct {
		reason   storagev1.RefusalReason
		reTokens bool
	}{
		{storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_EXPIRED, true},
		{storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_MISSING, false},
		{storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_INVALID, false},
		{storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_USER_MISMATCH, false},
		{storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_OUT_OF_RANGE, false},
	} {
		t.Run(tc.reason.String(), func(t *testing.T) {
			head := newFakeUnit(&seqClock{})
			head.capRefusal = tc.reason
			res := chainOf(t, 1, head)
			err := chainWrite(context.Background(), newPool(t), res, 3, []byte("data"))
			var nc ErrNotCommitted
			if got := errors.As(err, &nc); got != tc.reTokens {
				t.Fatalf("chainWrite = %v; ErrNotCommitted (re-token) = %v, want %v", err, got, tc.reTokens)
			}
			if !tc.reTokens && !strings.Contains(err.Error(), tc.reason.String()) {
				t.Errorf("chainWrite = %v, want the refusal named", err)
			}
			if n := head.count("Write"); n != 1 {
				t.Errorf("%d writes, want 1: a refusal is not retried on the replica", n)
			}
		})
	}
}
