package kvrecord

import (
	"bytes"
	"encoding/binary"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
)

// Parse reads a K1 record, checking in one pass: the size, magic, version,
// flags and counts (whole-record faults), then the reads, writes and ops in
// order, each fault at its entry's index, then the puts' values, then
// trailing bytes (designer's calls 7, 37). It refuses as *InvalidError.
func Parse(b []byte) (Record, error) {
	whole := &InvalidError{Index: kvlimits.WholeRecord}
	if len(b) < kvlimits.MinRecord || len(b) > kvlimits.MaxRecord ||
		string(b[:4]) != kvlimits.Magic ||
		binary.BigEndian.Uint16(b[4:]) != kvlimits.Version ||
		binary.BigEndian.Uint16(b[6:]) != 0 {
		return Record{}, whole
	}
	var r Record
	copy(r.Nonce[:], b[8:24])
	copy(r.Stream[:], b[24:56])
	r.Snapshot = binary.BigEndian.Uint64(b[56:])
	nr := uint64(binary.BigEndian.Uint32(b[64:]))
	nw := uint64(binary.BigEndian.Uint32(b[68:]))
	no := uint64(binary.BigEndian.Uint32(b[72:]))
	if nr+nw+no > kvlimits.MaxEntries || nw+no == 0 {
		return Record{}, whole
	}
	c := cursor{b: b[kvlimits.HeaderSize:]}
	vlens, err := entries(&c, &r, int(nr), int(nw), int(no))
	if err != nil {
		return Record{}, err
	}
	for j, n := range vlens {
		if uint64(n) > uint64(len(c.b)) {
			return Record{}, &InvalidError{Index: uint32(int(nr) + j)}
		}
		if n > 0 {
			r.Writes[j].Value = bytes.Clone(c.take(int(n)))
		}
	}
	if len(c.b) != 0 {
		return Record{}, whole
	}
	return r, nil
}

// entries reads the reads, writes and ops into r, each fault at its entry's
// index, and returns the writes' value lengths.
func entries(c *cursor, r *Record, nr, nw, no int) ([]uint32, error) {
	at := func(i int) error { return &InvalidError{Index: uint32(i)} }
	if nr > 0 {
		r.Reads = make([][]byte, nr)
	}
	seen := make(map[string]struct{}, nr)
	for i := range nr {
		k := c.take(c.u16())
		if _, dup := seen[string(k)]; c.short || dup || !keyOK(k) {
			return nil, at(i)
		}
		seen[string(k)] = struct{}{}
		r.Reads[i] = bytes.Clone(k)
	}
	if nw > 0 {
		r.Writes = make([]Write, nw)
	}
	vlens := make([]uint32, nw)
	clear(seen)
	for j := range nw {
		kind := c.u8()
		k := c.take(c.u16())
		vlens[j] = c.u32()
		_, dup := seen[string(k)]
		del := kind == kvlimits.WriteDelete
		if c.short || dup || !keyOK(k) || (kind != kvlimits.WritePut && !del) || (del && vlens[j] != 0) {
			return nil, at(nr + j)
		}
		seen[string(k)] = struct{}{}
		r.Writes[j] = Write{Delete: del, Key: bytes.Clone(k)}
	}
	if no > 0 {
		r.Ops = make([]Op, no)
	}
	for k := range no {
		o, ok := op(c)
		if !ok || !opOK(o, nr+nw+no) {
			return nil, at(nr + nw + k)
		}
		r.Ops[k] = o
	}
	return vlens, nil
}

// op reads one op; false if it is cut short or SET_PUBLIC's byte is not 0
// or 1. An unknown code reads no body, and opOK refuses it.
func op(c *cursor) (Op, bool) {
	o := Op{Code: c.u8()}
	switch o.Code {
	case kvlimits.OpCreate:
		o.Name = bytes.Clone(c.take(c.u16()))
	case kvlimits.OpGrant, kvlimits.OpRevoke:
		copy(o.Account[:], c.take(16))
		o.Rights = c.u8()
	case kvlimits.OpSetPublic:
		p := c.u8()
		if p > 1 {
			return o, false
		}
		o.Public = p == 1
	}
	return o, !c.short
}

// cursor reads big-endian fields off b. A read past the end sets short,
// after which every read yields zero values.
type cursor struct {
	b     []byte
	short bool
}

func (c *cursor) take(n int) []byte {
	if c.short || len(c.b) < n {
		c.short = true
		return nil
	}
	s := c.b[:n]
	c.b = c.b[n:]
	return s
}

func (c *cursor) u8() uint8 {
	if s := c.take(1); s != nil {
		return s[0]
	}
	return 0
}

func (c *cursor) u16() int {
	if s := c.take(2); s != nil {
		return int(binary.BigEndian.Uint16(s))
	}
	return 0
}

func (c *cursor) u32() uint32 {
	if s := c.take(4); s != nil {
		return binary.BigEndian.Uint32(s)
	}
	return 0
}
