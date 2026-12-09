// Package relayauth encodes, signs and verifies the statements a user signs
// for a relayer to carry (relayer-design.md §3): EIP-712 typed data, so a
// wallet can show what it signs,
//
//	EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)
//	  name "0G Storage", version "1", the chain's id, StoragePayouts
//	Upload(bytes32 dataHash,uint64 fileSize,uint64 signedAt)
//	Delete(bytes32 dataHash,uint64 signedAt)
//	HotDownload(bytes32 dataHash,uint64 signedAt)
//	Standing(uint64 signedAt)
//	List(uint64 signedAt)
//
// signed by the user's key as 65 bytes, R ‖ S ‖ V with V in {0, 1}. A
// HotDownload asks for a ticket to a paid download (hot-storage-design.md
// §3.1); it has a Delete's fields, so only the type hash tells the two apart.
// A Standing reads the standing of the signer's account and a List its files
// (storage-accounts-design.md §6): neither names content, so they too differ
// in their type hashes alone. The encoder is hand-rolled: every type holds
// only static words. The layout verifies statements; the relayer checks them
// on arrival and carries them; the Go CLI and the e2e sign them.
package relayauth

import (
	"crypto/ecdsa"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// The domain's fixed strings.
const (
	Name    = "0G Storage"
	Version = "1"
)

const (
	domainType   = "EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"
	uploadType   = "Upload(bytes32 dataHash,uint64 fileSize,uint64 signedAt)"
	deleteType   = "Delete(bytes32 dataHash,uint64 signedAt)"
	hotType      = "HotDownload(bytes32 dataHash,uint64 signedAt)"
	standingType = "Standing(uint64 signedAt)"
	listType     = "List(uint64 signedAt)"
)

// The type hashes and the hashed domain strings, computed once.
var (
	domainTypeHash   = crypto.Keccak256([]byte(domainType))
	uploadTypeHash   = crypto.Keccak256([]byte(uploadType))
	deleteTypeHash   = crypto.Keccak256([]byte(deleteType))
	hotTypeHash      = crypto.Keccak256([]byte(hotType))
	standingTypeHash = crypto.Keccak256([]byte(standingType))
	listTypeHash     = crypto.Keccak256([]byte(listType))
	hashedName       = crypto.Keccak256([]byte(Name))
	hashedVersion    = crypto.Keccak256([]byte(Version))
)

// The reasons a statement is refused before its content is compared with a
// call: the layout answers them AUTHORIZATION_MISSING and
// AUTHORIZATION_INVALID.
var (
	ErrMissing = errors.New("relayauth: no authorization")
	ErrInvalid = errors.New("relayauth: invalid authorization")
)

// Domain binds a statement to one chain and one deployment.
type Domain struct {
	ChainID uint64
	// VerifyingContract is StoragePayouts, the deployment's anchor: a
	// statement made for another deployment never verifies
	// (storage-accounts-design.md §6).
	VerifyingContract common.Address
}

// Kind is which statement: the RPC decides it, never the statement.
type Kind int

const (
	// Upload covers every call of one upload: SubmitUpload, NextTokens and
	// CompleteUpload.
	Upload Kind = iota
	// Delete covers DeleteFile.
	Delete
	// HotDownload covers AuthorizeHotDownload: a ticket for a paid download
	// of the content, billed to the signer (hot-storage-design.md §3.1).
	HotDownload
	// Standing covers GetStanding: the standing of the signer's account,
	// which names the account and its money (storage-accounts-design.md §6).
	Standing
	// List covers ListFiles: the files of the signer's account.
	List
)

// String is the kind's EIP-712 type name; a kind relayauth does not know is
// Kind(n), never another's name.
func (k Kind) String() string {
	switch k {
	case Upload:
		return "Upload"
	case Delete:
		return "Delete"
	case HotDownload:
		return "HotDownload"
	case Standing:
		return "Standing"
	case List:
		return "List"
	}
	return fmt.Sprintf("Kind(%d)", int(k))
}

// namesContent reports whether k's statements name a data hash: every
// kind's but a Standing's and a List's.
func (k Kind) namesContent() bool { return k != Standing && k != List }

// Statement is what a user signs. DataHash is every kind's but a Standing's
// and a List's, which name no content, and FileSize is an Upload's alone;
// what a kind does not take is zero.
type Statement struct {
	Kind     Kind
	DataHash common.Hash
	FileSize uint64
	SignedAt uint64 // unix seconds
}

// Separator is the domain separator:
// keccak256(typeHash ‖ keccak256(name) ‖ keccak256(version) ‖ chainId ‖ verifyingContract).
func (d Domain) Separator() common.Hash {
	b := make([]byte, 0, 5*32)
	b = append(b, domainTypeHash...)
	b = append(b, hashedName...)
	b = append(b, hashedVersion...)
	b = appendUint(b, d.ChainID)
	b = append(b, common.LeftPadBytes(d.VerifyingContract.Bytes(), 32)...)
	return common.BytesToHash(crypto.Keccak256(b))
}

// StructHash is the statement's EIP-712 struct hash. A kind relayauth does
// not know panics: the RPC names the kind, so that is its caller's bug, and
// hashing it as any other statement would sign or verify the wrong one.
func (s Statement) StructHash() common.Hash {
	b := make([]byte, 0, 4*32)
	switch s.Kind {
	case Upload:
		b = append(b, uploadTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
		b = appendUint(b, s.FileSize)
	case Delete:
		b = append(b, deleteTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
	case HotDownload:
		b = append(b, hotTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
	case Standing:
		b = append(b, standingTypeHash...)
	case List:
		b = append(b, listTypeHash...)
	default:
		panic("relayauth: no statement of " + s.Kind.String())
	}
	b = appendUint(b, s.SignedAt)
	return common.BytesToHash(crypto.Keccak256(b))
}

// Digest is what is signed: keccak256(0x1901 ‖ separator ‖ structHash).
func (d Domain) Digest(s Statement) common.Hash {
	sep, sh := d.Separator(), s.StructHash()
	return common.BytesToHash(crypto.Keccak256([]byte{0x19, 0x01}, sep[:], sh[:]))
}

// Sign signs s under d with key, V in {0, 1}.
func Sign(d Domain, s Statement, key *ecdsa.PrivateKey) ([]byte, error) {
	digest := d.Digest(s)
	sig, err := crypto.Sign(digest[:], key)
	if err != nil {
		return nil, errors.New("relayauth: sign failed")
	}
	return sig, nil
}

// Recover returns the address that signed s under d. A signature that is not
// 65 bytes, has V outside {0, 1} (a wallet's 27 and 28 included: clients
// normalize them), or recovers to no key is ErrInvalid. A high-S signature is
// accepted, as bindings accept it: nothing keys on the signature's bytes.
func Recover(d Domain, s Statement, sig []byte) (common.Address, error) {
	if len(sig) != crypto.SignatureLength {
		return common.Address{}, fmt.Errorf("%w: a %d-byte signature", ErrInvalid, len(sig))
	}
	if sig[crypto.RecoveryIDOffset] > 1 {
		return common.Address{}, fmt.Errorf("%w: recovery id %d, want 0 or 1", ErrInvalid, sig[crypto.RecoveryIDOffset])
	}
	digest := d.Digest(s)
	pub, err := crypto.SigToPub(digest[:], sig)
	if err != nil {
		return common.Address{}, fmt.Errorf("%w: the signature recovers to no key", ErrInvalid)
	}
	return crypto.PubkeyToAddress(*pub), nil
}

// FromProto reads the statement a carried authorization makes, as the RPC
// names its kind, and its signature. Nil is ErrMissing. A Standing or a List
// carrying a data hash or a file size is ErrInvalid, since neither names
// content; for every other kind, a data hash other than 32 bytes is. The
// signature is checked by Recover.
func FromProto(kind Kind, a *layoutv1.RelayAuthorization) (Statement, []byte, error) {
	if a == nil {
		return Statement{}, nil, ErrMissing
	}
	s := Statement{Kind: kind, SignedAt: a.GetSignedAt()}
	if !kind.namesContent() {
		switch {
		case len(a.GetDataHash()) != 0:
			return Statement{}, nil, fmt.Errorf("%w: a %s with a data hash", ErrInvalid, kind)
		case a.GetFileSize() != 0:
			return Statement{}, nil, fmt.Errorf("%w: a %s with a file size", ErrInvalid, kind)
		}
		return s, a.GetSignature(), nil
	}
	if len(a.GetDataHash()) != common.HashLength {
		return Statement{}, nil, fmt.Errorf("%w: a %d-byte data hash", ErrInvalid, len(a.GetDataHash()))
	}
	s.DataHash = common.BytesToHash(a.GetDataHash())
	if kind == Upload {
		s.FileSize = a.GetFileSize()
	}
	return s, a.GetSignature(), nil
}

// Proto is s with its signature, as a relayer carries it: the data hash of
// every kind that names content, the file size of an Upload alone.
func (s Statement) Proto(sig []byte) *layoutv1.RelayAuthorization {
	a := &layoutv1.RelayAuthorization{SignedAt: s.SignedAt, Signature: sig}
	if s.Kind.namesContent() {
		a.DataHash = s.DataHash.Bytes()
	}
	if s.Kind == Upload {
		a.FileSize = s.FileSize
	}
	return a
}

// Within reports whether signedAt is at most window from now, either side:
// the freshness a statement needs where it arrives, AWS-style.
func Within(signedAt uint64, now time.Time, window time.Duration) bool {
	t := time.Unix(int64(min(signedAt, uint64(1)<<62)), 0)
	d := now.Sub(t)
	return d <= window && d >= -window
}

func appendUint(b []byte, v uint64) []byte {
	var w [32]byte
	binary.BigEndian.PutUint64(w[24:], v)
	return append(b, w[:]...)
}
