package relayauth

import (
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// A read grant's sizes and its longest life (private-reads-design.md §6.1).
const (
	// GrantSize is a grant's bytes: type (1) ‖ hash (32) ‖ signedAt (8) ‖
	// expiresAt (8) ‖ signature (65).
	GrantSize = 114
	// GrantEncodedLen is its unpadded base64url length.
	GrantEncodedLen = 152
	// MaxGrantLife is the longest a grant may live, from its signedAt to
	// its expiresAt: [read] grant_max_secs's default and ceiling, and the
	// SDKs' bound on a share.
	MaxGrantLife = 7 * 24 * time.Hour
)

// ErrGrantExpired is a grant past its expiresAt: the layout answers it
// READ_GRANT_EXPIRED, and every other grant failure READ_GRANT_INVALID.
var ErrGrantExpired = errors.New("relayauth: read grant expired")

// The grant's type byte.
const (
	grantRead       = 1
	grantReadObject = 2
)

// Grant is a signed Read or ReadObject statement: a bearer token that lets
// whoever holds it download one file, or an object and its pieces, until
// ExpiresAt, billed to the signer's account. It names no reader.
type Grant struct {
	Object    bool        // a ReadObject; false: a Read
	Hash      common.Hash // the file's data hash, or the object id
	SignedAt  uint64      // unix seconds
	ExpiresAt uint64      // unix seconds
	Signature []byte      // 65 bytes, R ‖ S ‖ V, V in {0, 1}
}

// SignGrant signs a Read (object false) or a ReadObject grant for hash
// under d with key.
func SignGrant(d Domain, object bool, hash common.Hash, signedAt, expiresAt uint64, key *ecdsa.PrivateKey) (Grant, error) {
	g := Grant{Object: object, Hash: hash, SignedAt: signedAt, ExpiresAt: expiresAt}
	sig, err := Sign(d, g.Statement(), key)
	if err != nil {
		return Grant{}, err
	}
	g.Signature = sig
	return g, nil
}

// Statement is the statement g's signature covers.
func (g Grant) Statement() Statement {
	k := Read
	if g.Object {
		k = ReadObject
	}
	return Statement{Kind: k, DataHash: g.Hash, SignedAt: g.SignedAt, ExpiresAt: g.ExpiresAt}
}

// Encode is g as URLs, the CLI and the SDKs carry it: its 114 bytes,
// integers big-endian, in base64url without padding.
func (g Grant) Encode() string {
	b := make([]byte, 0, GrantSize)
	if g.Object {
		b = append(b, grantReadObject)
	} else {
		b = append(b, grantRead)
	}
	b = append(b, g.Hash[:]...)
	b = binary.BigEndian.AppendUint64(b, g.SignedAt)
	b = binary.BigEndian.AppendUint64(b, g.ExpiresAt)
	b = append(b, g.Signature...)
	return base64.RawURLEncoding.EncodeToString(b)
}

// ParseGrant reads an encoded grant, strictly: any length but 152, any
// character outside the base64url alphabet (padding, the standard
// alphabet's + and /, a pasted space or newline), non-canonical trailing
// bits and a type other than 1 or 2 are ErrInvalid. The signature's V is
// left to Signer.
func ParseGrant(s string) (Grant, error) {
	if len(s) != GrantEncodedLen {
		return Grant{}, fmt.Errorf("%w: a %d-character grant, want %d", ErrInvalid, len(s), GrantEncodedLen)
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !('A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return Grant{}, fmt.Errorf("%w: a grant holds %q", ErrInvalid, c)
		}
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != GrantSize {
		return Grant{}, fmt.Errorf("%w: a grant that is not %d bytes of base64url", ErrInvalid, GrantSize)
	}
	g := Grant{
		Hash:      common.BytesToHash(b[1:33]),
		SignedAt:  binary.BigEndian.Uint64(b[33:41]),
		ExpiresAt: binary.BigEndian.Uint64(b[41:49]),
		Signature: b[49:],
	}
	switch b[0] {
	case grantRead:
	case grantReadObject:
		g.Object = true
	default:
		return Grant{}, fmt.Errorf("%w: grant type %d", ErrInvalid, b[0])
	}
	return g, nil
}

// GrantFromProto reads a grant as the layout receives it. No message, a hash
// other than 32 bytes and a signature other than 65 are ErrInvalid; the
// signature's V is left to Signer.
func GrantFromProto(p *layoutv1.ReadGrant) (Grant, error) {
	switch {
	case p == nil:
		return Grant{}, fmt.Errorf("%w: no read grant", ErrInvalid)
	case len(p.GetDataHash()) != common.HashLength:
		return Grant{}, fmt.Errorf("%w: a %d-byte grant hash", ErrInvalid, len(p.GetDataHash()))
	case len(p.GetSignature()) != crypto.SignatureLength:
		return Grant{}, fmt.Errorf("%w: a %d-byte grant signature", ErrInvalid, len(p.GetSignature()))
	}
	return Grant{
		Object:    p.GetObject(),
		Hash:      common.BytesToHash(p.GetDataHash()),
		SignedAt:  p.GetSignedAt(),
		ExpiresAt: p.GetExpiresAt(),
		Signature: p.GetSignature(),
	}, nil
}

// Proto is g as a layout.v1.ReadGrant.
func (g Grant) Proto() *layoutv1.ReadGrant {
	return &layoutv1.ReadGrant{
		DataHash:  g.Hash.Bytes(),
		SignedAt:  g.SignedAt,
		ExpiresAt: g.ExpiresAt,
		Signature: g.Signature,
		Object:    g.Object,
	}
}

// Signer is the address that signed g under d, as Recover finds it: a
// signature that does not recover is ErrInvalid.
func (g Grant) Signer(d Domain) (common.Address, error) {
	return Recover(d, g.Statement(), g.Signature)
}

// Check runs the grant's token checks 3 and 4 (private-reads-design.md
// §6.2) at now: past ExpiresAt is ErrGrantExpired; signed more than window
// ahead of now, signed after it expires, or living longer than maxLife is
// ErrInvalid. Expiry is checked first.
func (g Grant) Check(now time.Time, window, maxLife time.Duration) error {
	if g.Expired(now) {
		return ErrGrantExpired
	}
	n := uint64(max(now.Unix(), 0))
	switch {
	case g.SignedAt > n+uint64(window/time.Second):
		return fmt.Errorf("%w: a grant signed at %d, past the window from %d", ErrInvalid, g.SignedAt, n)
	case g.SignedAt > g.ExpiresAt:
		return fmt.Errorf("%w: a grant signed at %d after its expiry %d", ErrInvalid, g.SignedAt, g.ExpiresAt)
	case g.ExpiresAt-g.SignedAt > uint64(maxLife/time.Second):
		return fmt.Errorf("%w: a grant living %d s, more than %s", ErrInvalid, g.ExpiresAt-g.SignedAt, maxLife)
	}
	return nil
}

// Expired reports whether now is past g's ExpiresAt.
func (g Grant) Expired(now time.Time) bool {
	return uint64(max(now.Unix(), 0)) > g.ExpiresAt
}
