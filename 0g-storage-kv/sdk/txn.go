package sdk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// ErrUnknownOutcome: a Commit's call ended after its record was uploaded
// and before its decision reached the caller. The transaction may have
// committed; Resolve asks again, and a commit shows up through replay
// either way. It is never re-run.
var ErrUnknownOutcome = errors.New("kv: commit outcome unknown")

// UnknownOutcomeError is ErrUnknownOutcome naming the record to resolve.
// It keeps the transaction it came from, so one RunTxn returns can be
// resolved too.
type UnknownOutcomeError struct {
	Record uint64
	txn    *Txn
}

// Resolve asks again for the outcome with the same record: Txn.Resolve on
// the transaction whose Commit returned this error.
func (e *UnknownOutcomeError) Resolve(ctx context.Context) (uint64, error) {
	if e.txn == nil {
		return 0, errors.New("kv: this unknown outcome holds no transaction to resolve")
	}
	return e.txn.Resolve(ctx)
}

func (e *UnknownOutcomeError) Error() string {
	return fmt.Sprintf("kv: commit outcome unknown (record %d)", e.Record)
}

func (e *UnknownOutcomeError) Is(target error) bool { return target == ErrUnknownOutcome }

// ErrTxnDone: the transaction's Commit returned — committed, aborted,
// refused, unknown or failed — and a Txn is single-use: only Resolve
// remains, for an unknown outcome.
var ErrTxnDone = errors.New("kv: the transaction has its outcome")

// AbortError is a transaction the layout or the instance's pre-check did not
// commit: Outcome says why, and for a conflict Commit names the commit it
// conflicted with, Stream its stream and Key the key's 16-byte hash (zero
// for a scanned or dropped stream); for REFUSED, Refusal is the layout's
// whole Refusal when it gave one (transactional-kv-design.md §13): its
// reason, and for an account refusal the account_reason, resets_at and
// console_url (storage-accounts-design.md §10.3, D9).
type AbortError struct {
	Outcome kvv1.Outcome
	Commit  uint64
	Stream  [16]byte
	Key     [16]byte
	Detail  string
	Refusal *layoutv1.Refusal
}

func (e *AbortError) Error() string {
	return fmt.Sprintf("kv: aborted %s (commit %d) %s", e.Outcome, e.Commit, e.Detail)
}

// errReaderWrite: a transaction's own write from a reader cannot be read
// back without consuming it.
var errReaderWrite = errors.New("kv: the transaction wrote this key from a reader")

// Txn is a transaction: reads at one snapshot, buffered writes, and a read
// set, all kept here; Commit sends them in one call.
type Txn struct {
	c        *Client
	snapshot uint64
	reads    []*readSet
	readIdx  map[[16]byte]*readSet
	writes   []*write
	writeIdx map[string]int
	// The record of an unknown outcome and the declaration its uploaded
	// event carried, which a resolve sends back.
	record      uint64
	declaration []byte
	done        bool // Commit returned: the transaction is spent
}

type readSet struct {
	stream [16]byte
	keys   [][]byte
	seen   map[string]bool
	whole  bool
}

type write struct {
	stream [16]byte
	key    []byte
	del    bool
	value  []byte
	r      io.Reader
	size   uint64
}

// Begin starts a transaction at the instance's applied commit.
func (c *Client) Begin(ctx context.Context) (*Txn, error) { return c.begin(ctx, 0, false) }

// begin starts a transaction at a snapshot of at least minCommit, or at the
// layout's last when fresh.
func (c *Client) begin(ctx context.Context, minCommit uint64, fresh bool) (*Txn, error) {
	r := new(kvinstancev1.BeginResponse)
	err := c.unary(ctx, kvinstancev1.Instance_Begin_FullMethodName, &kvinstancev1.BeginRequest{MinCommit: minCommit, Fresh: fresh}, r)
	if err != nil {
		return nil, err
	}
	return &Txn{c: c, snapshot: r.Snapshot, readIdx: map[[16]byte]*readSet{}, writeIdx: map[string]int{}}, nil
}

// Snapshot is the commit the transaction reads at.
func (t *Txn) Snapshot() uint64 { return t.snapshot }

func (t *Txn) readsOf(stream [16]byte) *readSet {
	rs, ok := t.readIdx[stream]
	if !ok {
		rs = &readSet{stream: stream, seen: map[string]bool{}}
		t.readIdx[stream] = rs
		t.reads = append(t.reads, rs)
	}
	return rs
}

// Get is key's value: the transaction's own write if it made one, else the
// value at its snapshot, which joins the read set.
func (t *Txn) Get(ctx context.Context, stream [16]byte, key []byte) (Value, error) {
	if t.done {
		return Value{}, ErrTxnDone
	}
	if i, ok := t.writeIdx[string(stream[:])+string(key)]; ok {
		w := t.writes[i]
		switch {
		case w.del:
			return Value{At: t.snapshot}, nil
		case w.r != nil:
			return Value{}, errReaderWrite
		}
		return Value{Found: true, At: t.snapshot, Value: append([]byte{}, w.value...)}, nil
	}
	v := Value{At: t.snapshot} // at commit 0 nothing exists; At(0) would mean the applied number
	if t.snapshot > 0 {
		var err error
		if v, err = t.c.Get(ctx, stream, key, At(t.snapshot)); err != nil {
			return Value{}, err
		}
	}
	if rs := t.readsOf(stream); !rs.seen[string(key)] {
		rs.seen[string(key)] = true
		rs.keys = append(rs.keys, bytes.Clone(key))
	}
	return v, nil
}

// buffer adds w, replacing an earlier write of its key; ErrTxnDone once
// Commit returned.
func (t *Txn) buffer(w *write) error {
	if t.done {
		return ErrTxnDone
	}
	id := string(w.stream[:]) + string(w.key)
	if i, ok := t.writeIdx[id]; ok {
		t.writes[i] = w
		return nil
	}
	t.writeIdx[id] = len(t.writes)
	t.writes = append(t.writes, w)
	return nil
}

// Put buffers key = value.
func (t *Txn) Put(stream [16]byte, key, value []byte) error {
	return t.buffer(&write{stream: stream, key: bytes.Clone(key), value: bytes.Clone(value), size: uint64(len(value))})
}

// PutReader buffers key = the size bytes r yields, read at Commit: a
// reader yielding fewer or more fails the Commit before its upload.
func (t *Txn) PutReader(stream [16]byte, key []byte, r io.Reader, size uint64) error {
	return t.buffer(&write{stream: stream, key: bytes.Clone(key), r: r, size: size})
}

// Delete buffers a delete of key.
func (t *Txn) Delete(stream [16]byte, key []byte) error {
	return t.buffer(&write{stream: stream, key: bytes.Clone(key), del: true})
}
