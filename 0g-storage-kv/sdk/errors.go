package sdk

import (
	"errors"
	"fmt"
)

// ErrShortValue is a Get whose value parts do not add up to the size its
// first part names.
var ErrShortValue = errors.New("kv: the node's value parts do not add up to its size")

// ErrUnfollowed ends a write's wait at a node that answers its record's
// outcome unfollowed: it does not hold the owner, because it does not
// follow it or the owner has not made the node's account (Client.Account)
// its log reader. That is no fate. The record may still commit, at a node
// that holds the owner or here once it does, so the write keeps its
// position with KindPending and must not be sent again.
var ErrUnfollowed = errors.New("kv: the node does not follow the owner, or the owner has not made the node's account its log reader: the record's fate is unknown and it may still commit")

// Kind is a record's outcome as the node reports it, or a write's pre-check
// refusal.
type Kind uint8

// The kinds. Every one but KindPending, KindUnfollowed and KindRefused is a
// record's final outcome at the node that answered it.
const (
	KindPending    Kind = iota + 1 // not yet decided: storage has not settled the record, or replay has not reached it
	KindCommitted                  // applied
	KindConflict                   // a key it read changed after its snapshot
	KindDenied                     // its writer lacks a right
	KindInvalid                    // it breaks the format or the stream's rules
	KindNone                       // nothing the caller may see at its position (K8)
	KindUnfollowed                 // the node does not hold the stream's owner, or its filter leaves the stream out, so it knows no fate (see ErrUnfollowed)
	KindRefused                    // a write's pre-check: denied, or a missing stream, for a caller who may not see the stream (K8)
)

// Reason is K5's code for a denied or invalid outcome, numbered as
// kvinstance's Reason.
type Reason uint8

// The reasons.
const (
	ReasonFormat Reason = iota + 1
	ReasonStreamID
	ReasonStreamExists
	ReasonOwnerTarget
	ReasonNotOwner
	ReasonNoWrite
	ReasonNoRead
	ReasonNoAdmin
)

// Outcome is a record's outcome as one node reports it. Reason and
// EntryIndex name the cause of a denied or invalid outcome; Applied is the
// position the node had applied when it answered.
type Outcome struct {
	Kind       Kind
	Reason     Reason
	EntryIndex uint32
	Applied    uint64
}

// kindNames are the kinds in lowercase, as kvload prints them.
var kindNames = map[Kind]string{
	KindPending:    "pending",
	KindCommitted:  "committed",
	KindConflict:   "conflict",
	KindDenied:     "denied",
	KindInvalid:    "invalid",
	KindNone:       "none",
	KindUnfollowed: "unfollowed",
	KindRefused:    "refused",
}

func (k Kind) String() string {
	if n, ok := kindNames[k]; ok {
		return n
	}
	return fmt.Sprintf("kind(%d)", uint8(k))
}

// reasonNames are the reasons in lowercase.
var reasonNames = map[Reason]string{
	ReasonFormat:       "format",
	ReasonStreamID:     "stream_id",
	ReasonStreamExists: "stream_exists",
	ReasonOwnerTarget:  "owner_target",
	ReasonNotOwner:     "not_owner",
	ReasonNoWrite:      "no_write",
	ReasonNoRead:       "no_read",
	ReasonNoAdmin:      "no_admin",
}

func (r Reason) String() string {
	if n, ok := reasonNames[r]; ok {
		return n
	}
	return fmt.Sprintf("reason(%d)", uint8(r))
}

// Result is a write's last record: its position, and its outcome as the
// node reported it. A write waits for the outcome until the node answers or
// ctx ends; a wait that ends without one keeps the position, with
// KindPending.
//
// An upload-only key (its accountd storage.read flag off) holds none of its
// account's rights at a node: Outcome answers it none and Stream missing for
// every stream, and through a node it may write only blind records. Its
// records replay as its account's, but it learns no outcome: its writes end
// in KindNone, which is never re-sent, and its Drop ends in KindNone as
// well: the stream is hidden from it, and the owner's Status refuses it.
type Result struct {
	Position uint64
	Outcome  Outcome
}

// Refused is a write that did not commit: refused at the node's pre-check,
// or a record whose outcome is final and not committed. Reason and
// EntryIndex name a denied or invalid record's cause.
type Refused struct {
	Kind       Kind
	Reason     Reason
	EntryIndex uint32
}

func (r *Refused) Error() string {
	if r.Reason == 0 {
		return "kv: the write is " + r.Kind.String()
	}
	return fmt.Sprintf("kv: the write is %v: %v at entry %d", r.Kind, r.Reason, r.EntryIndex)
}
