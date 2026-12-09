package transfer

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// ErrMissingChunk reports that no replica served the chunk at pos and the
// commit point (the tail replica) holds no data there. Positions come from a
// manifest, which only ever records positions that were successfully committed
// (chainWrite only reports success once the tail acks), so an EMPTY or HOLE
// state at the tail means the chunk is lost, not merely unavailable. Tail and
// State name the tail and what it answered.
type ErrMissingChunk struct {
	Pos   uint64
	Tail  string
	State string
}

func (e ErrMissingChunk) Error() string {
	return fmt.Sprintf("transfer: chunk at pos %d missing: commit point (tail %s) holds no data (%s)", e.Pos, e.Tail, e.State)
}

// leafMismatch is the outcome recorded for a replica whose DATA failed the
// chunk's check: it is treated exactly like an unreachable replica.
const leafMismatch = "bytes do not match the chunk's leaf hash"

// replicaAttempt is one replica chainRead tried and what it answered: err is
// the RPC's failure, nil for an answer (EMPTY, HOLE, bytes failing verify).
type replicaAttempt struct {
	endpoint, outcome string
	err               error
}

// failed is the attempt of a replica whose RPC failed with err.
func failed(endpoint string, err error) replicaAttempt {
	return replicaAttempt{endpoint, err.Error(), err}
}

// replicasExhausted is chainRead's failure when every replica of the chain was
// tried and none served the chunk: tried lists them in the order tried.
type replicasExhausted struct {
	pos   uint64
	tried []replicaAttempt
}

func (e *replicasExhausted) Error() string {
	parts := make([]string, len(e.tried))
	for i, a := range e.tried {
		parts[i] = a.endpoint + ": " + a.outcome
	}
	return fmt.Sprintf("transfer: chunk at pos %d: no replica served it: %s", e.pos, strings.Join(parts, "; "))
}

// busy reports whether a replica may yet serve the chunk: one answered
// NODE_BUSY, and every other one too or failed transiently, none with an
// answer (EMPTY, HOLE, bytes failing verify) or a permanent error.
func (e *replicasExhausted) busy() bool {
	busy := false
	for _, a := range e.tried {
		switch {
		case isNodeBusy(a.err):
			busy = true
		case a.err == nil || !isTransient(a.err):
			return false
		}
	}
	return busy
}

// onlyBusy reports whether a read failed only for copies too busy to serve it
// (replicasExhausted.busy), or for the one copy it may read being busy.
func onlyBusy(err error) bool {
	var ex *replicasExhausted
	if errors.As(err, &ex) {
		return ex.busy()
	}
	return isNodeBusy(err)
}

// errReadWrongEpochRestart is an internal sentinel mirroring
// errWrongEpochRestart in writer.go: it signals that a replica reported a stale
// epoch. chainRead catches it, waits (via awaitEpochChange) for the resolver's
// epoch to advance, and restarts the whole read against the advanced chain. It
// never escapes chainRead.
var errReadWrongEpochRestart = errors.New("transfer: wrong epoch, restart read")

// chainRead reads the chunk committed at pos, checked by verify against what
// it must hold (its leaf hash). It resolves pos to an epoch and an ordered
// (head→tail) replica set. Any replica's bytes passing verify are as good as
// the tail's, so the read starts at placement.FirstReplica(pos), which spreads
// a file's reads over the chain, then asks the others in random order (see
// readVerified); with p.opts.ReadReplica set it reads that provider's copy
// alone (see readPinned). A stale epoch from a replica makes the client wait
// for the control plane to publish the new layout — polling the resolver up
// to p.opts.EpochWaitTimeout (see awaitEpochChange) — and restart the whole
// read against the advanced epoch, mirroring chainWrite's handling of a stale
// epoch mid-chain.
//
// Every replica is asked once before any is asked again: one whose Read failed
// transiently (failedTransiently) gets another turn after every other
// replica's, up to p.opts.RetriesPerReplica more. And a read that only busy
// replicas kept from the chunk — each one busy or unreachable, at least one
// busy (onlyBusy) — is tried again after a pause of p.opts.RetryBackoff,
// doubling up to p.opts.RetryMaxBackoff, for p.opts.RetriesPerReplica retries
// and until the chunk's retry window (p.opts.RetryWindow) closes, as
// writeReplica waits out a replica: a briefly saturated chain does not fail a
// download. Each Read is given time for n bytes, the chunk's length (see
// rpcTimeout).
func chainRead(ctx context.Context, p *fileOp, res Resolver, pos uint64, n int64, verify func([]byte) bool) ([]byte, error) {
	until := retryUntil(p.opts)
	pause := p.opts.RetryBackoff
	for retries := 0; ; {
		epoch, replicas, err := res.Resolve(ctx, pos)
		if err != nil {
			return nil, fmt.Errorf("transfer: resolve pos %d: %w", pos, err)
		}
		if len(replicas) == 0 {
			return nil, fmt.Errorf("transfer: resolve pos %d: no replicas", pos)
		}

		payload, err := readChainOnce(ctx, p, epoch, replicas, pos, n, verify)
		switch {
		case err == nil:
			return payload, nil
		case errors.Is(err, errReadWrongEpochRestart):
			// A replica was sealed to a newer epoch than the one we resolved:
			// a reconfiguration is underway. Wait for the control plane to
			// publish the new layout, then restart the read against the
			// advanced epoch. Bounded by p.opts.EpochWaitTimeout.
			if werr := awaitEpochChange(ctx, res, pos, epoch, p.opts); werr != nil {
				return nil, werr
			}
		case onlyBusy(err) && (retries < p.opts.RetriesPerReplica || time.Now().Before(until)):
			// Every copy that could serve it is serving its maximum of reads:
			// one is free in a moment.
			if serr := sleepCtx(ctx, min(pause, p.opts.RetryMaxBackoff)); serr != nil {
				return nil, fmt.Errorf("transfer: chunk at pos %d: %w (%w)", pos, serr, err)
			}
			pause = min(2*pause, p.opts.RetryMaxBackoff)
			retries++
		default:
			return nil, err
		}
	}
}

// readChainOnce performs a single read attempt (no epoch-refresh retry)
// against an already-resolved chain. It returns errReadWrongEpochRestart
// (wrapped) when a replica's stale epoch restarts the read.
func readChainOnce(ctx context.Context, p *fileOp, epoch uint64, replicas []layout.NodeRef, pos uint64, n int64, verify func([]byte) bool) ([]byte, error) {
	if id := p.opts.ReadReplica; id != 0 {
		return readPinned(ctx, p, epoch, replicas, pos, n, verify, id)
	}
	return readVerified(ctx, p, epoch, replicas, pos, n, verify)
}

// turn is a replica's turn in a read: its index in the chain, and which of
// its tries it is.
type turn struct{ replica, try int }

// firstTurns is the first turn of each replica of order, in order.
func firstTurns(order []int) []turn {
	turns := make([]turn, len(order))
	for i, r := range order {
		turns[i] = turn{r, 1}
	}
	return turns
}

// readVerified reads pos from the first replica that serves bytes passing
// verify: placement.FirstReplica(pos), then the others in random order, so the reads a
// busy or failed replica turns away spread over the chain rather than all
// landing on the tail; a node the Client's reads could not reach lately is
// asked last (reachableFirst). verify checks a payload against what the chunk
// must hold (its leaf hash).
//
// A replica that is unreachable, busy, EMPTY or HOLE, or serving bytes failing
// verify is passed over; bytes failing it are not asked for again, since the
// same replica would serve the same bytes. Every replica is asked once before
// any is asked again: one whose Read failed transiently (failedTransiently)
// gets another turn after every other replica's, up to RetriesPerReplica
// more, so a replica that cannot answer now holds up none of the others. A
// stale epoch from any but the replica asked first restarts the read
// (errReadWrongEpochRestart). The first may be sealed ahead of the published
// epoch while the others still serve it, so its stale epoch restarts the read
// only when no other replica serves it. With none serving it, the error is
// ErrMissingChunk if the tail holds no data, else one naming each replica
// tried.
func readVerified(ctx context.Context, p *fileOp, epoch uint64, replicas []layout.NodeRef, pos uint64, n int64, verify func([]byte) bool) ([]byte, error) {
	last := len(replicas) - 1
	start := placement.FirstReplica(pos, len(replicas))
	order := []int{start}
	for _, i := range rand.Perm(last) {
		if i >= start {
			i++
		}
		order = append(order, i)
	}
	order = p.reachableFirst(replicas, order)
	// The replica asked first, the only one whose stale epoch waits.
	first := order[0]

	var tried []replicaAttempt
	var lost error
	ahead := false
	for turns := firstTurns(order); len(turns) > 0; {
		t := turns[0]
		turns = turns[1:]
		node := replicas[t.replica]
		payload, state, err := readAttempt(ctx, p, epoch, node, pos, n)
		switch {
		case errors.Is(err, errReadWrongEpochRestart) && t.replica != first:
			return nil, err
		case errors.Is(err, errReadWrongEpochRestart):
			ahead = true
		case err != nil && failedTransiently(err) && t.try <= p.opts.RetriesPerReplica:
			turns = append(turns, turn{t.replica, t.try + 1})
		case err != nil:
			tried = append(tried, failed(node.Endpoint, err))
		case state != storagev1.EntryState_ENTRY_STATE_DATA:
			if t.replica == last {
				lost = ErrMissingChunk{Pos: pos, Tail: node.Endpoint, State: state.String()}
			}
			tried = append(tried, replicaAttempt{node.Endpoint, state.String(), nil})
		case !verify(payload):
			tried = append(tried, replicaAttempt{node.Endpoint, leafMismatch, nil})
		default:
			return payload, nil
		}
	}
	switch {
	case ahead:
		return nil, errReadWrongEpochRestart
	case lost != nil:
		return nil, lost
	}
	return nil, &replicasExhausted{pos: pos, tried: tried}
}

// readPinned reads pos from provider id's copy alone (Options.ReadReplica).
// Anything but DATA passing verify is that copy's failure; no other replica
// is asked. A stale epoch still restarts the read, as chainRead's other paths
// do, and a busy copy is waited for as chainRead waits for busy replicas.
func readPinned(ctx context.Context, p *fileOp, epoch uint64, replicas []layout.NodeRef, pos uint64, n int64, verify func([]byte) bool, id uint64) ([]byte, error) {
	i := slices.IndexFunc(replicas, func(node layout.NodeRef) bool { return node.ProviderID == id })
	if i < 0 {
		return nil, fmt.Errorf("transfer: pos %d: provider %d holds no copy", pos, id)
	}
	payload, state, err := readOneReplica(ctx, p, epoch, replicas[i], pos, n)
	switch {
	case err != nil:
		return nil, err
	case state != storagev1.EntryState_ENTRY_STATE_DATA:
		return nil, fmt.Errorf("transfer: pos %d on provider %d (%s): %s", pos, id, replicas[i].Endpoint, state)
	case !verify(payload):
		return nil, fmt.Errorf("transfer: pos %d on provider %d (%s): %s", pos, id, replicas[i].Endpoint, leafMismatch)
	}
	return payload, nil
}

// readOneReplica reads pos from a single replica, retrying a Read that failed
// transiently (failedTransiently) up to p.opts.RetriesPerReplica times (same
// budget and shape as writeReplica in writer.go): a read of that copy alone,
// a pinned one's or an upload's probe of its reservation. Its results are
// readAttempt's.
func readOneReplica(ctx context.Context, p *fileOp, epoch uint64, node layout.NodeRef, pos uint64, n int64) ([]byte, storagev1.EntryState, error) {
	payload, state, err := readAttempt(ctx, p, epoch, node, pos, n)
	for retries := 0; err != nil && failedTransiently(err) && retries < p.opts.RetriesPerReplica; retries++ {
		payload, state, err = readAttempt(ctx, p, epoch, node, pos, n)
	}
	return payload, state, err
}

// readAttempt is one Read of pos from a single replica, given time for n
// bytes.
//
// Return contract:
//   - state == ENTRY_STATE_DATA: payload is valid, err is nil.
//   - state == ENTRY_STATE_EMPTY or ENTRY_STATE_HOLE: err is nil, payload is
//     nil; the replica is reachable but holds no data at pos.
//   - err is errReadWrongEpochRestart: the replica reported a stale epoch.
//   - err is the node's NODE_BUSY refusal (isNodeBusy): it is serving its
//     maximum of reads.
//   - any other non-nil err: the replica could not serve the read (no
//     answer, a refusal or an error, failedTransiently or not), or the
//     caller's context is done.
func readAttempt(ctx context.Context, p *fileOp, epoch uint64, node layout.NodeRef, pos uint64, n int64) ([]byte, storagev1.EntryState, error) {
	cli, err := p.client(node)
	if err != nil {
		return nil, storagev1.EntryState_ENTRY_STATE_UNSPECIFIED, err
	}
	callCtx, cancel := context.WithTimeout(ctx, p.rpcTimeout(n))
	defer cancel()
	resp, err := cli.Read(callCtx, &storagev1.ReadRequest{Epoch: epoch, Position: pos})
	if ctx.Err() == nil {
		p.noteRead(node, err)
	}
	switch {
	case err == nil:
		return resp.GetPayload(), resp.GetState(), nil
	case isWrongEpoch(err):
		return nil, storagev1.EntryState_ENTRY_STATE_UNSPECIFIED, errReadWrongEpochRestart
	case ctx.Err() != nil:
		// The caller's context is done: no replica will serve it.
		return nil, storagev1.EntryState_ENTRY_STATE_UNSPECIFIED,
			fmt.Errorf("transfer: chunk at pos %d on replica %s: %w", pos, node.Endpoint, ctx.Err())
	}
	return nil, storagev1.EntryState_ENTRY_STATE_UNSPECIFIED, err
}

// failedTransiently reports whether a Read that failed with err gets another
// try of its replica: a transient failure (isTransient) but NODE_BUSY, whose
// read another copy serves now rather than this one later.
func failedTransiently(err error) bool {
	return isTransient(err) && !isNodeBusy(err)
}
