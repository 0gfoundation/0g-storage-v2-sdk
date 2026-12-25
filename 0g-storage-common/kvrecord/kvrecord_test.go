package kvrecord

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
)

func n16(b byte) (n [16]byte) {
	for i := range n {
		n[i] = b
	}
	return n
}

func s32(b byte) (s [32]byte) {
	for i := range s {
		s[i] = b
	}
	return s
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// FM-04: the 76-byte header, big-endian, no padding, then the entries and
// the values.
func TestEncodeHeader(t *testing.T) {
	r := Record{Nonce: n16(0xaa), Stream: s32(0xbb), Snapshot: 7, Reads: [][]byte{[]byte("r")}, Writes: []Write{{Key: []byte("k"), Value: []byte("vv")}}}
	b, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]byte("ZGKV"), 0, 1, 0, 0)
	nonce, stream := n16(0xaa), s32(0xbb)
	want = append(append(want, nonce[:]...), stream[:]...)
	want = append(want, unhex(t, "0000000000000007"+"00000001"+"00000001"+"00000000")...)
	want = append(want, 0, 1, 'r')
	want = append(want, 1, 0, 1, 'k', 0, 0, 0, 2)
	want = append(want, "vv"...)
	if len(want) != 76+3+8+2 {
		t.Fatalf("the expected record is %d bytes", len(want))
	}
	if !bytes.Equal(b, want) {
		t.Fatalf("Encode = %x\nwant     %x", b, want)
	}
}

// FM-05: values follow the entries in write order; a delete's value length
// is 0.
func TestEncodeValuesInWriteOrder(t *testing.T) {
	r := Record{Writes: []Write{{Key: []byte("a"), Value: []byte("1")}, {Delete: true, Key: []byte("b")}, {Key: []byte("c"), Value: []byte("333")}}}
	b, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	entries := unhex(t, "010001"+"61"+"00000001"+"020001"+"62"+"00000000"+"010001"+"63"+"00000003")
	if got := b[76 : 76+len(entries)]; !bytes.Equal(got, entries) {
		t.Fatalf("entries = %x, want %x", got, entries)
	}
	if got := b[76+len(entries):]; string(got) != "1333" {
		t.Fatalf("values = %q, want 1333", got)
	}
}

// FM-09, FM-10: each op's body: CREATE name_len ‖ name, GRANT and REVOKE
// account ‖ rights, SET_PUBLIC one byte, DROP nothing.
func TestEncodeOps(t *testing.T) {
	acct := n16(0xcc)
	for name, c := range map[string]struct {
		op   Op
		body string
	}{
		"create":      {Op{Code: kvlimits.OpCreate, Name: []byte("s")}, "01" + "0001" + "73"},
		"grant":       {Op{Code: kvlimits.OpGrant, Account: acct, Rights: kvlimits.RightRead | kvlimits.RightWrite}, "02" + hex.EncodeToString(acct[:]) + "03"},
		"revoke":      {Op{Code: kvlimits.OpRevoke, Account: acct, Rights: kvlimits.RightAdmin}, "03" + hex.EncodeToString(acct[:]) + "04"},
		"set public":  {Op{Code: kvlimits.OpSetPublic, Public: true}, "0401"},
		"set private": {Op{Code: kvlimits.OpSetPublic}, "0400"},
		"drop":        {Op{Code: kvlimits.OpDrop}, "05"},
	} {
		b, err := Encode(Record{Ops: []Op{c.op}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := hex.EncodeToString(b[64:]); got != "00000000"+"00000000"+"00000001"+c.body {
			t.Errorf("%s: counts and op = %s, want counts 0/0/1 and %s", name, got, c.body)
		}
	}
}
