package kvkeys_test

import (
	"testing"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"
)

// FM-01: a stream id is keccak256("zg-kv-stream" ‖ owner[16] ‖ name).
func TestStreamID(t *testing.T) {
	owner := [16]byte{0x01, 0x93, 0x8a, 0x8e, 0, 0, 0x70, 0, 0x80, 0, 0, 0, 0, 0, 0, 0x01}
	want := [32]byte(crypto.Keccak256Hash([]byte("zg-kv-stream"), owner[:], []byte("orders")))
	if got := kvkeys.StreamID(owner, []byte("orders")); got != want {
		t.Fatalf("%x, want %x", got, want)
	}
	if kvkeys.StreamID(owner, []byte("a")) == kvkeys.StreamID([16]byte{}, []byte("a")) {
		t.Fatal("owners collide")
	}
}

// FM-17 (Go side): the label every KV upload carries.
func TestLabel(t *testing.T) {
	if kvkeys.Label != "zg-kv" {
		t.Fatalf("Label = %q", kvkeys.Label)
	}
}

// FM-02: account ids parse in either case and render lowercase; anything
// else is refused.
func TestAccountText(t *testing.T) {
	want := [16]byte{0x01, 0x93, 0x8a, 0x8e, 0, 0, 0x70, 0, 0x80, 0, 0, 0, 0, 0, 0, 0x0a}
	for _, s := range []string{"01938A8E-0000-7000-8000-00000000000A", "01938a8e-0000-7000-8000-00000000000a"} {
		a, err := kvkeys.ParseAccount(s)
		if err != nil {
			t.Fatalf("ParseAccount(%q): %v", s, err)
		}
		if a != want {
			t.Fatalf("ParseAccount(%q) = %x, want %x", s, a, want)
		}
		if got := kvkeys.FormatAccount(a); got != "01938a8e-0000-7000-8000-00000000000a" {
			t.Fatalf("FormatAccount = %q", got)
		}
	}
	for _, s := range []string{
		"",
		"01938a8e 0000 7000 8000 00000000000a",
		"01938a8e00007000800000000000000a",
		"{01938a8e-0000-7000-8000-00000000000a}",
		"01938a8e-0000-7000-8000-00000000000",
		"01938a8e-0000-7000-8000-00000000000a0",
		"01938a8e-0000-7000-8000-00000000000g",
		"01938a8e0-000-7000-8000-00000000000a",
		"01938a8e-0000-7000-80000-0000000000a",
		"urn:uuid:01938a8e-0000-7000-8000-00000000000a",
	} {
		if a, err := kvkeys.ParseAccount(s); err == nil {
			t.Errorf("ParseAccount(%q) = %x, want an error", s, a)
		}
	}
}
