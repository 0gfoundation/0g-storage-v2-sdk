package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// errWrongEpochRestart is an internal sentinel signalling that a unit reported a
// stale epoch mid-chain; chainWrite catches it, waits (via awaitEpochChange) for
// the resolver's epoch to advance, and restarts the chain from the head. It
// never escapes chainWrite.
var errWrongEpochRestart = errors.New("transfer: wrong epoch, restart chain")

// chainWrite replicates payload to pos's replicas in Corfu chain order
// (head→tail), sequentially. The write is committed if and only if the tail
// acknowledges it.
//
// Per replica it attempts Write with a per-RPC deadline (p.rpcTimeout),
// retrying transient errors after a backoff (see writeReplica) for at least
// p.opts.RetriesPerReplica retries and p.opts.RetryWindow. An OVERWRITE
// refusal is resolved by reading the entry back and classifying it (see
// readBackKind): identical bytes are treated as already written; a fence (HOLE)
// makes the position unusable but is not an error the upload dies on — it
// re-tokens; foreign DATA is corruption.
//
// If any unit reports a stale epoch, the client waits for the control plane to
// publish the new layout — polling the resolver up to p.opts.EpochWaitTimeout
// (see awaitEpochChange) — and
// restarts the whole chain from the head at the advanced epoch; every observed
// epoch advance earns a fresh restart, so a multi-step reconfiguration is
// ridden through, whereas an epoch that never advances fails once the wait
// budget is exhausted. If a replica cannot be made to ack, ErrNotCommitted
// names it.
func chainWrite(ctx context.Context, p *fileOp, res Resolver, pos uint64, payload []byte) error {
	return chainWriteUntil(ctx, p, res, pos, payload, retryUntil(p.opts))
}

// retryUntil is when a retry window opened now closes: the zero time when
// opts has no window.
func retryUntil(opts Options) time.Time {
	if opts.RetryWindow < 0 {
		return time.Time{}
	}
	return time.Now().Add(opts.RetryWindow)
}

// chainWriteUntil is chainWrite within a chunk's retry window, which closes at
// until.
func chainWriteUntil(ctx context.Context, p *fileOp, res Resolver, pos uint64, payload []byte, until time.Time) error {
	for {
		epoch, replicas, err := res.Resolve(ctx, pos)
		if err != nil {
			return fmt.Errorf("transfer: resolve pos %d: %w", pos, err)
		}

		err = writeChain(ctx, p, epoch, replicas, pos, payload, until)
		if err == nil {
			return nil // tail acked ⇒ committed
		}
		if !errors.Is(err, errWrongEpochRestart) {
			return err
		}

		// A unit was sealed to a newer epoch than the one we resolved: a
		// reconfiguration is underway. Wait for the control plane to publish the
		// new layout, then restart the chain from the head at the advanced
		// epoch. Bounded by p.opts.EpochWaitTimeout.
		if werr := awaitEpochChange(ctx, res, pos, epoch, p.opts); werr != nil {
			return werr
		}
	}
}

// writeChain writes to every replica in order, stopping at the first failure.
// It returns errWrongEpochRestart if a unit reports a stale epoch.
func writeChain(ctx context.Context, p *fileOp, epoch uint64, replicas []layout.NodeRef, pos uint64, payload []byte, until time.Time) error {
	for _, node := range replicas {
		if err := writeReplica(ctx, p, epoch, node, pos, payload, until); err != nil {
			return err
		}
	}
	return nil
}

// writeReplica writes payload to a single replica, retrying transient errors
// after a pause of p.opts.RetryBackoff, doubling up to p.opts.RetryMaxBackoff.
// It gives up once it has made p.opts.RetriesPerReplica retries and the
// chunk's retry window has closed at until: a node that refuses connections
// while its supervisor restarts it is waited out, and one that times out still
// gets its retries. Non-transient errors (e.g. Internal, InvalidArgument) and a
// canceled/expired ctx fail fast, with no pause. Return values:
//   - nil: the replica holds our bytes (freshly written or already present).
//   - errWrongEpochRestart: the unit reported a stale epoch.
//   - a hard error: ctx canceled/expired (wrapped), FOREIGN data at the
//     position (corruption: it was issued twice), or the node refused the
//     upload's write capability for good (missing, invalid, another user's or
//     another range's), naming the reason.
//   - ErrNotCommitted: the replica never acked within the retry budget —
//     unanswered, it then joins the write cooldown — or returned a
//     non-transient error — including a node's refusal without
//     retry: a full node (CAPACITY_EXHAUSTED or OUT_OF_SPACE, never retried
//     per-replica) or an expired write capability (a re-token mints a fresh
//     one) — or the position turned out to be FENCED, which leaves it spent
//     rather than the upload broken. Its
//     Cause is the dial error, the node's last error, or the overwrite
//     refusal of the spent position.
func writeReplica(ctx context.Context, p *fileOp, epoch uint64, node layout.NodeRef, pos uint64, payload []byte, until time.Time) error {
	endpoint := node.Endpoint
	cli, err := p.client(node)
	if err != nil {
		return ErrNotCommitted{Pos: pos, Replica: endpoint, Cause: err}
	}

	var lastErr error
	backoff := p.opts.RetryBackoff
	for attempt := 0; attempt <= p.opts.RetriesPerReplica || time.Now().Before(until); attempt++ {
		if attempt > 0 {
			if err := sleepCtx(ctx, min(backoff, p.opts.RetryMaxBackoff)); err != nil {
				return fmt.Errorf("transfer: chunk at pos %d on replica %s: %w", pos, endpoint, err)
			}
			backoff = min(2*backoff, p.opts.RetryMaxBackoff)
		}
		callCtx, cancel := context.WithTimeout(ctx, p.rpcTimeout(int64(len(payload))))
		_, werr := cli.Write(callCtx, &storagev1.WriteRequest{Epoch: epoch, Position: pos, Payload: payload, Capability: p.capability(pos)})
		cancel()
		if ctx.Err() == nil {
			p.noteWrite(node, werr)
		}

		switch {
		case werr == nil:
			return nil
		case isWrongEpoch(werr):
			return errWrongEpochRestart
		case isOverwrite(werr):
			// The position already holds an entry. What kind decides everything.
			kind, rerr := readBack(ctx, cli, epoch, pos, payload, p.capability(pos), p.rpcTimeout(int64(len(payload))))
			if rerr != nil {
				lastErr = fmt.Errorf("position already written; reading it back: %w", rerr)
				continue // could not verify; treat as transient and retry
			}
			switch kind {
			case readBackOurs:
				return nil // already holds exactly our bytes
			case readBackFenced:
				// Fenced, not corrupt. Take the same re-token path a capacity
				// rejection takes: this position is spent, another will do.
				// Failing here instead left an upload unable to ever get past a
				// fenced reservation (#268).
				return ErrNotCommitted{Pos: pos, Replica: endpoint, Cause: fmt.Errorf("position is fenced: %w", werr)}
			case readBackForeign:
				// Foreign DATA: the layout issued this position to this
				// upload alone, and a secure node writes only under its
				// capability, so it was issued twice. A re-token would hide
				// that; fail loudly instead.
				return fmt.Errorf("transfer: chunk at pos %d on replica %s: overwrite with different bytes (corruption, not retryable): %w", pos, endpoint, werr)
			}
		case permanentCapabilityRefusal(werr) != storagev1.RefusalReason_REFUSAL_REASON_UNSPECIFIED:
			// The upload's capability cannot write here, and no retry or
			// re-token changes that (an expired one, re-tokened below, can).
			return fmt.Errorf("transfer: chunk at pos %d on replica %s: write capability refused (%s): %w",
				pos, endpoint, permanentCapabilityRefusal(werr), werr)
		default:
			if ctx.Err() != nil {
				// The caller's context is done; propagate instead of retrying.
				return fmt.Errorf("transfer: chunk at pos %d on replica %s: %w", pos, endpoint, ctx.Err())
			}
			if !isTransient(werr) {
				// Non-retryable error: a permanent code (e.g. Internal,
				// InvalidArgument), or a node's refusal without retry, such as
				// a full node's — it frees no space on retry. Fail fast
				// instead of burning the budget; ErrNotCommitted sends the
				// caller down uploadChunk's re-token path (a fresh position on
				// a stripe with headroom).
				return ErrNotCommitted{Pos: pos, Replica: endpoint, Cause: werr}
			}
			// Transient error: retry, keeping it in case it is the last.
			lastErr = werr
		}
	}
	// Given up on, after its retries and the chunk's window: unanswered, the
	// replica joins the write cooldown, and the chunks after this one whose
	// chains hold it re-token at once instead of waiting it out each.
	if isUnanswered(lastErr) {
		p.gaveUp(node)
	}
	return ErrNotCommitted{Pos: pos, Replica: endpoint, Cause: lastErr}
}

// readBackKind classifies what a replica already holds at a position whose write
// was refused. The distinction is the whole point: only one of the three is a
// durability problem.
type readBackKind int

const (
	// readBackOurs: DATA, byte-identical to what we are writing. The write
	// already happened — an earlier attempt of ours, or a resume of an upload
	// that got this far. Nothing left to do.
	readBackOurs readBackKind = iota
	// readBackFenced: a HOLE, or an unexpectedly EMPTY entry. The position was
	// released and re-fenced by the layout. Nothing is stored there
	// and write-once means nothing ever can be, but nobody wrote conflicting
	// data either: the position is spent, not the upload.
	readBackFenced
	// readBackForeign: DATA that is not ours. The layout issues a position to
	// one upload only and a secure node writes only under its capability, so
	// the position was issued twice: corruption, which must stay loud.
	readBackForeign
)

// readBack reads the entry a refused write collided with and classifies it.
// The Read carries capability, the write capability covering pos (none from
// an insecure layout): a secure node admits a writer's read of its own range.
func readBack(ctx context.Context, cli storagev1.StorageUnitClient, epoch, pos uint64, payload, capability []byte, timeout time.Duration) (readBackKind, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := cli.Read(callCtx, &storagev1.ReadRequest{Epoch: epoch, Position: pos, Ticket: capability})
	if err != nil {
		return readBackForeign, err
	}
	if resp.GetState() != storagev1.EntryState_ENTRY_STATE_DATA {
		// HOLE, or EMPTY — the latter means the entry was trimmed between our
		// write and this read, which leaves the position just as unusable.
		return readBackFenced, nil
	}
	if bytes.Equal(resp.GetPayload(), payload) {
		return readBackOurs, nil
	}
	return readBackForeign, nil
}
