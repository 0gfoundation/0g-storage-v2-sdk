package sdk

import (
	"bytes"
	"context"
	"slices"
)

// Scan iterates stream's keys at the transaction's snapshot merged with its
// own buffered writes (puts added or replaced, deletes removed), and reads
// the whole stream: any later commit to it conflicts. The snapshot's keys
// are paged as the iteration goes, so a limit reads no more than it needs.
func (t *Txn) Scan(ctx context.Context, stream [16]byte, o ScanOptions) *Iterator {
	if t.done {
		return &Iterator{err: ErrTxnDone}
	}
	t.readsOf(stream).whole = true
	m := &merger{reverse: o.Reverse}
	deletes := 0
	for _, w := range t.writes {
		if w.stream != stream || !inRange(w.key, o) {
			continue
		}
		if w.del {
			deletes++
		}
		m.local = append(m.local, localWrite{del: w.del,
			entry: Entry{Key: w.key, Size: w.size, Value: w.value, Inline: w.r == nil}})
	}
	slices.SortFunc(m.local, func(a, b localWrite) int { return m.cmp(a.entry.Key, b.entry.Key) })
	if t.snapshot > 0 { // at commit 0 nothing exists; At(0) would mean the applied number
		page := o.PageSize
		if page == 0 && o.Limit > 0 {
			page = o.Limit + deletes // enough for the limit, even past every buffered delete
		}
		m.remote = t.c.Scan(ctx, stream, ScanOptions{From: o.From, To: o.To, Prefix: o.Prefix, Reverse: o.Reverse,
			At: t.snapshot, PageSize: page})
	}
	return &Iterator{ctx: ctx, c: t.c, stream: stream, o: ScanOptions{Limit: o.Limit}, at: t.snapshot, merge: m}
}

// localWrite is one of the transaction's buffered writes in a scan's range.
type localWrite struct {
	entry Entry
	del   bool
}

// merger yields the snapshot's keys (remote, paged) and the transaction's
// buffered writes (local, sorted) in the scan's order; a buffered write
// replaces or removes the snapshot's key of the same name.
type merger struct {
	remote  *Iterator
	local   []localWrite
	reverse bool
	held    bool // remote's current entry is still to be yielded
}

func (m *merger) cmp(a, b []byte) int {
	if m.reverse {
		return bytes.Compare(b, a)
	}
	return bytes.Compare(a, b)
}

// next is the next key, false at the end.
func (m *merger) next() (Entry, bool, error) {
	for {
		if !m.held && m.remote != nil {
			if m.remote.Next() {
				m.held = true
			} else if err := m.remote.Err(); err != nil {
				return Entry{}, false, err
			}
		}
		switch {
		case len(m.local) == 0 && !m.held:
			return Entry{}, false, nil
		case len(m.local) > 0 && (!m.held || m.cmp(m.local[0].entry.Key, m.remote.Entry().Key) <= 0):
			w := m.local[0]
			m.local = m.local[1:]
			if m.held && bytes.Equal(w.entry.Key, m.remote.Entry().Key) {
				m.held = false // the buffered write replaces or removes it
			}
			if w.del {
				continue
			}
			return w.entry, true, nil
		}
		m.held = false
		return m.remote.Entry(), true, nil
	}
}

// inRange reports whether key falls in o's range or prefix. An empty field
// is none, as on the wire, where proto3 cannot tell it from an unset one:
// the instance scans the same range.
func inRange(key []byte, o ScanOptions) bool {
	if len(o.Prefix) > 0 {
		return bytes.HasPrefix(key, o.Prefix)
	}
	return (len(o.From) == 0 || bytes.Compare(key, o.From) >= 0) && (len(o.To) == 0 || bytes.Compare(key, o.To) < 0)
}
