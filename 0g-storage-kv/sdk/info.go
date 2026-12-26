package sdk

import (
	"context"
	"errors"
	"fmt"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// Rights are a grant's bits (K1).
type Rights uint8

// The rights.
const (
	Read  = Rights(kvlimits.RightRead)
	Write = Rights(kvlimits.RightWrite)
	Admin = Rights(kvlimits.RightAdmin)
)

// Right is one account's rights on a stream.
type Right struct {
	Account AccountID
	Rights  Rights
}

// StreamInfo is a stream as the node shows it to the caller at Applied:
// Exists false when it is missing or hidden from the caller.
type StreamInfo struct {
	Exists    bool
	CreatedAt uint64 // the position of its CREATE
	Public    bool
	Rights    []Right
	Applied   uint64
	Halted    bool
}

// HaltedStream is a stream halted at the record at Position (K4).
type HaltedStream struct {
	Stream   [32]byte
	Position uint64
}

// Status is the node's replay of one owner, shown to the owner alone.
type Status struct {
	Applied, CompleteThrough uint64
	WaitingOn                *uint64 // the first position of the unfinished row replay waits on; nil: none
	Halted                   []HaltedStream
	OwnerHalt                string // "": not halted
	// Wait is why the node waits on the owner (K8): "" (it does not),
	// "not_a_log_reader" (the owner has not made the node's account its log
	// reader of "zg-kv") or "owner_cannot_pay" (the owner cannot pay for the
	// node's hot downloads).
	Wait string
}

// Deletable is a record the node lists as deletable (K10): its file is id
// Position + 1.
type Deletable struct {
	Position uint64
	DataHash [32]byte
}

// deletablePage is how many entries each Deletable page asks for.
const deletablePage = kvlimits.MaxScanLimit

// kinds maps the node's outcome kinds to the SDK's, by name.
var kinds = map[kvinstancev1.OutcomeKind]Kind{
	kvinstancev1.OutcomeKind_OUTCOME_KIND_UNFOLLOWED: KindUnfollowed,
	kvinstancev1.OutcomeKind_OUTCOME_KIND_PENDING:    KindPending,
	kvinstancev1.OutcomeKind_OUTCOME_KIND_NONE:       KindNone,
	kvinstancev1.OutcomeKind_OUTCOME_KIND_COMMITTED:  KindCommitted,
	kvinstancev1.OutcomeKind_OUTCOME_KIND_CONFLICT:   KindConflict,
	kvinstancev1.OutcomeKind_OUTCOME_KIND_DENIED:     KindDenied,
	kvinstancev1.OutcomeKind_OUTCOME_KIND_INVALID:    KindInvalid,
}

// reasonOf is the node's reason r as the SDK's, numbered alike; 0 when the
// kind names none.
func reasonOf(r kvinstancev1.Reason) (Reason, error) {
	if r < kvinstancev1.Reason_REASON_UNSPECIFIED || r > kvinstancev1.Reason_REASON_NO_ADMIN {
		return 0, fmt.Errorf("kv: the node answered an unknown reason %d", r)
	}
	return Reason(r), nil
}

// Outcome asks the node once for the outcome of the record at position
// naming s, signed as a ZgKvRead at 0. A halted owner is a
// FailedPrecondition error, an unserved one Unavailable.
func (c *Client) Outcome(ctx context.Context, s Stream, position uint64) (Outcome, error) {
	auth, err := c.readAuth("Outcome", s.ID, kvauth.OutcomeArgs(s.Owner, position), 0)
	if err != nil {
		return Outcome{}, err
	}
	r, err := c.node.Outcome(ctx, &kvinstancev1.OutcomeRequest{Owner: s.Owner[:], Stream: s.ID[:], Position: position, Auth: auth})
	if err != nil {
		return Outcome{}, err
	}
	kind, ok := kinds[r.GetKind()]
	if !ok {
		return Outcome{}, fmt.Errorf("kv: the node answered outcome kind %v", r.GetKind())
	}
	reason, err := reasonOf(r.GetReason())
	if err != nil {
		return Outcome{}, err
	}
	if (kind == KindDenied || kind == KindInvalid) && reason == 0 {
		return Outcome{}, fmt.Errorf("kv: the node answered a %v outcome with no reason", r.GetKind())
	}
	return Outcome{Kind: kind, Reason: reason, EntryIndex: r.GetEntryIndex(), Applied: r.GetApplied()}, nil
}

// Info is s as the node shows it to the caller, signed as a ZgKvRead at 0.
func (c *Client) Info(ctx context.Context, s Stream) (StreamInfo, error) {
	auth, err := c.readAuth("Stream", s.ID, kvauth.StreamArgs(s.Owner), 0)
	if err != nil {
		return StreamInfo{}, err
	}
	r, err := c.node.Stream(ctx, &kvinstancev1.StreamRequest{Owner: s.Owner[:], Stream: s.ID[:], Auth: auth})
	if err != nil {
		return StreamInfo{}, err
	}
	info := StreamInfo{Exists: r.GetExists(), CreatedAt: r.GetCreatedAt(), Public: r.GetPublic(), Applied: r.GetApplied(), Halted: r.GetHalted()}
	for _, g := range r.GetRights() {
		var a AccountID
		if len(g.GetAccount()) != len(a) || g.GetBits() > uint32(Read|Write|Admin) {
			return StreamInfo{}, fmt.Errorf("kv: the node answered a malformed right %x/%d", g.GetAccount(), g.GetBits())
		}
		copy(a[:], g.GetAccount())
		info.Rights = append(info.Rights, Right{Account: a, Rights: Rights(g.GetBits())})
	}
	return info, nil
}

// Status is owner's replay at the node, signed as a ZgKvOwner: the owner's
// keys alone may ask.
func (c *Client) Status(ctx context.Context, owner AccountID) (Status, error) {
	auth, err := c.ownerAuth("Status", owner, kvauth.StatusArgs())
	if err != nil {
		return Status{}, err
	}
	r, err := c.node.Status(ctx, &kvinstancev1.StatusRequest{Owner: owner[:], Auth: auth})
	if err != nil {
		return Status{}, err
	}
	st := Status{Applied: r.GetApplied(), CompleteThrough: r.GetCompleteThrough(), OwnerHalt: r.GetOwnerHalt(), Wait: r.GetWait()}
	if r.WaitingOn != nil {
		w := r.GetWaitingOn()
		st.WaitingOn = &w
	}
	for _, h := range r.GetHalted() {
		var id [32]byte
		if len(h.GetStream()) != len(id) {
			return Status{}, fmt.Errorf("kv: the node answered a halted stream id of %d bytes", len(h.GetStream()))
		}
		copy(id[:], h.GetStream())
		st.Halted = append(st.Halted, HaltedStream{Stream: id, Position: h.GetPosition()})
	}
	return st, nil
}

// Deletable is every record the node lists as deletable for owner, in
// position order, signed as a ZgKvOwner per page.
func (c *Client) Deletable(ctx context.Context, owner AccountID) ([]Deletable, error) {
	var all []Deletable
	for from := uint64(0); ; {
		entries, next, err := c.deletablePage(ctx, owner, from)
		if err != nil {
			return nil, err
		}
		all = append(all, entries...)
		if next == nil {
			return all, nil
		}
		from = *next
	}
}

// deletablePage is the page of owner's deletable records from position from,
// and the position the next page starts at; nil: none follows.
func (c *Client) deletablePage(ctx context.Context, owner AccountID, from uint64) ([]Deletable, *uint64, error) {
	auth, err := c.ownerAuth("Deletable", owner, kvauth.DeletableArgs(from, deletablePage))
	if err != nil {
		return nil, nil, err
	}
	r, err := c.node.Deletable(ctx, &kvinstancev1.DeletableRequest{Owner: owner[:], FromPosition: from, Limit: deletablePage, Auth: auth})
	if err != nil {
		return nil, nil, err
	}
	var entries []Deletable
	next := from
	for _, e := range r.GetEntries() {
		var h [32]byte
		if len(e.GetDataHash()) != len(h) || e.GetPosition() < next {
			return nil, nil, fmt.Errorf("kv: the node listed a malformed deletable entry at %d", e.GetPosition())
		}
		copy(h[:], e.GetDataHash())
		entries = append(entries, Deletable{Position: e.GetPosition(), DataHash: h})
		next = e.GetPosition() + 1
	}
	if !r.GetMore() {
		return entries, nil, nil
	}
	if len(entries) == 0 {
		return nil, nil, errors.New("kv: the node answered an empty deletable page with more to come")
	}
	return entries, &next, nil
}
