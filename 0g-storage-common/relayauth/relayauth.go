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
//	KVCall(address instance,string method,bytes32 bodyHash,uint64 signedAt)
//	Publish(bytes32 dataHash,uint64 signedAt)
//	PublishObject(bytes32 dataHash,uint64 signedAt)
//	Unpublish(bytes32 dataHash,uint64 signedAt)
//	EndReadGrants(bytes32 dataHash,uint64 signedAt)
//	Read(bytes32 dataHash,uint64 signedAt,uint64 expiresAt)
//	ReadObject(bytes32 objectId,uint64 signedAt,uint64 expiresAt)
//
// signed by the user's key as 65 bytes, R ‖ S ‖ V with V in {0, 1}. A
// HotDownload asks for a ticket to a paid download (hot-storage-design.md
// §3.1); it has a Delete's fields, so only the type hash tells the two apart.
// A Standing reads the standing of the signer's account and a List its files
// (storage-accounts-design.md §6): neither names content, so they too differ
// in their type hashes alone. A KVCall is one call to a guarded KV instance
// (kv-remote-access-design.md §4): the instance's operator address, the
// call's gRPC path and the SHA-256 of its first message; the instance
// verifies it and no relayer carries it. A Publish, a PublishObject and an
// Unpublish change a file's visibility, carried on SetFileVisibility, and an
// EndReadGrants ends the file's read grants signed so far, carried on
// EndReadGrants (private-reads-design.md §5.2, §8.4): each has a Delete's
// fields and its own type hash. A Read and a ReadObject are read grants
// (private-reads-design.md §6.1): bearer statements that let whoever holds one
// download a file, or an object and its pieces, until expiresAt. They travel
// as a layout.v1.ReadGrant and in URLs (grant.go), never as a
// RelayAuthorization. The encoder is hand-rolled: every type holds only static
// words, a KVCall's method hashed as EIP-712 hashes a string. The layout
// verifies the relayer's statements; the relayer checks them on arrival and
// carries them; the Go CLI and the e2e sign them.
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
	kvCallType   = "KVCall(address instance,string method,bytes32 bodyHash,uint64 signedAt)"

	publishType       = "Publish(bytes32 dataHash,uint64 signedAt)"
	publishObjectType = "PublishObject(bytes32 dataHash,uint64 signedAt)"
	unpublishType     = "Unpublish(bytes32 dataHash,uint64 signedAt)"
	endReadGrantsType = "EndReadGrants(bytes32 dataHash,uint64 signedAt)"
	readType          = "Read(bytes32 dataHash,uint64 signedAt,uint64 expiresAt)"
	readObjectType    = "ReadObject(bytes32 objectId,uint64 signedAt,uint64 expiresAt)"
)

// The type hashes and the hashed domain strings, computed once.
var (
	domainTypeHash   = crypto.Keccak256([]byte(domainType))
	uploadTypeHash   = crypto.Keccak256([]byte(uploadType))
	deleteTypeHash   = crypto.Keccak256([]byte(deleteType))
	hotTypeHash      = crypto.Keccak256([]byte(hotType))
	standingTypeHash = crypto.Keccak256([]byte(standingType))
	listTypeHash     = crypto.Keccak256([]byte(listType))
	kvCallTypeHash   = crypto.Keccak256([]byte(kvCallType))
	hashedName       = crypto.Keccak256([]byte(Name))
	hashedVersion    = crypto.Keccak256([]byte(Version))

	publishTypeHash       = crypto.Keccak256([]byte(publishType))
	publishObjectTypeHash = crypto.Keccak256([]byte(publishObjectType))
	unpublishTypeHash     = crypto.Keccak256([]byte(unpublishType))
	endReadGrantsTypeHash = crypto.Keccak256([]byte(endReadGrantsType))
	readTypeHash          = crypto.Keccak256([]byte(readType))
	readObjectTypeHash    = crypto.Keccak256([]byte(readObjectType))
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
	// KVCall covers one call to a guarded KV instance: its method and first
	// message, at that instance alone (kv-remote-access-design.md §4). It
	// never travels in a RelayAuthorization.
	KVCall
	// Publish covers SetFileVisibility{public: true, object: false}: the
	// file opens to every reader, billed to its account.
	Publish
	// PublishObject covers SetFileVisibility{public: true, object: true}:
	// the file opens as an object list, and the pieces it names with it.
	PublishObject
	// Unpublish covers SetFileVisibility{public: false}.
	Unpublish
	// EndReadGrants covers EndReadGrants: every read grant of the file
	// signed so far ends.
	EndReadGrants
	// Read is a read grant for one file's bytes, until its expiry. It never
	// travels in a RelayAuthorization.
	Read
	// ReadObject is a read grant for an object: its list file and the
	// pieces the list names. It never travels in a RelayAuthorization.
	ReadObject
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
	case KVCall:
		return "KVCall"
	case Publish:
		return "Publish"
	case PublishObject:
		return "PublishObject"
	case Unpublish:
		return "Unpublish"
	case EndReadGrants:
		return "EndReadGrants"
	case Read:
		return "Read"
	case ReadObject:
		return "ReadObject"
	}
	return fmt.Sprintf("Kind(%d)", int(k))
}

// namesContent reports whether k's statements name a data hash: every
// kind's but a Standing's, a List's and a KVCall's.
func (k Kind) namesContent() bool { return k != Standing && k != List && k != KVCall }

// Statement is what a user signs. DataHash is every content kind's (an
// Upload's, a Delete's, a HotDownload's, the visibility kinds' and a
// grant's, an object id for a ReadObject), FileSize an Upload's alone,
// ExpiresAt a grant's alone, and Instance, Method and BodyHash a KVCall's
// alone; what a kind does not take is zero.
type Statement struct {
	Kind     Kind
	DataHash common.Hash
	FileSize uint64
	// Instance is the KV instance's operator address, Method the call's full
	// gRPC path (/kvinstance.v1.Instance/Commit) and BodyHash the SHA-256 of
	// its first request message, as sent.
	Instance common.Address
	Method   string
	BodyHash common.Hash
	SignedAt uint64 // unix seconds
	// ExpiresAt is a Read's or a ReadObject's expiry, unix seconds.
	ExpiresAt uint64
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
	b := make([]byte, 0, 5*32)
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
	case Publish:
		b = append(b, publishTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
	case PublishObject:
		b = append(b, publishObjectTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
	case Unpublish:
		b = append(b, unpublishTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
	case EndReadGrants:
		b = append(b, endReadGrantsTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
	case Read:
		b = append(b, readTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
	case ReadObject:
		b = append(b, readObjectTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
	case Standing:
		b = append(b, standingTypeHash...)
	case List:
		b = append(b, listTypeHash...)
	case KVCall:
		b = append(b, kvCallTypeHash...)
		b = append(b, common.LeftPadBytes(s.Instance.Bytes(), 32)...)
		b = append(b, crypto.Keccak256([]byte(s.Method))...)
		b = append(b, s.BodyHash.Bytes()...)
	default:
		panic("relayauth: no statement of " + s.Kind.String())
	}
	b = appendUint(b, s.SignedAt)
	if s.Kind == Read || s.Kind == ReadObject {
		b = appendUint(b, s.ExpiresAt)
	}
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
// names its kind, and its signature. Nil is ErrMissing, and a KVCall or a
// read grant, which no relayer carries, ErrInvalid. A Standing or a List
// carrying a data hash or a file size is ErrInvalid, since neither names
// content; for every other kind, a data hash other than 32 bytes is. The
// signature is checked by Recover.
func FromProto(kind Kind, a *layoutv1.RelayAuthorization) (Statement, []byte, error) {
	if a == nil {
		return Statement{}, nil, ErrMissing
	}
	switch kind {
	case KVCall:
		return Statement{}, nil, fmt.Errorf("%w: a KVCall is never carried", ErrInvalid)
	case Read, ReadObject:
		return Statement{}, nil, fmt.Errorf("%w: a read grant is never carried", ErrInvalid)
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
// every kind that names content, the file size of an Upload alone. A KVCall
// or a read grant panics: no relayer carries one, so that is its caller's
// bug.
func (s Statement) Proto(sig []byte) *layoutv1.RelayAuthorization {
	switch s.Kind {
	case KVCall:
		panic("relayauth: a KVCall is never carried")
	case Read, ReadObject:
		panic("relayauth: a read grant is never carried")
	}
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
