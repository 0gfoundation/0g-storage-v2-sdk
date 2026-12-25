package kvauth

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
)

// FM-15: each method's args hash is keccak256 of its big-endian arguments,
// lengths u16 (Forget's count u32).
func TestArgs(t *testing.T) {
	owner := [16]byte{0: 0x0a, 15: 0x0b}
	ownerHex := "0a00000000000000000000000000000b"
	for _, c := range []struct {
		name string
		got  [32]byte
		pre  string // the hashed bytes, hex
	}{
		{"get", GetArgs([]byte("k")), "0001" + "6b"},
		{"scan with empty bounds", ScanArgs(nil, nil, nil, 10, true, nil), "0000" + "0000" + "0000" + "0000000a" + "01" + "0000"},
		{"scan with bounds and a cursor", ScanArgs([]byte("a"), []byte("bc"), []byte("p"), 1000, false, []byte("cur")),
			"0001" + "61" + "0002" + "6263" + "0001" + "70" + "000003e8" + "00" + "0003" + "637572"},
		{"outcome", OutcomeArgs(owner, 7), ownerHex + "0000000000000007"},
		{"stream", StreamArgs(owner), ownerHex},
		{"status", StatusArgs(), ""},
		{"deletable", DeletableArgs(5, 100), "0000000000000005" + "00000064"},
		{"forget", ForgetArgs([]uint64{1, 2}), "00000002" + "0000000000000001" + "0000000000000002"},
		{"forget nothing", ForgetArgs(nil), "00000000"},
	} {
		pre, err := hex.DecodeString(c.pre)
		if err != nil {
			t.Fatal(err)
		}
		if want := crypto.Keccak256(pre); !bytes.Equal(c.got[:], want) {
			t.Errorf("%s: args hash %x, want keccak(%s) = %x", c.name, c.got, c.pre, want)
		}
	}
}

// FM-15: a length past u16 has no encoding; it is the caller's bug.
func TestArgsRefuseOversizeLengths(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("GetArgs of a 65536-byte key did not panic")
		}
	}()
	GetArgs(make([]byte, 1<<16))
}
