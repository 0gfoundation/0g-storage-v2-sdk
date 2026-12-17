package sdk

import (
	"context"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// ScanOptions bound a scan: [From, To) (nil To: to the end) or the keys with
// Prefix; at most Limit keys in all (0: every one), last first when Reverse;
// at commit At (0: the instance's applied number), or synced to the
// layout's last first when Fresh; PageSize keys per request (0, or above
// kvlimits.MaxScanLimit: that limit).
type ScanOptions struct {
	From, To []byte
	Prefix   []byte
	Limit    int
	Reverse  bool
	At       uint64
	Fresh    bool
	PageSize int
}

// Entry is one live key of a scan. Value is set when Inline; otherwise
// Iterator.Value reads it at the scan's commit.
type Entry struct {
	Key     []byte
	Version uint64
	Size    uint64
	Value   []byte
	Inline  bool
}

// Iterator walks a scan's keys, page by page, all at the first page's
// commit, so later commits never show in it. A page may come back empty
// with a cursor (the instance examined only deleted keys): the iterator
// carries on from the cursor.
type Iterator struct {
	ctx    context.Context
	c      *Client
	stream [16]byte
	o      ScanOptions

	at     uint64
	cursor []byte
	done   bool
	page   []Entry
	cur    Entry
	n      int
	err    error
	merge  *merger // a transaction's scan: its writes over the snapshot's keys
}

// Scan iterates stream's live keys in order.
func (c *Client) Scan(ctx context.Context, stream [16]byte, o ScanOptions) *Iterator {
	it := &Iterator{ctx: ctx, c: c, stream: stream, o: o, at: o.At}
	if o.Fresh {
		r := new(kvinstancev1.BeginResponse)
		if err := c.unary(ctx, kvinstancev1.Instance_Begin_FullMethodName, &kvinstancev1.BeginRequest{Fresh: true}, r); err != nil {
			it.err, it.done = err, true
			return it
		}
		it.at = r.Snapshot
	}
	return it
}

// Next moves to the next key, false at the end or on an error (Err).
func (it *Iterator) Next() bool {
	if it.err != nil || (it.o.Limit > 0 && it.n >= it.o.Limit) {
		return false
	}
	if it.merge != nil {
		e, ok, err := it.merge.next()
		if err != nil {
			it.err = err
		}
		if !ok {
			return false
		}
		it.cur = e
		it.n++
		return true
	}
	for len(it.page) == 0 {
		if it.done {
			return false
		}
		if err := it.fetch(); err != nil {
			it.err = err
			return false
		}
	}
	it.cur, it.page = it.page[0], it.page[1:]
	it.n++
	return true
}

// fetch reads the next page at the iterator's commit, asking for at most
// kvlimits.MaxScanLimit keys.
func (it *Iterator) fetch() error {
	limit := it.o.PageSize
	if it.o.Limit > 0 && (limit == 0 || limit > it.o.Limit-it.n) {
		limit = it.o.Limit - it.n
	}
	if limit <= 0 || limit > kvlimits.MaxScanLimit {
		limit = kvlimits.MaxScanLimit
	}
	resp := new(kvinstancev1.ScanResponse)
	req := &kvinstancev1.ScanRequest{Stream: it.stream[:], From: it.o.From, To: it.o.To,
		Prefix: it.o.Prefix, Limit: uint32(limit), Reverse: it.o.Reverse, At: it.at, Cursor: it.cursor}
	if err := it.c.unary(it.ctx, kvinstancev1.Instance_Scan_FullMethodName, req, resp); err != nil {
		return err
	}
	it.at, it.cursor, it.done = resp.At, resp.Cursor, len(resp.Cursor) == 0
	for _, e := range resp.Entries {
		v := e.Value
		if e.Inline && v == nil {
			v = []byte{}
		}
		it.page = append(it.page, Entry{Key: e.Key, Version: e.Version, Size: e.Size, Value: v, Inline: e.Inline})
	}
	return nil
}

// Entry is the current key.
func (it *Iterator) Entry() Entry { return it.cur }

// Value is the current key's value: inline, or read at the scan's commit.
func (it *Iterator) Value() ([]byte, error) {
	if it.cur.Inline {
		return it.cur.Value, nil
	}
	if it.cur.Version == 0 { // a transaction's own write from a reader
		return nil, errReaderWrite
	}
	v, err := it.c.Get(it.ctx, it.stream, it.cur.Key, At(it.at))
	return v.Value, err
}

// At is the commit the scan reads, known once the first page arrived.
func (it *Iterator) At() uint64 { return it.at }

// Err is the error that ended the iteration, if any.
func (it *Iterator) Err() error { return it.err }
