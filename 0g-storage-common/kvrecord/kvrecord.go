// Package kvrecord is the KV record format K1: a 76-byte header (magic,
// version, flags, nonce, stream, snapshot, entry counts), the reads, writes
// and ops, then the puts' values in write order, all big-endian with no
// padding. Rust's kvrecord crate is held to the same bytes by kvrecord.json.
package kvrecord

import (
	"encoding/binary"
	"fmt"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
)

// Write is a put of Value at Key, or a delete of Key (Value empty).
type Write struct {
	Delete     bool
	Key, Value []byte
}

// Op is one op. Code is a kvlimits.Op* value; each code carries only its own
// fields: CREATE a Name, GRANT and REVOKE an Account and Rights, SET_PUBLIC
// Public, DROP none. Encode writes no other field.
type Op struct {
	Code    uint8
	Name    []byte
	Account [16]byte
	Rights  uint8
	Public  bool
}

// Record is one KV transaction on one stream.
type Record struct {
	Nonce    [16]byte
	Stream   [32]byte
	Snapshot uint64
	Reads    [][]byte
	Writes   []Write
	Ops      []Op
}

// InvalidError is an invalid record: Index is the entry at fault (reads,
// then writes, then ops, numbered from 0) or kvlimits.WholeRecord.
type InvalidError struct{ Index uint32 }

func (e *InvalidError) Error() string {
	if e.Index == kvlimits.WholeRecord {
		return "kvrecord: invalid record"
	}
	return fmt.Sprintf("kvrecord: invalid record at entry %d", e.Index)
}

// Encode returns r's bytes. It refuses what Parse refuses, with Parse's
// index: the size, the counts, then each entry in order.
func Encode(r Record) ([]byte, error) {
	if err := check(r); err != nil {
		return nil, err
	}
	return encodeRaw(r), nil
}

// size is r's encoded length.
func size(r Record) int {
	n := kvlimits.HeaderSize
	for _, k := range r.Reads {
		n += 2 + len(k)
	}
	for _, w := range r.Writes {
		n += 1 + 2 + len(w.Key) + 4 + len(w.Value)
	}
	for _, o := range r.Ops {
		n++
		switch o.Code {
		case kvlimits.OpCreate:
			n += 2 + len(o.Name)
		case kvlimits.OpGrant, kvlimits.OpRevoke:
			n += 16 + 1
		case kvlimits.OpSetPublic:
			n++
		}
	}
	return n
}

// encodeRaw writes r with no checks: a delete's Value is written like a
// put's, and an unknown op code with no body.
func encodeRaw(r Record) []byte {
	b := make([]byte, 0, size(r))
	b = append(b, kvlimits.Magic...)
	b = binary.BigEndian.AppendUint16(b, kvlimits.Version)
	b = binary.BigEndian.AppendUint16(b, 0)
	b = append(b, r.Nonce[:]...)
	b = append(b, r.Stream[:]...)
	b = binary.BigEndian.AppendUint64(b, r.Snapshot)
	b = binary.BigEndian.AppendUint32(b, uint32(len(r.Reads)))
	b = binary.BigEndian.AppendUint32(b, uint32(len(r.Writes)))
	b = binary.BigEndian.AppendUint32(b, uint32(len(r.Ops)))
	for _, k := range r.Reads {
		b = binary.BigEndian.AppendUint16(b, uint16(len(k)))
		b = append(b, k...)
	}
	for _, w := range r.Writes {
		kind := kvlimits.WritePut
		if w.Delete {
			kind = kvlimits.WriteDelete
		}
		b = append(b, kind)
		b = binary.BigEndian.AppendUint16(b, uint16(len(w.Key)))
		b = append(b, w.Key...)
		b = binary.BigEndian.AppendUint32(b, uint32(len(w.Value)))
	}
	for _, o := range r.Ops {
		b = append(b, o.Code)
		switch o.Code {
		case kvlimits.OpCreate:
			b = binary.BigEndian.AppendUint16(b, uint16(len(o.Name)))
			b = append(b, o.Name...)
		case kvlimits.OpGrant, kvlimits.OpRevoke:
			b = append(append(b, o.Account[:]...), o.Rights)
		case kvlimits.OpSetPublic:
			var p byte
			if o.Public {
				p = 1
			}
			b = append(b, p)
		}
	}
	for _, w := range r.Writes {
		b = append(b, w.Value...)
	}
	return b
}
