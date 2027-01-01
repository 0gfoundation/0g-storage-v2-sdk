package relayauth

import (
	"crypto/ecdsa"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// Payer is who a publish says pays for its file's downloads
// (paid-by-design.md §1): PaidByOwner, the file's account; "", the zero
// Payer, each reader for its own; or another account's id, with that
// account's agreement, a PayForDownloads one of its keys signed (§4).
type Payer struct {
	Account   string // PaidByOwner, "", or an account id, a lowercase UUID
	SignedAt  uint64 // another account's agreement's signedAt, unix seconds; else 0
	Signature []byte // and its signature, 65 bytes, R ‖ S ‖ V, V in {0, 1}; else nil
}

// Agree signs st, a PayForDownloads, under d with key, a key of the account
// payer: the agreement as the file's publisher needs it.
func Agree(d Domain, payer string, st Statement, key *ecdsa.PrivateKey) (Payer, error) {
	sig, err := Sign(d, st, key)
	if err != nil {
		return Payer{}, err
	}
	return Payer{Account: payer, SignedAt: st.SignedAt, Signature: sig}, nil
}

// String is p as the CLI prints and takes it, and the SDKs pass it on:
// "owner", nothing for each reader, or an agreement,
// "<account id>.<signedAt>.<signature, hex>".
func (p Payer) String() string {
	if len(p.Signature) == 0 {
		return p.Account
	}
	return p.Account + "." + strconv.FormatUint(p.SignedAt, 10) + "." + hex.EncodeToString(p.Signature)
}

// ParsePayer reads a payer as String writes it, strictly: any other
// spelling, a bare account id among them, which no publish takes without its
// agreement, is ErrInvalid. It checks the form alone, never the signature.
func ParsePayer(s string) (Payer, error) {
	if s == "" || s == PaidByOwner {
		return Payer{Account: s}, nil
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return Payer{}, fmt.Errorf("%w: a payer is %q, or another account's agreement, <account id>.<signedAt>.<signature>", ErrInvalid, PaidByOwner)
	}
	at, err := strconv.ParseUint(parts[1], 10, 64)
	sig, sigErr := hex.DecodeString(parts[2])
	id, ok := account.CanonicalID(parts[0])
	p := Payer{Account: id, SignedAt: at, Signature: sig}
	// Written back it is s itself: no sign, leading zero or capital.
	if !ok || err != nil || at == 0 || sigErr != nil || len(sig) != crypto.SignatureLength || p.String() != s {
		return Payer{}, fmt.Errorf("%w: %q is not an account's agreement to pay", ErrInvalid, s)
	}
	return p, nil
}
