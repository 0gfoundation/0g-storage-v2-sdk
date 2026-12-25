package sdk

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvrecord"
)

// errNoWrite is a transaction with no write and no op: K1 has no record for
// it, so nothing is sent.
var errNoWrite = errors.New("kv: the transaction writes nothing")

// newNonce is a record's nonce: 16 bytes from a CSPRNG, so two records of the
// same body are two files.
var newNonce = func() [16]byte {
	var n [16]byte
	_, _ = rand.Read(n[:]) // never fails: crypto/rand crashes the program instead
	return n
}

// Txn is one transaction on a stream, buffered into one K1 record. Its first
// node read fixes its snapshot to that read's applied position (K5), and
// every later read is asked at the snapshot. Every key it asks the node for,
// found or not, is a read, so a check-then-insert conflicts with a
// concurrent insert. A key written twice keeps its last write. A Txn is not
// safe for concurrent use.
type Txn struct {
	ctx      context.Context
	c        *Client
	s        Stream
	pinned   bool   // a node read fixed the snapshot
	snapshot uint64 // the first node read's applied position
	reads    [][]byte
	read     map[string]bool
	writes   []kvrecord.Write
	written  map[string]int // key → its index in writes
	ops      []kvrecord.Op
}

// newTxn is an empty transaction on s, reading through c under ctx.
func (c *Client) newTxn(ctx context.Context, s Stream) *Txn {
	return &Txn{ctx: ctx, c: c, s: s, read: map[string]bool{}, written: map[string]int{}}
}

// Get reads key at the transaction's snapshot. A key the transaction wrote
// answers its buffered value (Found false for a delete, Version 0), with no
// node call and no read.
func (tx *Txn) Get(key []byte) (Value, error) {
	if i, ok := tx.written[string(key)]; ok {
		w := tx.writes[i]
		if w.Delete {
			return Value{}, nil
		}
		return Value{Found: true, Value: append([]byte(nil), w.Value...)}, nil
	}
	v, err := tx.c.Get(tx.ctx, tx.s, key, ReadOptions{At: tx.snapshot})
	if err != nil {
		return Value{}, err
	}
	tx.pin(v.Applied)
	tx.addRead(key)
	return v, nil
}

// Scan reads one scan of at most opts.Limit entries, 1 to
// kvlimits.MaxScanLimit, at the transaction's snapshot; opts.At must be 0.
// Every key it returns is a read. It answers the node's state, without the
// transaction's own writes, and a key that enters its range later is not
// detected: K1 reads are keys, not ranges.
func (tx *Txn) Scan(opts ScanOptions) ([]Entry, error) {
	switch {
	case opts.Limit < 1 || opts.Limit > kvlimits.MaxScanLimit:
		return nil, fmt.Errorf("kv: a transaction's scan limit %d is outside 1–%d", opts.Limit, kvlimits.MaxScanLimit)
	case opts.At != 0:
		return nil, errors.New("kv: a transaction reads at its snapshot: leave ScanOptions.At 0")
	}
	opts.At = tx.snapshot
	it := tx.c.Scan(tx.ctx, tx.s, opts)
	var es []Entry
	for it.Next() {
		es = append(es, it.Entry())
	}
	if err := it.Err(); err != nil {
		return nil, err
	}
	tx.pin(it.Applied())
	for _, e := range es {
		tx.addRead(e.Key)
	}
	return es, nil
}

// pin fixes the snapshot at the first node read's applied position.
func (tx *Txn) pin(applied uint64) {
	if !tx.pinned {
		tx.pinned, tx.snapshot = true, applied
	}
}

func (tx *Txn) addRead(key []byte) {
	if !tx.read[string(key)] {
		tx.read[string(key)] = true
		tx.reads = append(tx.reads, append([]byte(nil), key...))
	}
}

// Put writes value at key when the transaction commits.
func (tx *Txn) Put(key, value []byte) {
	tx.write(kvrecord.Write{Key: append([]byte(nil), key...), Value: append([]byte(nil), value...)})
}

// Delete deletes key when the transaction commits.
func (tx *Txn) Delete(key []byte) {
	tx.write(kvrecord.Write{Delete: true, Key: append([]byte(nil), key...)})
}

// write buffers w, replacing an earlier write of its key in place.
func (tx *Txn) write(w kvrecord.Write) {
	if i, ok := tx.written[string(w.Key)]; ok {
		tx.writes[i] = w
		return
	}
	tx.written[string(w.Key)] = len(tx.writes)
	tx.writes = append(tx.writes, w)
}

// Grant ors rights into account's grant when the transaction commits.
func (tx *Txn) Grant(account AccountID, rights Rights) {
	tx.ops = append(tx.ops, kvrecord.Op{Code: kvlimits.OpGrant, Account: account, Rights: uint8(rights)})
}

// Revoke clears rights from account's grant when the transaction commits.
func (tx *Txn) Revoke(account AccountID, rights Rights) {
	tx.ops = append(tx.ops, kvrecord.Op{Code: kvlimits.OpRevoke, Account: account, Rights: uint8(rights)})
}

// record is the transaction's K1 record with a new nonce: blind when no node
// read fixed a snapshot, errNoWrite when it has no write and no op.
func (tx *Txn) record() (kvrecord.Record, error) {
	if len(tx.writes)+len(tx.ops) == 0 {
		return kvrecord.Record{}, errNoWrite
	}
	r := blind(tx.s, tx.writes, tx.ops...)
	r.Reads = tx.reads
	if tx.pinned {
		r.Snapshot = tx.snapshot
	}
	return r, nil
}

// blind is a record on s that reads nothing, with a new nonce.
func blind(s Stream, writes []kvrecord.Write, ops ...kvrecord.Op) kvrecord.Record {
	return kvrecord.Record{Nonce: newNonce(), Stream: s.ID, Snapshot: kvlimits.Blind, Writes: writes, Ops: ops}
}

// The verbs' records: each blind, with one write or one op. Limits are
// kvrecord.Encode's to refuse.

func createRecord(s Stream) kvrecord.Record {
	return blind(s, nil, kvrecord.Op{Code: kvlimits.OpCreate, Name: []byte(s.Name)})
}

func dropRecord(s Stream) kvrecord.Record {
	return blind(s, nil, kvrecord.Op{Code: kvlimits.OpDrop})
}

func grantRecord(s Stream, account AccountID, rights Rights) kvrecord.Record {
	return blind(s, nil, kvrecord.Op{Code: kvlimits.OpGrant, Account: account, Rights: uint8(rights)})
}

func revokeRecord(s Stream, account AccountID, rights Rights) kvrecord.Record {
	return blind(s, nil, kvrecord.Op{Code: kvlimits.OpRevoke, Account: account, Rights: uint8(rights)})
}

func setPublicRecord(s Stream, public bool) kvrecord.Record {
	return blind(s, nil, kvrecord.Op{Code: kvlimits.OpSetPublic, Public: public})
}

func putRecord(s Stream, key, value []byte) kvrecord.Record {
	return blind(s, []kvrecord.Write{{Key: key, Value: value}})
}

func deleteRecord(s Stream, key []byte) kvrecord.Record {
	return blind(s, []kvrecord.Write{{Delete: true, Key: key}})
}
