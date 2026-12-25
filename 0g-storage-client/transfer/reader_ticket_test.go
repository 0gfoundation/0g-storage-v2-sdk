package transfer

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// A fill's answers to a node's ticket refusals (spec §9.2).

const (
	refusedExpired = storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_EXPIRED
	refusedInvalid = storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_INVALID
	admitted       = storagev1.RefusalReason_REFUSAL_REASON_UNSPECIFIED
)

// gate makes every unit of x a secure node whose read gate answers g.
func (x *ticketed) gate(g func(u *fakeUnit, pos uint64, ticket []byte) storagev1.RefusalReason) {
	for _, u := range x.units {
		u.mu.Lock()
		u.refuseTicket = func(pos uint64, ticket []byte) storagev1.RefusalReason { return g(u, pos, ticket) }
		u.mu.Unlock()
	}
}

// renewing answers every GetReadTickets with fresh tokens "t<start>@renewed",
// and starts the clock ten minutes before the lookup's tickets expire.
func (x *ticketed) renewing(expires time.Time) {
	x.clock.Store(expires.Unix() - 600)
	x.srv.setOnReadTickets(func(r *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return x.answer(r.GetPosition(), 32, expires.Add(15*time.Minute), "renewed"), nil
	})
}

// readAll reads the whole file and fails the test unless it comes back.
func (x *ticketed) readAll(t *testing.T) {
	t.Helper()
	var out bytes.Buffer
	if err := x.c.ReadRange(context.Background(), x.f, 0, x.f.FileSize, &out); err != nil {
		t.Fatalf("ReadRange = %v, want the file", err)
	}
	if !bytes.Equal(out.Bytes(), mkData(int(x.f.FileSize))) {
		t.Fatal("ReadRange returned other bytes than the file's")
	}
}

// readsOf counts the Reads each unit served, in x.units' order.
func (x *ticketed) readsOf() []int {
	n := make([]int, len(x.units))
	for i, u := range x.units {
		n[i] = u.count("Read")
	}
	return n
}

// unreachableCount is how many nodes the pool's reads found unreachable.
func (c *Client) unreachableCount() int {
	c.pool.mu.Lock()
	defer c.pool.mu.Unlock()
	return len(c.pool.unreachable)
}

// A replica refusing the copy's ticket EXPIRED once: the copy asks
// GetReadTickets once and the same replica, asked again with the fresh
// token, serves the chunk. No other replica is read, nothing is cooled.
func TestChainRead_ExpiredTicketReTicketsOnceAndRetriesTheSameReplica(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 1, 1, 1, expires)
	x.renewing(expires)
	var refused atomic.Pointer[fakeUnit]
	x.gate(func(u *fakeUnit, _ uint64, _ []byte) storagev1.RefusalReason {
		if refused.CompareAndSwap(nil, u) {
			return refusedExpired
		}
		return admitted
	})
	x.readAll(t)
	if n := len(x.srv.readTicketCalls()); n != 1 {
		t.Fatalf("GetReadTickets called %d times, want 1", n)
	}
	for i, n := range x.readsOf() {
		want := 0
		if x.units[i] == refused.Load() {
			want = 2
		}
		if n != want {
			t.Errorf("unit %d read %d times, want %d: the refusing replica is retried, no other read", i, n, want)
		}
	}
	if got := refused.Load().ticketAt(100); string(got) != "t100@renewed" {
		t.Errorf("the retry carried %q, want the fresh t100@renewed", got)
	}
	if n := x.c.unreachableCount(); n != 0 {
		t.Errorf("%d nodes cooled: a refusal is an answer", n)
	}
}

// A replica refusing the fresh token too is that replica's failure: the read
// walks on to another replica after one GetReadTickets, cooling nothing.
func TestChainRead_ASecondStaleRefusalWalksOn(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 1, 1, 1, expires)
	x.renewing(expires)
	var bad atomic.Pointer[fakeUnit]
	x.gate(func(u *fakeUnit, _ uint64, _ []byte) storagev1.RefusalReason {
		if bad.CompareAndSwap(nil, u) || bad.Load() == u {
			return refusedInvalid
		}
		return admitted
	})
	x.readAll(t)
	if n := len(x.srv.readTicketCalls()); n != 1 {
		t.Errorf("GetReadTickets called %d times, want 1", n)
	}
	if n := bad.Load().count("Read"); n != 2 {
		t.Errorf("the refusing replica read %d times, want 2", n)
	}
	if n := x.c.unreachableCount(); n != 0 {
		t.Errorf("%d nodes cooled: a refusal is an answer", n)
	}
}

// A replica with a stale signer view refuses every token INVALID: the whole
// fill costs one GetReadTickets for the copy, not one per chunk, and the
// other replicas serve every chunk it refuses.
func TestAReplicaWithAStaleSignerCostsOneReTicketPerCopyNotOnePerChunk(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 96, 1, 1, expires)
	x.renewing(expires)
	stale := x.units[0]
	x.gate(func(u *fakeUnit, _ uint64, _ []byte) storagev1.RefusalReason {
		if u == stale {
			return refusedInvalid
		}
		return admitted
	})
	x.readAll(t)
	if n := len(x.srv.readTicketCalls()); n != 1 {
		t.Errorf("GetReadTickets called %d times in the fill, want 1", n)
	}
	if stale.count("Read") == 0 {
		t.Error("the stale replica was never read: the test proves nothing")
	}
	if n := x.c.unreachableCount(); n != 0 {
		t.Errorf("%d nodes cooled: a refusal is an answer", n)
	}
}

// Sixteen chunks in flight all refused with the lookup's token share one
// GetReadTickets, and every chunk is read with the renewal's.
func TestConcurrentStaleRefusalsShareOneReticket(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 32, 1, 1, expires)
	x.c.opts.DownloadConcurrency = 16
	x.renewing(expires)
	x.gate(func(_ *fakeUnit, _ uint64, ticket []byte) storagev1.RefusalReason {
		if strings.HasSuffix(string(ticket), "@lookup") {
			return refusedInvalid
		}
		return admitted
	})
	x.readAll(t)
	if n := len(x.srv.readTicketCalls()); n != 1 {
		t.Errorf("GetReadTickets called %d times, want 1", n)
	}
}

// A layout key rotation mid-fill: the nodes refuse the old signer's tokens
// from chunk 20 on, the copy re-tickets once, and the rest is read with the
// new tokens on the replicas that refused them.
func TestAFillAcrossALayoutKeyRotationReTicketsOnce(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 64, 1, 1, expires)
	x.renewing(expires)
	var rotated atomic.Bool
	x.gate(func(_ *fakeUnit, _ uint64, ticket []byte) storagev1.RefusalReason {
		if rotated.Load() && strings.HasSuffix(string(ticket), "@lookup") {
			return refusedInvalid
		}
		return admitted
	})
	var out bytes.Buffer
	if err := x.c.ReadRange(context.Background(), x.f, 0, 20*64, &out); err != nil {
		t.Fatalf("chunks 0-19: %v", err)
	}
	rotated.Store(true)
	if err := x.c.ReadRange(context.Background(), x.f, 20*64, x.f.FileSize-20*64, &out); err != nil {
		t.Fatalf("chunks 20-63: %v", err)
	}
	if !bytes.Equal(out.Bytes(), mkData(int(x.f.FileSize))) {
		t.Fatal("the fill returned other bytes than the file's")
	}
	if n := len(x.srv.readTicketCalls()); n != 1 {
		t.Errorf("GetReadTickets called %d times, want 1 after the rotation", n)
	}
}

// A missing, mismatched or out-of-range ticket, or any write capability
// refusal on a fill's Read, is a defect: the read fails naming the reason and
// the replica, with no re-ticket and no other copy read.
func TestChainRead_DefectFailsTheRead(t *testing.T) {
	for _, reason := range []storagev1.RefusalReason{
		storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_MISSING,
		storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_USER_MISMATCH,
		storagev1.RefusalReason_REFUSAL_REASON_READ_TICKET_OUT_OF_RANGE,
		storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_INVALID,
	} {
		t.Run(reason.String(), func(t *testing.T) {
			_, s0, s1 := newStripes()
			conn, srv := startClusterConn(t, 64, s0, s1)
			c := newTestClient(t, conn, insecureOpts)
			data := mkData(64)
			units := allUnits(s0, s1)
			for _, u := range units {
				u.store[100], u.store[200] = slices.Clone(data), slices.Clone(data)
				u.refuseTicket = func(_ uint64, ticket []byte) storagev1.RefusalReason {
					if string(ticket) == "zero" {
						return reason
					}
					return admitted
				}
			}
			later := uint64(time.Now().Add(time.Hour).Unix())
			resp, hash := byHashFile(t, data,
				&layoutv1.FileCopy{FileId: 100, Positions: []uint64{100}, Tickets: []*layoutv1.ReadTicket{tk(100, 1, "zero", later)}},
				&layoutv1.FileCopy{FileId: 101, Positions: []uint64{200}, Tickets: []*layoutv1.ReadTicket{tk(200, 1, "one", later)}})
			srv.serveByHash(hash, resp)
			f, err := c.FileByHash(context.Background(), hash, nil)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = c.ReadRange(context.Background(), f, 0, f.FileSize, &out)
			var refused ErrReadRefused
			if !errors.As(err, &refused) || refused.Reason != reason || refused.Pos != 100 || refused.Endpoint == "" {
				t.Fatalf("ReadRange = %v, want ErrReadRefused for %s at 100 naming the replica", err, reason)
			}
			reads := 0
			for _, u := range units {
				reads += u.count("Read")
			}
			if reads != 1 {
				t.Errorf("%d Reads, want 1: no other replica or copy is read after a defect", reads)
			}
			if n := len(srv.readTicketCalls()); n != 0 {
				t.Errorf("GetReadTickets called %d times, want none", n)
			}
		})
	}
}

// firstUnit is the replica a read of pos asks first in x's fresh pool.
func (x *ticketed) firstUnit(pos uint64) *fakeUnit {
	return x.units[3*int(pos%2)+placement.FirstReplica(pos, 3)]
}

// A replica answering Unavailable (a node that cannot read the layout's
// signer) is that replica's failure: no re-ticket, another replica serves,
// and the node is cooled as any no-answer is.
func TestChainRead_UnavailableWalksOnAndCools(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 1, 1, 1, expires)
	x.renewing(expires)
	x.firstUnit(100).alwaysDown = true
	x.readAll(t)
	if n := len(x.srv.readTicketCalls()); n != 0 {
		t.Errorf("GetReadTickets called %d times, want none", n)
	}
	if n := x.c.unreachableCount(); n != 1 {
		t.Errorf("%d nodes cooled, want the one that did not answer", n)
	}
}

// A busy replica spills its read to another as before: no re-ticket.
func TestChainRead_NodeBusySpillsAsToday(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 1, 1, 1, expires)
	x.renewing(expires)
	x.firstUnit(100).busy = true
	x.readAll(t)
	if n := len(x.srv.readTicketCalls()); n != 0 {
		t.Errorf("GetReadTickets called %d times, want none", n)
	}
}

// A fill walks past an unreachable replica with the same ticket: positions
// name no node, so every other replica admits the copy's token.
func TestFillWalksPastAnUnreachableReplicaWithTheSameTicket(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 64, 1, 1, expires)
	x.renewing(expires)
	x.units[0].alwaysDown = true
	x.readAll(t)
	if n := len(x.srv.readTicketCalls()); n != 0 {
		t.Errorf("GetReadTickets called %d times, want none", n)
	}
	for i := range 64 {
		if got := sentAt(x.units[1:], uint64(100+i)); string(got) != "t100@lookup" {
			t.Errorf("chunk %d was read with %q, want the lookup's t100@lookup", i, got)
		}
	}
	if n := x.c.unreachableCount(); n != 1 {
		t.Errorf("%d nodes cooled, want the unreachable one", n)
	}
}
