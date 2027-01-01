package transfer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/authtls"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/hostport"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layoutaddr"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/rpcdetail"
)

// Defaults for Options fields left at their zero value.
const (
	// DefaultRPCTimeout is the per-RPC deadline applied via context.WithTimeout
	// to every Write/Read call, before the time its payload is allowed (see
	// DefaultMinTransferRate).
	DefaultRPCTimeout = 5 * time.Second
	// DefaultMinTransferRate is the slowest link, in bytes per second, a Write
	// or Read is given time for: a 1 MiB chunk gets 16s on top of the
	// RPCTimeout. A link slower than this fails the RPC; one faster finishes
	// early, so the allowance costs nothing when the link is good.
	DefaultMinTransferRate = 64 << 10
	// DefaultRetriesPerReplica is the number of extra attempts (beyond the
	// first) made against a single replica on a transient error before giving
	// up on it.
	DefaultRetriesPerReplica = 2
	// DefaultReTokenAttempts caps how many times the orchestrator re-requests
	// write tokens when a chain write fails to commit.
	DefaultReTokenAttempts = 4
	// DefaultDownloadConcurrency bounds parallel chunk downloads on the read
	// path.
	DefaultDownloadConcurrency = 4
	// DefaultUploadConcurrency bounds the chunks one upload has in flight.
	// With one, a chunk's R Writes run one after another, so an upload moves
	// at about the link's speed over R; each chunk more in flight adds as much
	// again, until the link is full.
	DefaultUploadConcurrency = 4
	// DefaultCompleteAttempts caps the total number of CompleteUpload calls
	// UploadFile makes before giving up with ErrNotAvailable. A PENDING result
	// may be transient (e.g. a node briefly unreachable during the probe), so
	// it is worth a couple of retries beyond the first attempt.
	DefaultCompleteAttempts = 3
	// DefaultCompleteRetryBackoff is the pause before the second CompleteUpload
	// attempt after a PENDING answer, doubling for each further attempt. A
	// replica that was unreachable for the probe, or a node the health loop has
	// not yet sealed forward, needs a moment, not a retry a millisecond later.
	DefaultCompleteRetryBackoff = time.Second
	// DefaultEpochWaitTimeout is the total time chainWrite/chainRead wait for
	// the resolver's epoch to advance after a WRONG_EPOCH whose refresh still
	// reports the stale epoch — i.e. a node was sealed to a new epoch before the
	// control plane published the matching layout (a reconfiguration seal wave
	// in progress). Past this budget the operation fails rather than retrying at
	// the stale epoch forever.
	DefaultEpochWaitTimeout = 10 * time.Second
	// DefaultEpochWaitPoll is the interval between resolver refresh attempts
	// while waiting for the epoch to advance.
	DefaultEpochWaitPoll = 250 * time.Millisecond
	// DefaultControlPlaneWait is the total time a CONTROL-PLANE call
	// (SubmitUpload / NextTokens / CompleteUpload) keeps retrying a transient
	// failure before giving up on the whole operation.
	//
	// A minute outlasts what makes the layout service unavailable in practice:
	// a crash restart (a couple of seconds), an upgrade or a host reboot, or
	// MySQL coming back — each seen to take from 5s to a minute on the
	// testnet, where a 5s budget failed the uploads in flight, some after
	// every chunk was written.
	// The control plane is a hard dependency for uploads by design (there is no
	// way to reserve a position without it), so the contract stays
	// retry-then-fail; a layout that is really gone fails the upload after a
	// minute.
	DefaultControlPlaneWait = time.Minute
	// DefaultControlPlaneBackoff is the first pause between control-plane retries.
	// It doubles up to ControlPlaneMaxBackoff, so a brief blip costs one short
	// pause while a longer outage is not hammered.
	DefaultControlPlaneBackoff = 200 * time.Millisecond
	// DefaultControlPlaneMaxBackoff caps that pause: however long the outage, a
	// call is retried within 2s of the layout coming back.
	DefaultControlPlaneMaxBackoff = 2 * time.Second
	// DefaultRetryBackoff is the first pause before a data-path retry (a Write
	// a replica failed transiently, or a re-token after an unreachable one). It
	// doubles up to DefaultRetryMaxBackoff.
	DefaultRetryBackoff = 100 * time.Millisecond
	// DefaultRetryMaxBackoff caps the data-path retry pause.
	DefaultRetryMaxBackoff = time.Second
	// DefaultRetryWindow is how long a chunk keeps retrying a replica that fails
	// transiently. 30s outlasts a node's crash restart (systemd's RestartSec=2,
	// then startup) and a restart for an upgrade, which on the testnet took
	// 12-20s and failed the uploads in flight under a 10s window. A node down
	// for longer still fails them wherever every stripe includes it (six nodes
	// at R=5): a re-token then cannot route around it.
	DefaultRetryWindow = 30 * time.Second
	// DefaultIdleConnTimeout is how long a node connection goes unused before
	// it is closed. Five minutes spans the gaps of an application that uploads
	// or reads now and then, so it seldom pays a dial per file, yet lets go of
	// a node it stopped using. Meanwhile Go's TCP keepalive (every 15s) keeps
	// the connection's state alive in the NATs and firewalls on its way.
	DefaultIdleConnTimeout = 5 * time.Minute
	// DefaultUnreachableCooldown is how long a node a read could not reach is
	// asked after the other replicas by a Client's reads, unless it answers
	// one first. Half a minute spans a crash restart or a brief partition,
	// during which every chunk read starting at the node would otherwise wait
	// out a deadline first, and asks a node that is back soon after.
	DefaultUnreachableCooldown = 30 * time.Second
)

// Options tunes the client data path. The zero value is usable: each unset
// field takes its documented default.
type Options struct {
	// RPCTimeout bounds every Write/Read RPC via context.WithTimeout, plus the
	// time its payload takes at MinTransferRate. The zero value selects
	// DefaultRPCTimeout.
	RPCTimeout time.Duration
	// MinTransferRate, in bytes per second, is the slowest link a Write or Read
	// is given time for: each gets RPCTimeout plus its payload's size over this
	// rate. The zero value selects DefaultMinTransferRate.
	MinTransferRate int64
	// RetriesPerReplica is the number of extra attempts (beyond the first)
	// against a single replica on a transient error. The zero value selects
	// DefaultRetriesPerReplica.
	RetriesPerReplica int
	// ReTokenAttempts caps total attempts per chunk (initial + re-tokened). The
	// zero value selects DefaultReTokenAttempts.
	ReTokenAttempts int
	// DownloadConcurrency bounds parallel chunk downloads. The zero value
	// selects DefaultDownloadConcurrency.
	DownloadConcurrency int
	// UploadConcurrency bounds the chunks one upload writes at once, each
	// chunk's chain still head→tail. The zero value selects
	// DefaultUploadConcurrency.
	UploadConcurrency int
	// CompleteAttempts caps the total CompleteUpload calls per UploadFile. The
	// zero value selects DefaultCompleteAttempts.
	CompleteAttempts int
	// CompleteRetryBackoff is the pause after a PENDING CompleteUpload answer
	// before the next attempt, doubling per attempt. The zero value selects
	// DefaultCompleteRetryBackoff.
	CompleteRetryBackoff time.Duration
	// EpochWaitTimeout bounds how long chainWrite/chainRead wait for the
	// resolver's epoch to advance after a WRONG_EPOCH whose refresh still
	// reports the stale epoch (a reconfiguration seal wave in progress). The
	// zero value selects DefaultEpochWaitTimeout.
	//
	// Under repeated back-to-back reconfigurations a single chunk's total wall
	// time can approach ReTokenAttempts × (EpochWaitTimeout + write time) +
	// (ReTokenAttempts−1) × EpochWaitTimeout: each failed attempt may ride one
	// epoch wave inside chainWrite (one EpochWaitTimeout) AND, when it
	// re-tokens, one seal wave inside retoken (another EpochWaitTimeout, same
	// budget), and there are ReTokenAttempts−1 re-tokens between the
	// ReTokenAttempts write attempts. A never-advancing epoch, by contrast,
	// fails after a single EpochWaitTimeout (a hard error, no re-token).
	EpochWaitTimeout time.Duration
	// EpochWaitPoll is the interval between resolver refresh attempts while
	// waiting for the epoch to advance. The zero value selects
	// DefaultEpochWaitPoll.
	EpochWaitPoll time.Duration
	// ControlPlaneWait bounds the total time spent retrying a transient
	// control-plane failure. The zero value selects DefaultControlPlaneWait; a
	// negative value disables retrying entirely (fail on the first error).
	ControlPlaneWait time.Duration
	// ControlPlaneBackoff is the first inter-retry pause, doubling thereafter. The
	// zero value selects DefaultControlPlaneBackoff.
	ControlPlaneBackoff time.Duration
	// ControlPlaneMaxBackoff caps the inter-retry pause (also never more than a
	// quarter of ControlPlaneWait). The zero value selects
	// DefaultControlPlaneMaxBackoff.
	ControlPlaneMaxBackoff time.Duration
	// RetryBackoff is the first pause before a data-path retry, doubling up to
	// RetryMaxBackoff. The zero value selects DefaultRetryBackoff.
	RetryBackoff time.Duration
	// RetryMaxBackoff caps the data-path retry pause. The zero value selects
	// DefaultRetryMaxBackoff.
	RetryMaxBackoff time.Duration
	// RetryWindow is how long a chunk keeps retrying a replica that fails
	// transiently, past RetriesPerReplica: a replica is given up on once it has
	// had its RetriesPerReplica retries AND the chunk's window has passed. The
	// zero value selects DefaultRetryWindow; a negative value leaves
	// RetriesPerReplica alone in charge.
	RetryWindow time.Duration
	// IdleConnTimeout is how long a node connection may go without an RPC
	// before it is closed; the next RPC to that node dials it again. It
	// matters to a Client, whose connections outlive a file. The zero value
	// selects DefaultIdleConnTimeout; a negative value keeps idle connections
	// open.
	IdleConnTimeout time.Duration
	// UnreachableCooldown is how long a node a read could not reach — no
	// connection, or no answer within the Read's deadline — is asked after
	// the other replicas by every read of the Client, unless it answers one
	// first: demoted, never skipped. It is also how long a node a chunk gave
	// up on, unanswered after its retries and retry window, is in the write
	// cooldown: a chunk whose position's chain holds it re-tokens at once,
	// once, unless the node answers a Write first. The reads' memory and the
	// writes' are apart: a read's failure never moves a write. The zero value
	// selects DefaultUnreachableCooldown; a negative value turns both off.
	UnreachableCooldown time.Duration

	// LayoutServiceAddress is the layout service's on-chain identity as an
	// EIP-55 hex address. Required unless InsecureTransport: DialLayout
	// verifies the layout server's TLS cert binding against it, and a secure
	// dial with an empty or malformed address is an error (there is nothing to
	// verify the server against). It does not affect node dials — node operator
	// addresses come from GetLayout, per node.
	LayoutServiceAddress string
	// InsecureTransport dials plaintext for both the layout dial (DialLayout)
	// and every node dial (unitPool). It is a dev/test-only opt-out of the
	// verified-TLS default; leave it false in production.
	InsecureTransport bool
	// PrivateEndpoints maps a provider id to the host:port its node is dialed
	// at in place of the endpoint the layout names: an address inside the
	// nodes' network, which keeps a server's traffic to them off the public
	// one (relayer-design.md §7.2). Only the dial target changes: the node is
	// still verified by its binding to the operator the layout names, and its
	// connection is still the layout's node's, kept across refreshes. An
	// entry that is not a host and a port from 1 to 65535 is refused.
	PrivateEndpoints map[uint64]string
	// UserKey is the hex secp256k1 private key of a storage key, with or
	// without a 0x prefix. When set, DialLayout presents a user-context client
	// cert bound to it, which the layout's calls for a user require (an
	// upload's SubmitUpload and CompleteUpload, ListFiles, GetStanding,
	// DeleteFile): naming the user is not enough, the caller has to prove
	// control of its key.
	//
	// Empty keeps the connection anonymous, which only the open calls take,
	// such as GetPrices: uploads, deletes and a hot node's reads need the key.
	//
	// NEVER logged, and never included in an error — see DialLayout.
	UserKey string
}

// resolveOptions turns a variadic option list into resolved Options: no value
// means all defaults; the first value wins otherwise (the v1 client's
// variadic-option convention — see ../0g-storage-client transfer.Upload).
func resolveOptions(option []Options) (Options, error) {
	var o Options
	if len(option) > 0 {
		o = option[0]
	}
	return o.withDefaults()
}

// withDefaults returns a copy of o with every zero-value field replaced by its
// documented default. A negative field is rejected: it can never be a
// deliberate "unset" value (that is what zero means here), so it is treated as
// a caller error rather than silently clamped or defaulted.
func (o Options) withDefaults() (Options, error) {
	if o.RPCTimeout < 0 {
		return Options{}, fmt.Errorf("transfer: Options.RPCTimeout %v must not be negative", o.RPCTimeout)
	}
	if o.RPCTimeout == 0 {
		o.RPCTimeout = DefaultRPCTimeout
	}
	if o.MinTransferRate < 0 {
		return Options{}, fmt.Errorf("transfer: Options.MinTransferRate %d must not be negative", o.MinTransferRate)
	}
	if o.MinTransferRate == 0 {
		o.MinTransferRate = DefaultMinTransferRate
	}
	if o.RetriesPerReplica < 0 {
		return Options{}, fmt.Errorf("transfer: Options.RetriesPerReplica %d must not be negative", o.RetriesPerReplica)
	}
	if o.RetriesPerReplica == 0 {
		o.RetriesPerReplica = DefaultRetriesPerReplica
	}
	if o.ReTokenAttempts < 0 {
		return Options{}, fmt.Errorf("transfer: Options.ReTokenAttempts %d must not be negative", o.ReTokenAttempts)
	}
	if o.ReTokenAttempts == 0 {
		o.ReTokenAttempts = DefaultReTokenAttempts
	}
	if o.DownloadConcurrency < 0 {
		return Options{}, fmt.Errorf("transfer: Options.DownloadConcurrency %d must not be negative", o.DownloadConcurrency)
	}
	if o.DownloadConcurrency == 0 {
		o.DownloadConcurrency = DefaultDownloadConcurrency
	}
	if o.UploadConcurrency < 0 {
		return Options{}, fmt.Errorf("transfer: Options.UploadConcurrency %d must not be negative", o.UploadConcurrency)
	}
	if o.UploadConcurrency == 0 {
		o.UploadConcurrency = DefaultUploadConcurrency
	}
	if o.CompleteAttempts < 0 {
		return Options{}, fmt.Errorf("transfer: Options.CompleteAttempts %d must not be negative", o.CompleteAttempts)
	}
	if o.CompleteAttempts == 0 {
		o.CompleteAttempts = DefaultCompleteAttempts
	}
	if o.CompleteRetryBackoff < 0 {
		return Options{}, fmt.Errorf("transfer: Options.CompleteRetryBackoff %v must not be negative", o.CompleteRetryBackoff)
	}
	if o.CompleteRetryBackoff == 0 {
		o.CompleteRetryBackoff = DefaultCompleteRetryBackoff
	}
	// ControlPlaneWait is the one budget where NEGATIVE is meaningful rather than
	// an error: it means "do not retry", which a caller who wants to see the first
	// failure immediately (a health check, a test) legitimately wants. Zero still
	// means "take the default", consistent with every other field.
	if o.ControlPlaneWait == 0 {
		o.ControlPlaneWait = DefaultControlPlaneWait
	}
	if o.ControlPlaneBackoff < 0 {
		return Options{}, fmt.Errorf("transfer: Options.ControlPlaneBackoff %v must not be negative", o.ControlPlaneBackoff)
	}
	if o.ControlPlaneBackoff == 0 {
		o.ControlPlaneBackoff = DefaultControlPlaneBackoff
	}
	if o.ControlPlaneMaxBackoff < 0 {
		return Options{}, fmt.Errorf("transfer: Options.ControlPlaneMaxBackoff %v must not be negative", o.ControlPlaneMaxBackoff)
	}
	if o.ControlPlaneMaxBackoff == 0 {
		o.ControlPlaneMaxBackoff = DefaultControlPlaneMaxBackoff
	}
	if o.RetryBackoff < 0 {
		return Options{}, fmt.Errorf("transfer: Options.RetryBackoff %v must not be negative", o.RetryBackoff)
	}
	if o.RetryBackoff == 0 {
		o.RetryBackoff = DefaultRetryBackoff
	}
	if o.RetryMaxBackoff < 0 {
		return Options{}, fmt.Errorf("transfer: Options.RetryMaxBackoff %v must not be negative", o.RetryMaxBackoff)
	}
	if o.RetryMaxBackoff == 0 {
		o.RetryMaxBackoff = DefaultRetryMaxBackoff
	}
	// Negative is meaningful, as for ControlPlaneWait: no window.
	if o.RetryWindow == 0 {
		o.RetryWindow = DefaultRetryWindow
	}
	// Negative is meaningful here too: never close an idle connection.
	if o.IdleConnTimeout == 0 {
		o.IdleConnTimeout = DefaultIdleConnTimeout
	}
	// Negative is meaningful here too: no node is asked last for a failed read.
	if o.UnreachableCooldown == 0 {
		o.UnreachableCooldown = DefaultUnreachableCooldown
	}
	if o.EpochWaitTimeout < 0 {
		return Options{}, fmt.Errorf("transfer: Options.EpochWaitTimeout %v must not be negative", o.EpochWaitTimeout)
	}
	if o.EpochWaitTimeout == 0 {
		o.EpochWaitTimeout = DefaultEpochWaitTimeout
	}
	if o.EpochWaitPoll < 0 {
		return Options{}, fmt.Errorf("transfer: Options.EpochWaitPoll %v must not be negative", o.EpochWaitPoll)
	}
	if o.EpochWaitPoll == 0 {
		o.EpochWaitPoll = DefaultEpochWaitPoll
	}
	for id, endpoint := range o.PrivateEndpoints {
		if err := hostport.Check(endpoint); err != nil {
			return Options{}, fmt.Errorf("transfer: Options.PrivateEndpoints: provider %d: %q: %w", id, endpoint, err)
		}
	}
	// The pool keeps its own copy: a caller changing its map later would
	// change the dials under it.
	o.PrivateEndpoints = maps.Clone(o.PrivateEndpoints)
	return o, nil
}

// Resolver maps a logical write position to the epoch and ordered replica set
// (head→tail) that currently own it, and refreshes that mapping after the units
// report a stale epoch. Task 5 adapts *placement.Client to this interface; the
// tests fake it.
type Resolver interface {
	// Resolve returns the current epoch and the ordered replicas for pos.
	Resolve(ctx context.Context, pos uint64) (epoch uint64, replicas []layout.NodeRef, err error)
	// Refresh reloads the layout/epoch from the control plane.
	Refresh(ctx context.Context) error
}

// unitPool holds one lazily-dialed gRPC connection per node and hands out
// StorageUnit clients over them. It is safe for concurrent use. opts carries
// the already-resolved (withDefaults applied) policy for every RPC issued
// through this pool: writer.go and reader.go take deadlines from rpcTimeout
// and read opts.RetriesPerReplica off it, and transfer.go reads opts.ReTokenAttempts /
// opts.DownloadConcurrency for the functions that already hold a *fileOp.
//
// Nothing in it belongs to one file, so files may share it: what does — a
// file's chunk size and its write capabilities — is its fileOp's.
type unitPool struct {
	mu sync.Mutex
	// conns is keyed by the whole node: its provider id, endpoint and
	// operator address. A connection verified a binding to the operator its
	// layout named, so one the layout now names another way is not reused.
	conns  map[layout.NodeRef]*grpc.ClientConn
	closed bool
	opts   Options
	// pruned is the epoch of the latest layout a prune applied. Guarded by
	// mu.
	pruned uint64
	// id is the user's certificate every secure node dial presents, so a node
	// can match a write capability to its caller; minted on the first dial,
	// nil without opts.UserKey. Guarded by mu.
	id *authtls.Identity
	// unreachable is when a read last found each node unreachable: for
	// opts.UnreachableCooldown after it, reads ask the node after the other
	// replicas. A read the node answers forgets it, and so does a prune of a
	// layout that no longer names it. Guarded by mu.
	unreachable map[layout.NodeRef]time.Time
	// cooling is when a chunk last gave up on each node unanswered, after
	// its retries and retry window: for opts.UnreachableCooldown after it, a
	// chunk whose position's chain holds the node re-tokens at once, once
	// (uploadChunk). A Write the node answers forgets it, and so does a
	// prune of a layout that no longer names it. Reads never touch it.
	// Guarded by mu.
	cooling map[layout.NodeRef]time.Time
}

// fileOp is one upload's or download's use of a unitPool: the pool's
// connections and options, plus what is that file's alone. Keeping these out
// of the pool is what lets files share one: a capability names its file's
// user and positions, and must never ride on another file's writes.
type fileOp struct {
	*unitPool
	// chunkSize is the transfer's chunk size, the most a Read returns: the
	// deadline of an upload's Read of its reservation, whose length it cannot
	// know, allows for that much (see rpcTimeout). A download's Read allows
	// for its chunk's own length.
	chunkSize int64

	// auth is the user's statement a relayer carries for the file, which
	// its re-tokens carry to the layout; nil on the user's own upload.
	auth *layoutv1.RelayAuthorization

	mu sync.Mutex
	// grants are the write capabilities the upload was issued, newest last.
	// Guarded by mu.
	grants []grant

	// turn is held by the one chunk re-tokening (see uploadChunk).
	turn chan struct{}
}

// op starts a file's use of p, at chunkSize.
func (p *unitPool) op(chunkSize int64) *fileOp {
	return &fileOp{unitPool: p, chunkSize: chunkSize, turn: make(chan struct{}, 1)}
}

// grant is a write capability and the count positions from start it covers.
type grant struct {
	start, count uint64
	token        []byte
}

// grant records the capability for count positions from start; an insecure
// layout grants none, and none is recorded.
func (p *fileOp) grant(start, count uint64, token []byte) {
	if len(token) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.grants = append(p.grants, grant{start: start, count: count, token: token})
}

// capability is the newest capability covering pos, which a Write of pos
// carries; nil when none does.
func (p *fileOp) capability(pos uint64) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := len(p.grants) - 1; i >= 0; i-- {
		if g := p.grants[i]; pos >= g.start && pos-g.start < g.count {
			return g.token
		}
	}
	return nil
}

// rpcTimeout is the deadline of a data RPC carrying n payload bytes:
// RPCTimeout, plus n at MinTransferRate. A fixed deadline failed every RPC of a
// whole chunk on a link too slow to move it in RPCTimeout.
func (p *unitPool) rpcTimeout(n int64) time.Duration {
	return p.opts.RPCTimeout + time.Duration(n)*time.Second/time.Duration(p.opts.MinTransferRate)
}

// newUnitPool returns an empty, ready-to-use unit pool applying the given
// (already-resolved) options. Callers should resolve Options.withDefaults()
// once at the public entry point and pass the result here.
func newUnitPool(opts Options) *unitPool {
	return &unitPool{conns: make(map[layout.NodeRef]*grpc.ClientConn), opts: opts,
		unreachable: make(map[layout.NodeRef]time.Time), cooling: make(map[layout.NodeRef]time.Time)}
}

// errClientClosed is what an operation on a closed Client fails with.
var errClientClosed = errors.New("transfer: the Client is closed")

// checkOpen is errClientClosed once p is closed, nil before.
func (p *unitPool) checkOpen() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errClientClosed
	}
	return nil
}

// minKeepaliveTime is gRPC's floor for a keepalive interval: a lower one is
// raised to it, with a warning on every dial.
const minKeepaliveTime = 10 * time.Second

// pinged drops a connection that died without a word — its far end's host
// lost power, or the path to it black-holes. TCP takes many minutes to give up
// on one with data unacknowledged, failing every RPC on it meanwhile, even
// once the far end is back. So while an RPC is in flight and nothing was heard
// for rpcTimeout (at least gRPC's 10s), the far end is pinged, and the
// connection dropped unless it answers within rpcTimeout: the next RPC dials
// afresh. An idle connection is not pinged.
func pinged(rpcTimeout time.Duration) grpc.DialOption {
	return grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: max(rpcTimeout, minKeepaliveTime), Timeout: rpcTimeout})
}

// client returns a StorageUnit client for node, dialing (once) on first use and
// reusing the connection thereafter (keyed by node). grpc.NewClient is
// lazy, so this does not block on connectivity; the connection is established
// on the first RPC and bounded by that RPC's context deadline — so in secure
// mode the binding check (see nodeCreds) also surfaces on the first RPC, along
// the same error path a down node would take.
//
// Fail closed: in secure mode a node with no operator address never reaches
// grpc.NewClient — nodeCreds returns the dial error before any connection is
// created or cached, so a later retry re-hits the same error rather than a
// stale plaintext connection.
func (p *unitPool) client(node layout.NodeRef) (storagev1.StorageUnitClient, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errClientClosed
	}
	conn, ok := p.conns[node]
	if !ok {
		creds, err := p.nodeCreds(node)
		if err != nil {
			return nil, err
		}
		target := node.Endpoint
		if private, ok := p.opts.PrivateEndpoints[node.ProviderID]; ok {
			target = private
		}
		// A Read response carries a whole chunk: admit the largest the layout
		// may configure, plus framing, rather than gRPC's 4 MiB default. A
		// lost connection is redialed at the data path's retry pace: by
		// gRPC's default (1s, then 1.6s more) a node back from a 2s restart
		// would still fail every retry until the redial. A dial may still
		// take as long as the RPC waiting on it. A connection no RPC used for
		// IdleConnTimeout is closed, and the next RPC dials it again (gRPC's
		// idle mode, which an RPC in flight keeps out of); zero turns that
		// off, as a negative IdleConnTimeout asks.
		conn, err = grpc.NewClient(target, grpc.WithTransportCredentials(creds),
			pinged(p.opts.RPCTimeout),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(layout.MaxMessageSize)),
			grpc.WithIdleTimeout(max(p.opts.IdleConnTimeout, 0)),
			grpc.WithConnectParams(grpc.ConnectParams{
				Backoff:           backoff.Config{BaseDelay: p.opts.RetryBackoff, Multiplier: 2, Jitter: 0.2, MaxDelay: p.opts.RetryMaxBackoff},
				MinConnectTimeout: p.opts.RPCTimeout,
			}))
		if err != nil {
			return nil, fmt.Errorf("transfer: dial %q: %w", target, err)
		}
		p.conns[node] = conn
	}
	return storagev1.NewStorageUnitClient(conn), nil
}

// nodeCreds selects transport credentials for dialing node. Insecure mode
// (Options.InsecureTransport) dials plaintext.
// Secure mode presents the user's certificate when Options.UserKey is set (a
// secure node writes only for the user a write capability names; reads need
// none) and accepts the node only if its server cert binds — via authtls.NodeCertContext
// — to the operator address GetLayout reported for the node's provider id. An
// empty operator address is a fail-closed per-node dial error, never a silent
// plaintext fallback.
func (p *unitPool) nodeCreds(node layout.NodeRef) (credentials.TransportCredentials, error) {
	if p.opts.InsecureTransport {
		return insecure.NewCredentials(), nil
	}
	if node.OperatorAddress == "" {
		return nil, fmt.Errorf("transfer: node %d: no operator address", node.ProviderID)
	}
	if p.id == nil && p.opts.UserKey != "" {
		id, err := userIdentity(p.opts, "node dial")
		if err != nil {
			return nil, err
		}
		p.id = id
	}
	cfg := authtls.ClientTLS(p.id, authtls.NodeCertContext, node.ProviderID, common.HexToAddress(node.OperatorAddress))
	return credentials.NewTLS(cfg), nil
}

// DialLayout dials the layout service at addr per opts. addr is read by
// layoutaddr.Parse: host, host:port, https://host or https://host:port, the
// port 443 when absent; anything else is an error. Secure by default: it
// verifies the server's TLS cert binds (authtls.LayoutCertContext,
// authtls.LayoutProviderID) to opts.LayoutServiceAddress — the layout
// service's on-chain identity — so an impostor at addr is refused at the
// handshake, indistinguishable from the service being down. In secure mode an
// empty or malformed LayoutServiceAddress is an error: there is nothing to
// verify the server against. opts.InsecureTransport dials plaintext (dev/test
// only), whatever addr's scheme. Like grpc.NewClient, the
// returned connection is lazy; a bad binding surfaces on the first RPC. It is
// pinged as a node's is, by opts.RPCTimeout, DefaultRPCTimeout at least.
func DialLayout(addr string, opts Options) (*grpc.ClientConn, error) {
	target, err := layoutaddr.Parse(addr)
	if err != nil {
		return nil, fmt.Errorf("transfer: DialLayout: %w", err)
	}
	dial := func(creds credentials.TransportCredentials) (*grpc.ClientConn, error) {
		return grpc.NewClient(target, grpc.WithTransportCredentials(creds), pinged(max(opts.RPCTimeout, DefaultRPCTimeout)),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(layout.MaxMessageSize)))
	}
	if opts.InsecureTransport {
		if opts.UserKey != "" {
			// There is no TLS to carry a binding, so the billed RPCs will see an
			// anonymous caller. Say so rather than letting a dev believe they
			// are authenticating.
			log.Print("transfer: WARN Options.UserKey is ignored with InsecureTransport: " +
				"there is no TLS to carry the binding, so the caller is anonymous")
		}
		return dial(insecure.NewCredentials())
	}
	if opts.LayoutServiceAddress == "" {
		return nil, errors.New("transfer: DialLayout requires Options.LayoutServiceAddress (the layout service's on-chain identity address) in secure mode; set Options.InsecureTransport for plaintext (dev only)")
	}
	if !common.IsHexAddress(opts.LayoutServiceAddress) {
		return nil, fmt.Errorf("transfer: DialLayout: Options.LayoutServiceAddress %q is not a valid hex address", opts.LayoutServiceAddress)
	}
	want := common.HexToAddress(opts.LayoutServiceAddress)

	// The user identity, when one is configured. Without it the connection is
	// anonymous — fine for reads, refused by the billed RPCs.
	id, err := userIdentity(opts, "DialLayout")
	if err != nil {
		return nil, err
	}
	cfg := authtls.ClientTLS(id, authtls.LayoutCertContext, authtls.LayoutProviderID, want)
	return dial(credentials.NewTLS(cfg))
}

// userIdentity mints the TLS identity opts.UserKey binds under
// authtls.UserCertContext, nil when there is no key; caller names the entry
// point in the error.
func userIdentity(opts Options, caller string) (*authtls.Identity, error) {
	if opts.UserKey == "" {
		return nil, nil
	}
	key, err := crypto.HexToECDSA(strings.TrimPrefix(opts.UserKey, "0x"))
	if err != nil {
		// Deliberately says nothing about the value, not even its length: an
		// error string is the one place a private key most easily escapes
		// into a log.
		return nil, fmt.Errorf("transfer: %s: Options.UserKey is not a valid hex secp256k1 private key", caller)
	}
	id, err := authtls.NewIdentity(authtls.UserCertContext, authtls.LayoutProviderID, key)
	if err != nil {
		return nil, fmt.Errorf("transfer: %s: mint user identity: %w", caller, err)
	}
	return id, nil
}

// prune closes the connections to nodes keep does not name: after a layout
// refresh keep is every node the new layout names, so a node replaced, or one
// that moved or changed operator, is dialed afresh on its next use and its old
// connection is not kept. An RPC still in flight on a closed connection fails
// as Canceled, which the data path takes as that replica failing: a write
// re-tokens and a read asks another replica, both placed by the new layout.
// It was at the epoch the refresh moved past, where a write meets WRONG_EPOCH
// at the chain's sealed members anyway.
//
// keep is the node list of the layout at epoch. Files sharing the pool
// refresh at once, so the prune of an older layout can come after a newer
// one's: it closes nothing, or it would close the connection to the node that
// took a replaced node's slot.
func (p *unitPool) prune(epoch uint64, keep []layout.NodeRef) {
	named := make(map[layout.NodeRef]bool, len(keep))
	for _, n := range keep {
		named[n] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if epoch < p.pruned {
		return
	}
	p.pruned = epoch
	for node, conn := range p.conns {
		if !named[node] {
			_ = conn.Close()
			delete(p.conns, node)
		}
	}
	for node := range p.unreachable {
		if !named[node] {
			delete(p.unreachable, node)
		}
	}
	for node := range p.cooling {
		if !named[node] {
			delete(p.cooling, node)
		}
	}
}

// noteRead records how a Read of node ended: with no answer (isUnanswered),
// reads ask the node after the other replicas for opts.UnreachableCooldown;
// answered, whatever the answer, the node is forgotten.
func (p *unitPool) noteRead(node layout.NodeRef, err error) {
	if p.opts.UnreachableCooldown < 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if isUnanswered(err) {
		p.unreachable[node] = time.Now()
	} else {
		delete(p.unreachable, node)
	}
}

// reachableFirst reorders order, indices into replicas, so that the nodes a
// read found unreachable within opts.UnreachableCooldown come after the
// others, each group keeping its order. An older finding is dropped.
func (p *unitPool) reachableFirst(replicas []layout.NodeRef, order []int) []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	near := make([]int, 0, len(order))
	var far []int
	for _, i := range order {
		if at, ok := p.unreachable[replicas[i]]; ok && time.Since(at) < p.opts.UnreachableCooldown {
			far = append(far, i)
			continue
		}
		delete(p.unreachable, replicas[i])
		near = append(near, i)
	}
	return append(near, far...)
}

// noteWrite records how a Write of node ended: answered, whatever the answer,
// the node leaves the write cooldown. One unanswered changes nothing: only a
// chunk giving up on the node puts it there (gaveUp).
func (p *unitPool) noteWrite(node layout.NodeRef, err error) {
	if isUnanswered(err) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.cooling, node)
}

// gaveUp puts node in the write cooldown: a chunk gave up on it unanswered,
// after its retries and its retry window.
func (p *unitPool) gaveUp(node layout.NodeRef) {
	if p.opts.UnreachableCooldown < 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cooling[node] = time.Now()
}

// cooled is the first of replicas in the write cooldown, if any: a chunk gave
// up on it within opts.UnreachableCooldown. An older giving up is dropped.
func (p *unitPool) cooled(replicas []layout.NodeRef) (layout.NodeRef, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, node := range replicas {
		if at, ok := p.cooling[node]; ok && time.Since(at) < p.opts.UnreachableCooldown {
			return node, true
		}
		delete(p.cooling, node)
	}
	return layout.NodeRef{}, false
}

// Close closes every pooled connection; a later client call fails rather than
// dialing a connection nothing would close.
func (p *unitPool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for node, conn := range p.conns {
		_ = conn.Close()
		delete(p.conns, node)
	}
}

// nodeRefusal is a storage node's refusal err carries, if any: the
// storage.v1.Refusal detail of its status (storage-unit-design.md §5). The
// client acts on its reason, under whatever code it arrives; a status
// without one is classified by its code.
func nodeRefusal(err error) (*storagev1.Refusal, bool) {
	return rpcdetail.Of[*storagev1.Refusal](err)
}

// refusedFor reports whether err is a node's refusal for one of reasons.
func refusedFor(err error, reasons ...storagev1.RefusalReason) bool {
	r, ok := nodeRefusal(err)
	return ok && slices.Contains(reasons, r.GetReason())
}

// isWrongEpoch reports whether err is a node's WRONG_EPOCH refusal: the
// request's epoch is not the unit's.
func isWrongEpoch(err error) bool {
	return refusedFor(err, storagev1.RefusalReason_REFUSAL_REASON_WRONG_EPOCH)
}

// isCapacityExhausted reports whether err is a node's refusal for want of
// room: CAPACITY_EXHAUSTED (the unit is at its effective quota) or
// OUT_OF_SPACE (its disk filled). A bare ResourceExhausted is generic
// overload, not a full node: the decision rides on the reason, never on the
// code.
func isCapacityExhausted(err error) bool {
	return refusedFor(err,
		storagev1.RefusalReason_REFUSAL_REASON_CAPACITY_EXHAUSTED,
		storagev1.RefusalReason_REFUSAL_REASON_OUT_OF_SPACE)
}

// isNodeBusy reports whether err is a node turning a Read away at its cap on
// concurrent reads (NODE_BUSY). That copy cannot serve this read now; another
// may, so it is not retried on the same node.
func isNodeBusy(err error) bool {
	return refusedFor(err, storagev1.RefusalReason_REFUSAL_REASON_NODE_BUSY)
}

// isStaleReadTicket reports whether err is a node refusing a Read's ticket
// READ_TICKET_EXPIRED or READ_TICKET_INVALID: a ticket a fresh one from the
// layout may replace (a node's slow clock, a layout key rotation), so the copy
// re-tickets once (spec §9.2).
func isStaleReadTicket(err error) bool {
	return refusedFor(err,
		storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_EXPIRED,
		storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_INVALID)
}

// readDefect is the reason a node refused a fill's Read that no fresh ticket
// or other replica answers: READ_TICKET_MISSING, USER_MISMATCH or
// OUT_OF_RANGE, or any WRITE_CAPABILITY_* refusal; UNSPECIFIED for any other
// error. Each means the reader or the layout is wrong, not the replica
// (spec §9.2).
func readDefect(err error) storagev1.RefusalReason {
	r, ok := nodeRefusal(err)
	if !ok {
		return storagev1.RefusalReason_REFUSAL_REASON_UNSPECIFIED
	}
	switch reason := r.GetReason(); reason {
	case storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_MISSING,
		storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_USER_MISMATCH,
		storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_OUT_OF_RANGE,
		storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_MISSING,
		storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_INVALID,
		storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_EXPIRED,
		storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_USER_MISMATCH,
		storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_OUT_OF_RANGE:
		return reason
	}
	return storagev1.RefusalReason_REFUSAL_REASON_UNSPECIFIED
}

// isOverwrite reports whether err says the position already holds an entry
// (write-once): a node's OVERWRITE refusal.
func isOverwrite(err error) bool {
	return refusedFor(err, storagev1.RefusalReason_REFUSAL_REASON_OVERWRITE)
}

// permanentCapabilityRefusal is the reason a node refused a write's
// capability for good (MISSING, INVALID, USER_MISMATCH, OUT_OF_RANGE), or
// UNSPECIFIED; EXPIRED is not permanent: a re-token mints a fresh one.
func permanentCapabilityRefusal(err error) storagev1.RefusalReason {
	r, ok := nodeRefusal(err)
	if !ok {
		return storagev1.RefusalReason_REFUSAL_REASON_UNSPECIFIED
	}
	switch reason := r.GetReason(); reason {
	case storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_MISSING,
		storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_INVALID,
		storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_USER_MISMATCH,
		storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_OUT_OF_RANGE:
		return reason
	}
	return storagev1.RefusalReason_REFUSAL_REASON_UNSPECIFIED
}

// IsNodeFull reports whether err, anywhere in its chain, is a storage node's
// refusal for want of room: CAPACITY_EXHAUSTED (the node is at its quota,
// or at what its disk can still take) or OUT_OF_SPACE (its disk filled). An
// upload's error carries the node's refusal when that is why a chunk could not
// be committed, so a caller can tell a full cluster from a down or broken
// node. Every branch of an error that wraps several is searched.
func IsNodeFull(err error) bool {
	switch e := err.(type) {
	case nil:
		return false
	case interface{ GRPCStatus() *status.Status }:
		return isCapacityExhausted(err)
	case interface{ Unwrap() error }:
		return IsNodeFull(e.Unwrap())
	case interface{ Unwrap() []error }:
		for _, inner := range e.Unwrap() {
			if IsNodeFull(inner) {
				return true
			}
		}
	}
	return false
}

// isReconfigPending reports whether err is the layout's refusal while a
// reconfiguration seal wave is unresolved (SEALING; see 0g-storage-layout
// service checkReconfigPending): its Refusal names RECONFIG_PENDING, read
// through placement.RefusalOf, which survives the "placement: NextTokens: %w"
// wrapping. Nothing reads the message: a status saying "reconfiguration in
// progress" without the Refusal is no seal wave.
func isReconfigPending(err error) bool {
	r, ok := placement.RefusalOf(err)
	return ok && r.GetReason() == layoutv1.RefusalReason_REFUSAL_REASON_RECONFIG_PENDING
}

// retoken fetches one fresh position via next through retryControlPlane, like
// every other control-plane call: a transient failure (a layout restart) is
// retried within opts.ControlPlaneWait, and a seal wave's "reconfiguration in
// progress" FailedPrecondition is polled every opts.EpochWaitPoll within
// opts.EpochWaitTimeout. Any other error returns immediately. Only the re-token
// (a fresh position) is retried, never a data write, so it cannot replay bytes
// over a position the writer gave up on.
func retoken(ctx context.Context, next func(context.Context) (uint64, error), opts Options) (uint64, error) {
	var pos uint64
	err := retryControlPlane(ctx, opts, "re-token", isTransient, func(c context.Context) error {
		p, err := next(c)
		if err == nil {
			pos = p
		}
		return err
	})
	return pos, err
}

// rideThroughSealWave is the wait behind every control-plane call that met the
// layout's seal-wave refusal (pending, RECONFIG_PENDING):
// it polls call every opts.EpochWaitPoll until it succeeds, fails some other
// way, or opts.EpochWaitTimeout elapses — the same budget the WRONG_EPOCH
// ride-through (awaitEpochChange) uses. The gate's contract is that clients
// wait a seal wave out, so every control-plane call — SubmitUpload, the
// re-token NextTokens, CompleteUpload — reaches it through retryControlPlane.
func rideThroughSealWave(ctx context.Context, opts Options, desc string, call func(context.Context) error, pending error) error {
	deadline := time.Now().Add(opts.EpochWaitTimeout)
	err := pending
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			// Window exhausted: surface the last transient error decorated with
			// the wait budget, mirroring awaitEpochChange's timeout errors. The
			// %w chain preserves the gRPC status, so the wrapped error still
			// carries the refusal.
			return fmt.Errorf("transfer: %s: reconfiguration still pending after waiting %v: %w", desc, opts.EpochWaitTimeout, err)
		}
		timer := time.NewTimer(min(opts.EpochWaitPoll, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		err = call(ctx)
		if err == nil || !isReconfigPending(err) {
			return err
		}
	}
}

// sleepCtx pauses for d or until ctx is done, whichever comes first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// retryControlPlane runs call until it succeeds, fails with something that is not
// transient, or the wait budget expires.
//
// The control plane is a hard dependency for uploads by design — there is no way
// to reserve a position without it — so the contract here is retry-then-fail, not
// degrade. What this fixes is narrower: SubmitUpload had NO retry at all, the
// re-token NextTokens waited out only a seal wave, and CompleteUpload returned on
// a transport error while still holding unused attempts. A supervised layout
// restart takes a couple of seconds, so all three turned a brief blip into a
// failed upload that simply waiting would have completed.
//
// transient classifies the failures worth retrying. Callers pass isTransient,
// deliberately the same classifier the data plane uses (writeReplica,
// readOneReplica): a refusal, the node's or the layout's, by its retry, and a
// status without one by its code — Unavailable, DeadlineExceeded, Aborted and
// ResourceExhausted — or, for CompleteUpload, isCompleteTransient. A refusal
// the layout marks final — a limit the caller reached, a stream refusal, an
// account refusal — and any other code, InvalidArgument among them, are
// returned on the first try, because retrying would only delay an answer the
// caller needs now. The seal wave's refusal (RECONFIG_PENDING) is ridden
// through on the epoch-wait budget (rideThroughSealWave), exactly as a
// re-token is; a stripe down's, within the wait budget.
func retryControlPlane(ctx context.Context, opts Options, desc string, transient func(error) bool, call func(context.Context) error) error {
	err := call(ctx)
	if err == nil || opts.ControlPlaneWait < 0 {
		return err
	}
	if isReconfigPending(err) {
		return rideThroughSealWave(ctx, opts, desc, call, err)
	}
	if !transient(err) {
		return err
	}

	deadline := time.Now().Add(opts.ControlPlaneWait)
	backoff := opts.ControlPlaneBackoff
	// Cap each pause at ControlPlaneMaxBackoff, so a recovered layout is found
	// soon, and at a quarter of the budget, so a small budget still gets several
	// attempts rather than one long sleep.
	maxBackoff := min(opts.ControlPlaneMaxBackoff, opts.ControlPlaneWait/4)
	attempts := 1

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("transfer: %s: still unavailable after %v (%d attempts): %w",
				desc, opts.ControlPlaneWait, attempts, err)
		}
		wait := min(backoff, remaining)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff = min(2*backoff, maxBackoff)

		attempts++
		err = call(ctx)
		if err == nil {
			return nil
		}
		if isReconfigPending(err) {
			return rideThroughSealWave(ctx, opts, desc, call, err)
		}
		if !transient(err) {
			return err
		}
	}
}

// isCompleteTransient is isTransient for CompleteUpload, with every
// ResourceExhausted permanent. The layout never answers CompleteUpload with one
// itself: it is gRPC refusing a positions list above the server's receive
// limit, and the same list is refused the same way on every retry — which would
// only spend the wait budget after every chunk was written.
func isCompleteTransient(err error) bool {
	return status.Code(err) != codes.ResourceExhausted && isTransient(err)
}

// isTransient reports whether an RPC error is worth retrying as it is.
//
// A refusal is when its retry is set, under whatever code it arrives. A
// node's: its word that the same request may succeed later unchanged
// (NODE_BUSY alone); a full node frees no space on a retry, so the writer
// fails the replica fast and the chunk is re-tokened to a fresh position
// instead (see writeReplica), and a wrong epoch or a refused capability needs
// another request. The layout's (placement.RefusalOf): a seal wave or a
// stripe down clears with no one acting; a limit the caller reached, a
// stream refusal or an account refusal (a verdict's stop among them) meets
// the same refusal until someone acts or its stop lifts, whatever its code. A status without a refusal is by its code:
// Unavailable, DeadlineExceeded and Aborted are, and so is a
// ResourceExhausted — generic overload a short backoff can outlast.
func isTransient(err error) bool {
	if r, ok := nodeRefusal(err); ok {
		return r.GetRetry()
	}
	if r, ok := placement.RefusalOf(err); ok {
		return r.GetRetry()
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Aborted, codes.ResourceExhausted:
		return true
	}
	return false
}

// isUnanswered reports whether a call failed with no answer from the node:
// Unavailable, no connection to it (a dial refused or timed out, a
// connection found dead), or DeadlineExceeded, none within the call's
// deadline.
func isUnanswered(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded:
		return true
	}
	return false
}

// awaitEpochChange blocks until the resolver reports an epoch different from
// staleEpoch — the epoch the just-failed chain attempt used — or the wait
// budget (opts.EpochWaitTimeout) expires. It is the shared epoch-wait step
// behind both chainWrite's and chainRead's WRONG_EPOCH restart.
//
// During a reconfiguration seal wave a node is sealed to the new epoch before
// the control plane publishes the matching layout, so a write/read that hits
// an already-sealed node sees WRONG_EPOCH while a refresh still resolves the
// stale epoch. Retrying once at that stale epoch loses the race against the
// wave; instead the caller polls the resolver until the new layout lands.
//
// Each poll calls Refresh then Resolve. A resolved epoch != staleEpoch returns
// nil, whereupon the caller's outer loop re-resolves and restarts the chain at
// the new epoch. Epochs only ever move up, so any change is a real advance and
// progress is guaranteed; a livelock shows up as an unchanged epoch and is
// bounded by opts.EpochWaitTimeout. Because staleEpoch is the epoch of the most
// recent failed attempt, several back-to-back reconfigurations are ridden
// through, each within a fresh wait budget.
//
// Refresh/Resolve errors are treated as transient within the same budget (the
// control plane may be briefly busy mid-reconfig): the wait keeps polling and
// surfaces the last such error only if the deadline expires with the epoch
// still stale. A canceled or expired ctx is honored immediately. On timeout
// with no underlying error it returns an error naming pos, the stuck epoch, and
// the timeout.
func awaitEpochChange(ctx context.Context, res Resolver, pos, staleEpoch uint64, opts Options) error {
	deadline := time.Now().Add(opts.EpochWaitTimeout)
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		if rerr := res.Refresh(ctx); rerr != nil {
			lastErr = rerr
		} else if epoch, _, rerr := res.Resolve(ctx, pos); rerr != nil {
			lastErr = rerr
		} else if epoch != staleEpoch {
			return nil // layout advanced; the caller re-resolves and restarts
		} else {
			lastErr = nil
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastErr != nil {
				return fmt.Errorf("transfer: chunk at pos %d: epoch %d unchanged after waiting %v: %w", pos, staleEpoch, opts.EpochWaitTimeout, lastErr)
			}
			return fmt.Errorf("transfer: chunk at pos %d: epoch %d unchanged after waiting %v for the layout to advance", pos, staleEpoch, opts.EpochWaitTimeout)
		}

		wait := opts.EpochWaitPoll
		if wait > remaining {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// ErrNotCommitted reports that a chunk was not durably committed because the
// named replica did not acknowledge the write. A chain write succeeds only when
// the tail acks, so this names the first replica in chain order that failed.
// Cause is why: the replica's last error (a node's refusal, or the transient
// error its retries ended on), the overwrite refusal of a spent position, or
// the error dialing it.
type ErrNotCommitted struct {
	Pos     uint64
	Replica string
	Cause   error
}

func (e ErrNotCommitted) Error() string {
	if e.Cause == nil {
		return fmt.Sprintf("transfer: chunk at pos %d not committed: replica %s did not ack", e.Pos, e.Replica)
	}
	return fmt.Sprintf("transfer: chunk at pos %d not committed: replica %s did not ack: %v", e.Pos, e.Replica, e.Cause)
}

// Unwrap returns Cause, so errors.As and status.Code reach the replica's error
// through the ErrNotCommitted.
func (e ErrNotCommitted) Unwrap() error { return e.Cause }
