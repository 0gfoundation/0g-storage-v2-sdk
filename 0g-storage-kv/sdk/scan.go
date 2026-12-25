package sdk

import (
	"context"
	"fmt"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// ScanOptions pick a scan's range, order, size and position.
type ScanOptions struct {
	From, To, Prefix []byte
	Limit            int // entries in all; 0: no limit
	Reverse          bool
	At               uint64 // 0: the stream's applied position, read from the first page
}

// Entry is a key's value at the scan's position. Version is the position of
// the record that wrote it.
type Entry struct {
	Key, Value []byte
	Version    uint64
}

// Iterator walks a scan page by page. Every page after the first, and every
// value a page leaves out, is asked at the first page's applied position, so
// the scan reads one state.
type Iterator struct {
	c    *Client
	ctx  context.Context
	s    Stream
	opts ScanOptions

	page    []*kvinstancev1.ScanEntry
	cursor  []byte
	asked   bool   // a page was asked
	at      uint64 // the position every page is asked at once known
	yielded int
	entry   Entry
	err     error
}

// Scan reads s's keys in opts' range, each page signed as a ZgKvRead over
// its own cursor. Nothing is asked until the first Next. A From, To or
// Prefix longer than kvlimits.MaxKeySize, which the node refuses, ends the
// scan before any call.
func (c *Client) Scan(ctx context.Context, s Stream, opts ScanOptions) *Iterator {
	it := &Iterator{c: c, ctx: ctx, s: s, opts: opts, at: opts.At}
	switch {
	case opts.Limit < 0:
		it.err = fmt.Errorf("kv: scan limit %d is negative", opts.Limit)
	case max(len(opts.From), len(opts.To), len(opts.Prefix)) > kvlimits.MaxKeySize:
		it.err = fmt.Errorf("kv: a scan bound longer than %d bytes", kvlimits.MaxKeySize)
	}
	return it
}

// Next moves to the next entry, asking the node for pages as needed. It
// answers false at the end of the scan or on an error, which Err returns.
func (it *Iterator) Next() bool {
	for it.err == nil {
		if it.opts.Limit > 0 && it.yielded == it.opts.Limit {
			return false
		}
		if len(it.page) > 0 {
			e := it.page[0]
			it.page = it.page[1:]
			it.entry = Entry{Key: e.GetKey(), Value: e.GetValue(), Version: e.GetVersion()}
			if e.GetValueOmitted() {
				if it.entry.Value, it.err = it.omitted(e.GetKey()); it.err != nil {
					return false
				}
			}
			it.yielded++
			return true
		}
		if it.asked && len(it.cursor) == 0 {
			return false
		}
		it.err = it.fetch()
	}
	return false
}

// fetch asks the next page: min(remaining, MaxScanLimit) entries from the
// cursor, at the pinned position.
func (it *Iterator) fetch() error {
	limit := uint32(kvlimits.MaxScanLimit)
	if rest := it.opts.Limit - it.yielded; it.opts.Limit > 0 && rest < kvlimits.MaxScanLimit {
		limit = uint32(rest)
	}
	o := it.opts
	auth, err := it.c.readAuth("Scan", it.s.ID, kvauth.ScanArgs(o.From, o.To, o.Prefix, limit, o.Reverse, it.cursor), it.at)
	if err != nil {
		return err
	}
	r, err := it.c.node.Scan(it.ctx, &kvinstancev1.ScanRequest{
		Stream: it.s.ID[:], From: o.From, To: o.To, Prefix: o.Prefix, Limit: limit,
		Reverse: o.Reverse, At: it.at, Cursor: it.cursor, Auth: auth,
	})
	if err != nil {
		return err
	}
	if len(r.GetCursor()) > kvlimits.MaxKeySize {
		return fmt.Errorf("kv: the node answered a %d-byte scan cursor, longer than a key", len(r.GetCursor()))
	}
	if !it.asked && it.at == 0 {
		it.at = r.GetApplied()
	}
	it.asked, it.page, it.cursor = true, r.GetEntries(), r.GetCursor()
	return nil
}

// omitted reads a value the page left out, by a Get at the scan's position.
func (it *Iterator) omitted(key []byte) ([]byte, error) {
	v, err := it.c.Get(it.ctx, it.s, key, ReadOptions{At: it.at})
	if err != nil {
		return nil, err
	}
	if !v.Found {
		return nil, fmt.Errorf("kv: the scanned key %x is not found at %d", key, it.at)
	}
	return v.Value, nil
}

// Entry is the entry Next moved to.
func (it *Iterator) Entry() Entry { return it.entry }

// Applied is the position the scan reads at, known after the first page:
// ScanOptions.At, or the first page's applied. A later page's applied is the
// node's position when it answered, which the scan does not read at.
func (it *Iterator) Applied() uint64 { return it.at }

// Err is the error that ended the scan, if any.
func (it *Iterator) Err() error { return it.err }
