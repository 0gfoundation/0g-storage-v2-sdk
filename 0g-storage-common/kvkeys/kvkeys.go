// Package kvkeys holds the KV identifiers Go and Rust share (kv.json holds
// them to each other): stream ids, account id text and the KV label.
package kvkeys

import (
	"encoding/hex"
	"errors"

	"github.com/ethereum/go-ethereum/crypto"
)

// Label is the upload label every KV record carries; KV nodes replay only
// an owner's uploads with this label.
const Label = "zg-kv"

// streamDomain separates stream ids from every other keccak256 preimage.
const streamDomain = "zg-kv-stream"

// StreamID is a stream's id: keccak256("zg-kv-stream" ‖ owner ‖ name), so
// two owners never collide and a name cannot be squatted.
func StreamID(owner [16]byte, name []byte) [32]byte {
	return crypto.Keccak256Hash([]byte(streamDomain), owner[:], name)
}

// accountTextLen is the canonical 8-4-4-4-12 UUID text's length.
const accountTextLen = 36

// errAccountText refuses every text but the canonical UUID form.
var errAccountText = errors.New("kvkeys: account id is not 8-4-4-4-12 hex UUID text")

// isHyphen reports whether the canonical text has a hyphen at index i.
func isHyphen(i int) bool { return i == 8 || i == 13 || i == 18 || i == 23 }

// ParseAccount parses an accountd account id: the canonical 8-4-4-4-12 UUID
// text, hex digits in either case. Braces, URNs and unhyphenated forms are
// refused.
func ParseAccount(s string) ([16]byte, error) {
	var a [16]byte
	if len(s) != accountTextLen {
		return a, errAccountText
	}
	digits := make([]byte, 0, 2*len(a))
	for i := 0; i < len(s); i++ {
		if isHyphen(i) {
			if s[i] != '-' {
				return a, errAccountText
			}
			continue
		}
		digits = append(digits, s[i])
	}
	if _, err := hex.Decode(a[:], digits); err != nil {
		return [16]byte{}, errAccountText
	}
	return a, nil
}

// FormatAccount renders an account id as lowercase 8-4-4-4-12 UUID text.
func FormatAccount(a [16]byte) string {
	h := hex.EncodeToString(a[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
