package transfer

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// reticketBefore is how long before a held ticket's expires_at the copy asks
// for a fresh one (spec §9.2: "a minute before"). Fixed by the spec, not a
// knob.
const reticketBefore = time.Minute

// copyTickets is one copy's node read tickets (spec §9.2): the ones its
// lookup answered, then the ones GetReadTickets answers, merged by StartPos.
// A token is opaque bytes the layout signed; transfer reads only the ranges
// and expiries beside it.
type copyTickets struct {
	fileID   uint64
	dataHash []byte
	clock    func() time.Time // the Client's now

	// ask is one GetReadTickets of the copy for pos: the Client's
	// askReadTickets.
	ask func(ctx context.Context, pos uint64, early bool) ([]*layoutv1.ReadTicket, error)

	mu       sync.Mutex
	held     []*layoutv1.ReadTicket // sorted by StartPos
	renewing chan struct{}          // non-nil while one GetReadTickets of this copy runs; closed when it ends
	// onRefusal are the tokens the last renewal a node's stale refusal asked
	// for answered: one a node refuses again is that node's failure, not
	// another renewal's cause.
	onRefusal [][]byte
}

// usableTickets are the tickets of ts a read can send: some positions and a
// token.
func usableTickets(ts []*layoutv1.ReadTicket) []*layoutv1.ReadTicket {
	var out []*layoutv1.ReadTicket
	for _, t := range ts {
		if t.GetCount() > 0 && len(t.GetToken()) > 0 {
			out = append(out, t)
		}
	}
	return out
}

// newCopyTickets keeps the usable tickets of one copy's answer, sorted by
// StartPos; nil when none is usable, so a copy an insecure layout (or an
// empty file) answered reads with no ticket and never renews.
func newCopyTickets(c *Client, fileID uint64, dataHash []byte, tickets []*layoutv1.ReadTicket) *copyTickets {
	held := usableTickets(tickets)
	if len(held) == 0 {
		return nil
	}
	slices.SortFunc(held, func(a, b *layoutv1.ReadTicket) int { return cmp.Compare(a.StartPos, b.StartPos) })
	t := askingCopyTickets(c, fileID, dataHash)
	t.held = held
	return t
}

// askingCopyTickets is one copy's ticket set holding none: its first read of
// each range asks GetReadTickets, as a copy read without a lookup's tickets
// (ListedFile) does.
func askingCopyTickets(c *Client, fileID uint64, dataHash []byte) *copyTickets {
	return &copyTickets{fileID: fileID, dataHash: dataHash, clock: c.now,
		ask: func(ctx context.Context, pos uint64, early bool) ([]*layoutv1.ReadTicket, error) {
			return c.askReadTickets(ctx, fileID, dataHash, pos, early)
		}}
}

// askReadTickets is one copy's GetReadTickets for pos (spec §13.1): the
// usable tickets of the answer, the 32 ranges from the one holding pos. An
// early ask, made while a held ticket still serves, is one call; any other
// rides out a layout restart (retryControlPlane).
func (c *Client) askReadTickets(ctx context.Context, fileID uint64, dataHash []byte, pos uint64, early bool) ([]*layoutv1.ReadTicket, error) {
	req := &layoutv1.GetReadTicketsRequest{FileId: fileID, DataHash: dataHash, Position: pos}
	var resp *layoutv1.GetReadTicketsResponse
	call := func(rc context.Context) error {
		var err error
		resp, err = c.svc.GetReadTickets(rc, req)
		return err
	}
	var err error
	if early {
		err = call(ctx)
	} else {
		err = retryControlPlane(ctx, c.opts, "read tickets", isTransient, call)
	}
	if err != nil {
		return nil, err
	}
	return usableTickets(resp.GetTickets()), nil
}

// merge adds ts to the held tickets, each replacing a held ticket of the same
// StartPos, keeping them sorted.
func (c *copyTickets) merge(ts []*layoutv1.ReadTicket) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mergeLocked(ts)
}

// mergeLocked is merge with c.mu held.
func (c *copyTickets) mergeLocked(ts []*layoutv1.ReadTicket) {
	byStart := func(t *layoutv1.ReadTicket, start uint64) int { return cmp.Compare(t.StartPos, start) }
	for _, t := range ts {
		if i, found := slices.BinarySearchFunc(c.held, t.StartPos, byStart); found {
			c.held[i] = t
		} else {
			c.held = slices.Insert(c.held, i, t)
		}
	}
}

// covering is the held ticket whose [StartPos, StartPos+Count) holds pos, or
// nil; a nil set covers nothing.
func (c *copyTickets) covering(pos uint64) *layoutv1.ReadTicket {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.coveringLocked(pos)
}

// coveringLocked is covering with c.mu held.
func (c *copyTickets) coveringLocked(pos uint64) *layoutv1.ReadTicket {
	// The first held ticket starting past pos; the one before it, if any, is
	// the only one that may hold pos.
	i, _ := slices.BinarySearchFunc(c.held, pos+1, func(t *layoutv1.ReadTicket, p uint64) int { return cmp.Compare(t.StartPos, p) })
	if i == 0 {
		return nil
	}
	if t := c.held[i-1]; pos < t.StartPos+t.Count {
		return t
	}
	return nil
}

// now is the Client's clock; the zero time on a nil set.
func (c *copyTickets) now() time.Time {
	if c == nil {
		return time.Time{}
	}
	return c.clock()
}

// renewedOnRefusal reports whether token came from the last renewal a stale
// refusal asked for (ticketFor with stale set).
func (c *copyTickets) renewedOnRefusal(token []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.onRefusal, func(t []byte) bool { return bytes.Equal(t, token) })
}

// ticketFor is the token a Read of pos sends: the held ticket covering pos
// while it has more than reticketBefore left at now and is not stale (a
// token a node refused); nil, with no call, for a nil set (a copy read with
// no ticket). Otherwise one GetReadTickets of the copy runs at a time (spec
// §9.2: single-flight per copy) and is merged into the held tickets; a read
// that finds one running waits for it, then looks again. The read that
// renewed sends the ticket now covering pos, even inside the minute, so an
// answer inside it is not asked for again in a loop, and even when it is the
// stale token again (a re-mint in the same second is byte-identical), whose
// second refusal is then that replica's failure (§9.2); a read that waited
// sends it only while it has not expired on a fresh clock reading, and
// otherwise renews itself. A renewal answering no ticket covering pos fails
// the read after that one call. An early renewal, made while the held ticket
// has not expired, is one call: when it fails the read sends the held
// ticket, which a node admits until its expires_at + 300 s. Any other
// renewal rides out a layout restart, and its failure fails the read. A
// renewal asked for a stale token records the tokens it answered
// (renewedOnRefusal).
func (c *copyTickets) ticketFor(ctx context.Context, pos uint64, now time.Time, stale []byte) ([]byte, error) {
	if c == nil {
		return nil, nil
	}
	waited, renewed := false, false
	for {
		c.mu.Lock()
		t := c.coveringLocked(pos)
		usable := t != nil && !bytes.Equal(t.Token, stale)
		left := time.Unix(int64(t.GetExpiresAt()), 0).Sub(now)
		if t != nil && (renewed || usable && (left > reticketBefore || waited && left >= 0)) {
			c.mu.Unlock()
			return t.Token, nil
		}
		if renewed {
			c.mu.Unlock()
			return nil, fmt.Errorf("transfer: GetReadTickets answered file %d no ticket covering position %d", c.fileID, pos)
		}
		if ch := c.renewing; ch != nil { // another read renews this copy
			c.mu.Unlock()
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			waited, now = true, c.clock()
			continue
		}
		ch := make(chan struct{})
		c.renewing = ch
		early := usable && left >= 0
		c.mu.Unlock()
		got, err := c.ask(ctx, pos, early)
		c.mu.Lock()
		if err == nil {
			c.mergeLocked(got)
			if stale != nil {
				c.onRefusal = c.onRefusal[:0]
				for _, t := range got {
					c.onRefusal = append(c.onRefusal, t.Token)
				}
			}
		}
		c.renewing = nil
		close(ch)
		c.mu.Unlock()
		switch {
		case err != nil && early:
			return t.Token, nil // a node admits it until expires_at + 300 s
		case err != nil:
			return nil, fmt.Errorf("transfer: read tickets for position %d of file %d: %w", pos, c.fileID, err)
		}
		renewed = true
	}
}
