package sdk

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvrecord"
)

// commit builds a record on s, sends it and waits for its outcome,
// re-running or re-sending it under K8 within MaxResends: at most
// 1 + MaxResends records in all. A conflict, stored or at the node's
// pre-check, calls build again, so a transaction re-runs from new reads at
// a new snapshot: the same writes under a newer snapshot would overwrite
// the conflicting write. A hole (see fate) re-sends the same record with a
// new nonce. Every other outcome is final. isDrop marks a DROP record. A
// wait that ends without an outcome answers the position with KindPending
// and ctx's or the node's error: nothing is re-sent or deleted, since only
// the node knows the record's fate. A spent budget is refused with the
// last record's kind and position (0 for a pre-check conflict).
func (c *Client) commit(ctx context.Context, s Stream, build func() (kvrecord.Record, error), isDrop bool) (Result, error) {
	r, err := build()
	if err != nil {
		return Result{}, err
	}
	for budget := c.maxResends; ; budget-- {
		b, err := kvrecord.Encode(r)
		if err != nil {
			return Result{}, err
		}
		p, verdict, conflict, err := c.send(ctx, s.Owner, b)
		switch {
		case err != nil:
			return Result{}, err
		case verdict != nil:
			return Result{}, verdict
		}
		res, last, hole := Result{}, KindConflict, false
		if !conflict {
			o, h, err := c.fate(ctx, s, p, isDrop)
			if err != nil {
				return Result{Position: p, Outcome: Outcome{Kind: KindPending}}, fmt.Errorf("kv: the outcome at %d: %w", p, err)
			}
			res, last, hole = Result{Position: p, Outcome: o}, o.Kind, h
		}
		switch {
		case last == KindCommitted:
			return res, nil
		case last != KindConflict && !hole:
			return res, &Refused{Kind: last, Reason: res.Outcome.Reason, EntryIndex: res.Outcome.EntryIndex}
		case budget == 0:
			return res, &Refused{Kind: last}
		case hole:
			r.Nonce = newNonce()
		default:
			if r, err = build(); err != nil {
				return Result{}, err
			}
		}
	}
}

// fate waits for the outcome of the record at p and reads a none under K8.
// A none decides nothing until the node's Stream answers at an applied
// position above p, since a lagging node shows a dropped stream existing:
// until then fate asks the outcome again every OutcomePoll, as it does
// while Stream finds the owner halted or unserved or the node busy, and any
// other Stream error ends it. Above p, the stream existing, created below p, is a hole:
// the record's upload was released or deleted. Every other none is final:
// the stream missing or hidden from the caller, or created above p. For a
// DROP (isDrop) a stream created above p means the DROP has committed, so
// fate answers that; a missing one does only when the owner's Status
// answers the caller (see ownerSeen), and is otherwise a none.
func (c *Client) fate(ctx context.Context, s Stream, p uint64, isDrop bool) (o Outcome, hole bool, err error) {
	for {
		if o, err = c.wait(ctx, s, p); err != nil || o.Kind != KindNone {
			return o, false, err
		}
		info, err := c.Info(ctx, s)
		if ctx.Err() != nil {
			return Outcome{}, false, ctx.Err()
		}
		if err != nil && !ownerWaits(err) {
			return Outcome{}, false, err
		}
		if err == nil && info.Applied > p {
			hole := info.Exists && info.CreatedAt < p
			if !isDrop || hole {
				return o, hole, nil
			}
			if !info.Exists {
				if seen, err := c.ownerSeen(ctx, s.Owner); err != nil || !seen {
					return o, false, err
				}
			}
			return Outcome{Kind: KindCommitted, Applied: info.Applied}, false, nil
		}
		if err := c.pause(ctx); err != nil {
			return Outcome{}, false, err
		}
	}
}

// ownerSeen reports whether the owner's Status answers the caller, asking
// again every OutcomePoll while the owner waits (see ownerWaits). A
// PermissionDenied is false: a caller Status refuses sees every stream
// missing, so a missing stream says nothing of its DROP. Any other error
// ends it.
func (c *Client) ownerSeen(ctx context.Context, owner AccountID) (bool, error) {
	for {
		_, err := c.Status(ctx, owner)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		switch {
		case err == nil:
			return true, nil
		case status.Code(err) == codes.PermissionDenied:
			return false, nil
		case !ownerWaits(err):
			return false, err
		}
		if err := c.pause(ctx); err != nil {
			return false, err
		}
	}
}

// pause waits OutcomePoll, or until ctx ends.
func (c *Client) pause(ctx context.Context) error {
	t := time.NewTimer(c.outcomePoll)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// wait asks the node for the outcome of the record at position naming s,
// at once and then every OutcomePoll, until the node answers a kind other
// than pending. Only that answer or ctx ends it: there is no timeout, and
// nothing else is read. A halted or unserved owner, or a busy node, keeps
// the wait (see ownerWaits); any other node error ends it, as does an
// unfollowed answer, with ErrUnfollowed: no fate, only the node's say that
// it does not hold the owner (no follow, or no grant of its account).
func (c *Client) wait(ctx context.Context, s Stream, position uint64) (Outcome, error) {
	for {
		o, err := c.Outcome(ctx, s, position)
		if ctx.Err() != nil {
			return Outcome{}, ctx.Err()
		}
		if err != nil && !ownerWaits(err) {
			return Outcome{}, err
		}
		if err == nil && o.Kind == KindUnfollowed {
			return Outcome{}, ErrUnfollowed
		}
		if err == nil && o.Kind != KindPending {
			return o, nil
		}
		if err := c.pause(ctx); err != nil {
			return Outcome{}, err
		}
	}
}

// ownerWaits is an Outcome or Stream error that says nothing about a
// record's fate, so a wait asks again after OutcomePoll: the owner halted
// (FailedPrecondition), which waits for storage's repair or the operator;
// the owner unserved, the node restarting or out of reach (Unavailable); or
// the node too busy to read, which asks the caller to retry
// (ResourceExhausted).
func ownerWaits(err error) bool {
	switch status.Code(err) {
	case codes.FailedPrecondition, codes.Unavailable, codes.ResourceExhausted:
		return true
	}
	return false
}
