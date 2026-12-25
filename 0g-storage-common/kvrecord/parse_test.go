package kvrecord

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
)

// valid is a valid record: one read "r" and one put k=vv.
func valid() []byte {
	return encodeRaw(Record{Reads: [][]byte{[]byte("r")}, Writes: []Write{{Key: []byte("k"), Value: []byte("vv")}}})
}

// big is an otherwise valid record of n bytes: one put whose value fills it.
func big(n int) []byte {
	return encodeRaw(Record{Writes: []Write{{Key: []byte("k"), Value: make([]byte, n-kvlimits.HeaderSize-8)}}})
}

// set returns b with b[i] = v.
func set(b []byte, i int, v byte) []byte {
	b[i] = v
	return b
}

// counts is valid() with its header's counts replaced.
func counts(reads, writes, ops uint32) []byte {
	b := valid()
	binary.BigEndian.PutUint32(b[64:], reads)
	binary.BigEndian.PutUint32(b[68:], writes)
	binary.BigEndian.PutUint32(b[72:], ops)
	return b
}

// readsOnly is a record with a read and no write or op.
func readsOnly() []byte { return encodeRaw(Record{Reads: [][]byte{[]byte("r")}}) }

func assertIndex(t *testing.T, name string, b []byte, index uint32) {
	t.Helper()
	_, err := Parse(b)
	var inv *InvalidError
	if !errors.As(err, &inv) {
		t.Errorf("%s: Parse = %v, want an *InvalidError", name, err)
		return
	}
	if inv.Index != index {
		t.Errorf("%s: index %d, want %d", name, inv.Index, index)
	}
}

// FM-06: size, magic, version, flags and counts are whole-record errors.
func TestParseWhole(t *testing.T) {
	for name, b := range map[string][]byte{
		"75 bytes":      valid()[:75],
		"64MiB+1":       big(kvlimits.MaxRecord + 1),
		"magic":         set(valid(), 0, 'Y'),
		"version 2":     set(valid(), 5, 2),
		"version 256":   set(valid(), 4, 1),
		"flags":         set(valid(), 7, 1),
		"high flags":    set(valid(), 6, 1),
		"65537 entries": counts(1, 65536, 0),
		"2^32 overflow": counts(0xFFFFFFFF, 1, 0),
		"reads only":    readsOnly(),
		"trailing":      append(valid(), 0),
	} {
		assertIndex(t, name, b, kvlimits.WholeRecord)
	}
}

// FM-06: the header fields come back.
func TestParseHeader(t *testing.T) {
	want := Record{Nonce: n16(0xaa), Stream: s32(0xbb), Snapshot: kvlimits.Blind, Ops: []Op{{Code: kvlimits.OpDrop}}}
	r, err := Parse(encodeRaw(want))
	if err != nil {
		t.Fatal(err)
	}
	if r.Nonce != want.Nonce || r.Stream != want.Stream || r.Snapshot != want.Snapshot {
		t.Fatalf("Parse = %x %x %d, want %x %x %d", r.Nonce, r.Stream, r.Snapshot, want.Nonce, want.Stream, want.Snapshot)
	}
}

// assertValid fails unless Parse takes b.
func assertValid(t *testing.T, name string, b []byte) {
	t.Helper()
	if _, err := Parse(b); err != nil {
		t.Errorf("%s: %v", name, err)
	}
}

// FM-07: a read's empty, 1,025-byte or repeated key is that read's index;
// a 1,024-byte key is valid.
func TestParseReads(t *testing.T) {
	assertIndex(t, "empty", encodeRaw(Record{Reads: [][]byte{[]byte("a"), {}}, Writes: []Write{put}}), 1)
	assertIndex(t, "1,025 bytes", encodeRaw(Record{Reads: [][]byte{bytes.Repeat([]byte{7}, kvlimits.MaxKeySize+1)}, Writes: []Write{put}}), 0)
	assertIndex(t, "repeated", encodeRaw(Record{Reads: [][]byte{[]byte("a"), []byte("b"), []byte("a")}, Writes: []Write{put}}), 2)
	assertValid(t, "1,024 bytes", encodeRaw(Record{Reads: [][]byte{bytes.Repeat([]byte{7}, kvlimits.MaxKeySize)}, Writes: []Write{put}}))
}

// FM-08: a write's kind 3, bad key, repeated key, or delete with value
// length 1 is n_reads + j; a key once in the reads and once in the writes
// is valid.
func TestParseWrites(t *testing.T) {
	two := encodeRaw(Record{Reads: keys(1), Writes: []Write{{Key: []byte("a")}, {Key: []byte("b")}}})
	assertIndex(t, "kind 3", set(two, 76+4+8, 3), 2)
	assertIndex(t, "kind 0", set(encodeRaw(Record{Writes: []Write{put}}), 76, 0), 0)
	assertIndex(t, "empty key", encodeRaw(Record{Reads: keys(2), Writes: []Write{put, {Value: []byte("v")}}}), 3)
	assertIndex(t, "1,025 bytes", encodeRaw(Record{Writes: []Write{{Key: bytes.Repeat([]byte{7}, kvlimits.MaxKeySize+1)}}}), 0)
	assertIndex(t, "repeated", encodeRaw(Record{Reads: keys(1), Writes: []Write{put, {Delete: true, Key: []byte("k")}}}), 2)
	assertIndex(t, "delete, value length 1", encodeRaw(Record{Reads: keys(1), Writes: []Write{{Delete: true, Key: []byte("d"), Value: []byte("v")}}}), 1)
	assertValid(t, "read and write k", encodeRaw(Record{Reads: [][]byte{[]byte("k")}, Writes: []Write{put}}))
}

// FM-09: an unknown op, a CREATE's name of 0 or 257 bytes, GRANT or REVOKE
// rights 0 or 8, SET_PUBLIC 2: n_reads + n_writes + k. A 256-byte name and
// rights 7 are valid.
func TestParseOps(t *testing.T) {
	assertIndex(t, "op 6", encodeRaw(Record{Reads: keys(1), Writes: []Write{put}, Ops: []Op{grant, {Code: 6}}}), 3)
	assertIndex(t, "op 0", encodeRaw(Record{Writes: []Write{put}, Ops: []Op{{Code: 0}}}), 1)
	assertIndex(t, "name 0 bytes", encodeRaw(Record{Ops: []Op{{Code: kvlimits.OpCreate}}}), 0)
	assertIndex(t, "name 257 bytes", encodeRaw(Record{Ops: []Op{{Code: kvlimits.OpCreate, Name: bytes.Repeat([]byte{7}, kvlimits.MaxNameSize+1)}}}), 0)
	assertIndex(t, "grant rights 0", encodeRaw(Record{Writes: []Write{put}, Ops: []Op{{Code: kvlimits.OpGrant}}}), 1)
	assertIndex(t, "revoke rights 8", encodeRaw(Record{Reads: keys(1), Ops: []Op{grant, {Code: kvlimits.OpRevoke, Rights: 8}}}), 2)
	public := encodeRaw(Record{Reads: keys(1), Ops: []Op{grant, {Code: kvlimits.OpSetPublic, Public: true}}})
	assertIndex(t, "set public 2", set(public, len(public)-1, 2), 2)
	assertValid(t, "name 256 bytes", encodeRaw(Record{Ops: []Op{{Code: kvlimits.OpCreate, Name: bytes.Repeat([]byte{7}, kvlimits.MaxNameSize)}}}))
	assertValid(t, "rights 7", encodeRaw(Record{Ops: []Op{{Code: kvlimits.OpGrant, Rights: 7}, {Code: kvlimits.OpRevoke, Rights: 7}}}))
	assertValid(t, "set public, set private", encodeRaw(Record{Ops: []Op{{Code: kvlimits.OpSetPublic, Public: true}, {Code: kvlimits.OpSetPublic}}}))
}

// FM-10: a CREATE or DROP beside another entry is invalid at its own index;
// of two CREATEs the first, which is already not alone (designer's call 7).
func TestParseCreateAndDropAlone(t *testing.T) {
	assertIndex(t, "create by a read", encodeRaw(Record{Reads: keys(1), Ops: []Op{create}}), 1)
	assertIndex(t, "drop by a write", encodeRaw(Record{Writes: []Write{put}, Ops: []Op{{Code: kvlimits.OpDrop}}}), 1)
	assertIndex(t, "two creates", encodeRaw(Record{Ops: []Op{create, create}}), 0)
	assertIndex(t, "drop by a grant", encodeRaw(Record{Ops: []Op{grant, {Code: kvlimits.OpDrop}}}), 1)
	assertValid(t, "create alone", encodeRaw(Record{Ops: []Op{create}}))
	assertValid(t, "drop alone", encodeRaw(Record{Ops: []Op{{Code: kvlimits.OpDrop}}}))
}

// FM-11: an entry cut short, wherever, is invalid at its index.
func TestParseTruncatedEntry(t *testing.T) {
	reads := encodeRaw(Record{Reads: [][]byte{[]byte("r"), []byte("abcd")}, Writes: []Write{{Key: []byte("k")}}})
	assertIndex(t, "mid read key", reads[:76+3+4], 1)
	assertIndex(t, "mid read length", reads[:76+3+1], 1)
	assertIndex(t, "write missing", reads[:76+3+6], 2)
	assertIndex(t, "mid value length", reads[:76+3+6+6], 2)
	gr := encodeRaw(Record{Ops: []Op{grant}})
	assertIndex(t, "mid account", gr[:76+10], 0)
	assertIndex(t, "no rights", gr[:76+17], 0)
	assertIndex(t, "op missing", gr[:76], 0)
	sp := encodeRaw(Record{Ops: []Op{grant, {Code: kvlimits.OpSetPublic}}})
	assertIndex(t, "no public byte", sp[:len(sp)-1], 1)
	cr := encodeRaw(Record{Ops: []Op{create}})
	assertIndex(t, "mid name", cr[:len(cr)-1], 0)
}

// FM-11: a put whose value runs past the end is invalid at its write's
// index.
func TestParseValues(t *testing.T) {
	b := encodeRaw(Record{Reads: keys(1), Writes: []Write{{Key: []byte("a"), Value: []byte("1")}, {Delete: true, Key: []byte("d")}, {Key: []byte("b"), Value: []byte("22")}}})
	assertIndex(t, "one byte short", b[:len(b)-1], 3)
	assertIndex(t, "first value short", b[:len(b)-3], 1)
	huge := encodeRaw(Record{Writes: []Write{{Key: []byte("a")}}})
	binary.BigEndian.PutUint32(huge[len(huge)-4:], 0xFFFFFFFF)
	assertIndex(t, "length 2^32-1", huge, 0)
	assertIndex(t, "trailing byte", append(valid(), 0), kvlimits.WholeRecord)
	assertIndex(t, "trailing after an op", append(encodeRaw(Record{Ops: []Op{grant}}), 0), kvlimits.WholeRecord)
}

// FM-06 – FM-10: Parse gives every record Encode refuses the index Encode
// gives (designer's call 7).
func TestParseAgreesWithEncode(t *testing.T) {
	for name, c := range refusals() {
		assertIndex(t, name, encodeRaw(c.r), c.index)
	}
}

// roundTrip fails unless Encode takes r and Parse gives it back.
func roundTrip(t *testing.T, name string, r Record) {
	t.Helper()
	b, err := Encode(r)
	if err != nil {
		t.Fatalf("%s: Encode: %v", name, err)
	}
	got, err := Parse(b)
	if err != nil {
		t.Fatalf("%s: Parse: %v", name, err)
	}
	if !reflect.DeepEqual(got, r) {
		t.Fatalf("%s: Parse(Encode(r)) = %+v\nwant %+v", name, got, r)
	}
}

// FM-12: Parse(Encode(r)) == r for valid records, a key in the reads and in
// the writes and the maximal record (65,536 entries, 64 MiB) included.
func TestParseRoundTrip(t *testing.T) {
	acct := n16(0xcc)
	for name, r := range map[string]Record{
		"read and write k":       {Nonce: n16(1), Stream: s32(2), Snapshot: 9, Reads: [][]byte{[]byte("k")}, Writes: []Write{{Key: []byte("k"), Value: []byte("v")}}},
		"put, delete, empty put": {Snapshot: kvlimits.Blind, Writes: []Write{{Key: []byte("a"), Value: []byte("1")}, {Delete: true, Key: []byte("b")}, {Key: []byte("c")}}},
		"create":                 {Ops: []Op{{Code: kvlimits.OpCreate, Name: bytes.Repeat([]byte{0}, kvlimits.MaxNameSize)}}},
		"drop":                   {Ops: []Op{{Code: kvlimits.OpDrop}}},
		"rights and public": {Writes: []Write{put}, Ops: []Op{{Code: kvlimits.OpGrant, Account: acct, Rights: 7},
			{Code: kvlimits.OpRevoke, Account: acct, Rights: kvlimits.RightWrite}, {Code: kvlimits.OpSetPublic, Public: true}, {Code: kvlimits.OpSetPublic}}},
	} {
		roundTrip(t, name, r)
	}

	half := kvlimits.MaxEntries / 2
	maximal := Record{Reads: keys(half), Writes: make([]Write, half)}
	for j, k := range keys(half) {
		maximal.Writes[j] = Write{Key: k}
	}
	maximal.Writes[0].Value = make([]byte, kvlimits.MaxRecord-size(maximal))
	if size(maximal) != kvlimits.MaxRecord {
		t.Fatalf("the maximal record is %d bytes", size(maximal))
	}
	roundTrip(t, "maximal", maximal)

	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 500 {
		roundTrip(t, fmt.Sprintf("random %d", i), randomRecord(rng))
	}
}

// randomRecord is a valid record: CREATE alone, DROP alone, or up to six
// reads, writes and GRANT/REVOKE/SET_PUBLIC ops, with at least one write or
// op. Empty values are nil, as Parse gives them.
func randomRecord(rng *rand.Rand) Record {
	bytesN := func(n int) []byte {
		if n == 0 {
			return nil
		}
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		return b
	}
	key := func(i int) []byte { return append(fmt.Appendf(nil, "%d.", i), bytesN(rng.IntN(20))...) }
	var r Record
	copy(r.Nonce[:], bytesN(16))
	copy(r.Stream[:], bytesN(32))
	r.Snapshot = rng.Uint64()
	switch rng.IntN(8) {
	case 0:
		r.Ops = []Op{{Code: kvlimits.OpCreate, Name: bytesN(1 + rng.IntN(kvlimits.MaxNameSize))}}
		return r
	case 1:
		r.Ops = []Op{{Code: kvlimits.OpDrop}}
		return r
	}
	for i := range rng.IntN(7) {
		r.Reads = append(r.Reads, key(i))
	}
	for j := range rng.IntN(7) {
		if rng.IntN(3) == 0 {
			r.Writes = append(r.Writes, Write{Delete: true, Key: key(j)})
		} else {
			r.Writes = append(r.Writes, Write{Key: key(j), Value: bytesN(rng.IntN(64))})
		}
	}
	for range rng.IntN(4) {
		o := Op{Code: kvlimits.OpGrant + uint8(rng.IntN(3))}
		if o.Code == kvlimits.OpSetPublic {
			o.Public = rng.IntN(2) == 1
		} else {
			copy(o.Account[:], bytesN(16))
			o.Rights = 1 + uint8(rng.IntN(7))
		}
		r.Ops = append(r.Ops, o)
	}
	if len(r.Writes)+len(r.Ops) == 0 {
		r.Ops = []Op{{Code: kvlimits.OpSetPublic}}
	}
	return r
}

// FM-11, FM-12: every one-byte change of valid records parses without a
// panic to a record or to an index inside the record's entries or
// WholeRecord.
func TestParseMutations(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for range 32 {
		b, err := Encode(randomRecord(rng))
		if err != nil {
			t.Fatal(err)
		}
		for i := range b {
			for _, d := range []byte{1, 0x80, 0xFF} {
				m := bytes.Clone(b)
				m[i] ^= d
				_, err := Parse(m)
				if err == nil {
					continue
				}
				var inv *InvalidError
				if !errors.As(err, &inv) {
					t.Fatalf("byte %d ^ %#x: %v, want an *InvalidError", i, d, err)
				}
				n := uint64(binary.BigEndian.Uint32(m[64:])) + uint64(binary.BigEndian.Uint32(m[68:])) + uint64(binary.BigEndian.Uint32(m[72:]))
				if inv.Index != kvlimits.WholeRecord && uint64(inv.Index) >= n {
					t.Fatalf("byte %d ^ %#x: index %d of %d entries", i, d, inv.Index, n)
				}
			}
		}
	}
}
