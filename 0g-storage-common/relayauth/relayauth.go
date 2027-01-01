// Package relayauth encodes, signs and verifies the statements a user signs
// for a relayer to carry (relayer-design.md §3): EIP-712 typed data, so a
// wallet can show what it signs,
//
//	EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)
//	  name "0G Storage", version "1", the chain's id, StoragePayouts
//	Upload(string owner,bytes label,bytes32 dataHash,uint64 fileSize,uint64 signedAt)
//	Delete(bytes label,bytes32 dataHash,uint64 signedAt)
//	HotDownload(bytes32 dataHash,uint64 signedAt)
//	Standing(uint64 signedAt)
//	List(uint64 signedAt)
//	Publish(bytes32 dataHash,string paidBy,uint64 signedAt)
//	PublishObject(bytes32 dataHash,string paidBy,uint64 signedAt)
//	Unpublish(bytes32 dataHash,uint64 signedAt)
//	EndReadGrants(bytes32 dataHash,uint64 signedAt)
//	Read(bytes32 dataHash,uint64 signedAt,uint64 expiresAt)
//	ReadObject(bytes32 objectId,uint64 signedAt,uint64 expiresAt)
//	GrantUpload(string grantee,bytes label,uint64 dailyByteCap,uint64 signedAt)
//	RevokeUpload(string grantee,bytes label,uint64 signedAt)
//	ListUploadGrants(uint64 signedAt)
//	ListUploads(bytes label,uint64 signedAt)
//	GrantLogReader(string reader,bytes label,uint64 signedAt)
//	RevokeLogReader(string reader,bytes label,uint64 signedAt)
//	ListLogReaders(uint64 signedAt)
//	PayForDownloads(string owner,bytes32 dataHash,bool object,uint64 signedAt)
//	StopPaying(string owner,bytes32 dataHash,uint64 signedAt)
//
// signed by the user's key as 65 bytes, R ‖ S ‖ V with V in {0, 1}. An
// Upload names the account that owns the file, "" for the signer's own, and
// the file's label, empty for none; a Delete names the label of the file it
// deletes. A HotDownload asks for a ticket to a paid download
// (hot-storage-design.md §3.1). A Standing reads the standing of the
// signer's account and a List its files (storage-accounts-design.md §6):
// neither names content, so they differ in their type hashes alone. A
// Publish, a PublishObject and an Unpublish change a file's visibility,
// carried on SetFileVisibility, and an EndReadGrants ends the file's read
// grants signed so far, carried on EndReadGrants (private-reads-design.md
// §5.2, §8.4). A Publish and a PublishObject name who pays for the file's
// downloads (paid-by-design.md §3): PaidByOwner, an account id, or "" for
// each reader; the other two have a HotDownload's fields and their own type
// hashes. A Read and a ReadObject are read grants (private-reads-design.md
// §6.1): bearer statements that let whoever holds one download a file, or an
// object and its pieces, until expiresAt. They travel as a
// layout.v1.ReadGrant and in URLs (grant.go), never as a RelayAuthorization.
// A GrantUpload lets the
// grantee account upload, under the label, files the signer's account owns
// and pays for, at most dailyByteCap bytes a UTC day (0 = uncapped); a
// RevokeUpload ends that grant; a ListUploadGrants reads the signer's
// account's grants, and so differs from a List in its type hash alone. A
// ListUploads pages the signer's account's uploads under the label, in
// position order; where it starts and how many it reads are unsigned, as
// they only choose a page. A GrantLogReader makes the reader account a log
// reader of the signer's account's label (kv-replay-design.md S6): its keys
// may list, settle and download the account's uploads of the label, billed
// to the account; a RevokeLogReader ends that, and a ListLogReaders reads
// the account's log readers. A log reader's reader travels as a grantee. A
// PayForDownloads agrees that the signer's account pays for the downloads of
// another account's public file, and with object of the pieces its list
// names (paid-by-design.md §4): the file's publisher sends it with the
// publish (payer.go), so no RelayAuthorization carries it. A StopPaying ends
// that agreement.
// The encoder is hand-rolled: every field is a static word but an owner, a
// payer, a grantee and a label, which are hashed as keccak256 of their
// bytes, as EIP-712 hashes a string and a bytes. The layout verifies the
// relayer's statements; the relayer checks them on arrival and carries them;
// the Go CLI and the e2e sign them.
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

// PaidByOwner is a publish's PaidBy for the file's own account, whichever
// that is: a signer need not know its account's id (paid-by-design.md §3).
const PaidByOwner = "owner"

const (
	domainType   = "EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"
	uploadType   = "Upload(string owner,bytes label,bytes32 dataHash,uint64 fileSize,uint64 signedAt)"
	deleteType   = "Delete(bytes label,bytes32 dataHash,uint64 signedAt)"
	hotType      = "HotDownload(bytes32 dataHash,uint64 signedAt)"
	standingType = "Standing(uint64 signedAt)"
	listType     = "List(uint64 signedAt)"

	publishType       = "Publish(bytes32 dataHash,string paidBy,uint64 signedAt)"
	publishObjectType = "PublishObject(bytes32 dataHash,string paidBy,uint64 signedAt)"
	unpublishType     = "Unpublish(bytes32 dataHash,uint64 signedAt)"
	endReadGrantsType = "EndReadGrants(bytes32 dataHash,uint64 signedAt)"
	readType          = "Read(bytes32 dataHash,uint64 signedAt,uint64 expiresAt)"
	readObjectType    = "ReadObject(bytes32 objectId,uint64 signedAt,uint64 expiresAt)"

	grantUploadType      = "GrantUpload(string grantee,bytes label,uint64 dailyByteCap,uint64 signedAt)"
	revokeUploadType     = "RevokeUpload(string grantee,bytes label,uint64 signedAt)"
	listUploadGrantsType = "ListUploadGrants(uint64 signedAt)"
	listUploadsType      = "ListUploads(bytes label,uint64 signedAt)"

	grantLogReaderType  = "GrantLogReader(string reader,bytes label,uint64 signedAt)"
	revokeLogReaderType = "RevokeLogReader(string reader,bytes label,uint64 signedAt)"
	listLogReadersType  = "ListLogReaders(uint64 signedAt)"

	payForDownloadsType = "PayForDownloads(string owner,bytes32 dataHash,bool object,uint64 signedAt)"
	stopPayingType      = "StopPaying(string owner,bytes32 dataHash,uint64 signedAt)"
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

	publishTypeHash       = crypto.Keccak256([]byte(publishType))
	publishObjectTypeHash = crypto.Keccak256([]byte(publishObjectType))
	unpublishTypeHash     = crypto.Keccak256([]byte(unpublishType))
	endReadGrantsTypeHash = crypto.Keccak256([]byte(endReadGrantsType))
	readTypeHash          = crypto.Keccak256([]byte(readType))
	readObjectTypeHash    = crypto.Keccak256([]byte(readObjectType))

	grantUploadTypeHash      = crypto.Keccak256([]byte(grantUploadType))
	revokeUploadTypeHash     = crypto.Keccak256([]byte(revokeUploadType))
	listUploadGrantsTypeHash = crypto.Keccak256([]byte(listUploadGrantsType))
	listUploadsTypeHash      = crypto.Keccak256([]byte(listUploadsType))

	grantLogReaderTypeHash  = crypto.Keccak256([]byte(grantLogReaderType))
	revokeLogReaderTypeHash = crypto.Keccak256([]byte(revokeLogReaderType))
	listLogReadersTypeHash  = crypto.Keccak256([]byte(listLogReadersType))

	payForDownloadsTypeHash = crypto.Keccak256([]byte(payForDownloadsType))
	stopPayingTypeHash      = crypto.Keccak256([]byte(stopPayingType))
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
	// Publish covers SetFileVisibility{public: true, object: false}: the
	// file opens to every reader, paid for as PaidBy says.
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
	// GrantUpload covers GrantUpload: the grantee may upload files the
	// signer's account owns, under the label, within the daily cap.
	GrantUpload
	// RevokeUpload covers RevokeUpload: the grant ends.
	RevokeUpload
	// ListUploadGrants covers ListUploadGrants: the grants of the signer's
	// account.
	ListUploadGrants
	// ListUploads covers ListUploads: the signer's account's uploads under
	// the label.
	ListUploads
	// GrantLogReader covers GrantLogReader: the reader account's keys may
	// read the signer's account's log of the label.
	GrantLogReader
	// RevokeLogReader covers RevokeLogReader: the log reader's grant ends.
	RevokeLogReader
	// ListLogReaders covers ListLogReaders: the log readers of the signer's
	// account.
	ListLogReaders
	// PayForDownloads is the signer's account's agreement to pay for the
	// downloads of Owner's file, or with Object of its object's pieces too.
	// It travels in a publish's payer fields, never in a RelayAuthorization.
	PayForDownloads
	// StopPaying covers StopPaying: the signer's account pays for the
	// downloads of Owner's file no more.
	StopPaying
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
	case GrantUpload:
		return "GrantUpload"
	case RevokeUpload:
		return "RevokeUpload"
	case ListUploadGrants:
		return "ListUploadGrants"
	case ListUploads:
		return "ListUploads"
	case GrantLogReader:
		return "GrantLogReader"
	case RevokeLogReader:
		return "RevokeLogReader"
	case ListLogReaders:
		return "ListLogReaders"
	case PayForDownloads:
		return "PayForDownloads"
	case StopPaying:
		return "StopPaying"
	}
	return fmt.Sprintf("Kind(%d)", int(k))
}

// namesContent reports whether k's statements name a data hash: every
// kind's but a Standing's, a List's, the grant kinds' and a ListUploads'.
func (k Kind) namesContent() bool {
	return k != Standing && k != List && k != ListUploadGrants && k != ListUploads && k != ListLogReaders && !k.takesGrantee()
}

// takesLabel reports whether k's statements name a label: an Upload's, a
// Delete's, a ListUploads' and every kind's that names a grantee.
func (k Kind) takesLabel() bool {
	return k == Upload || k == Delete || k == ListUploads || k.takesGrantee()
}

// carried reports whether a relayer carries k's statements in a
// RelayAuthorization: every kind's but a read grant's and an agreement's,
// which travel in fields of their own.
func (k Kind) carried() bool { return k != Read && k != ReadObject && k != PayForDownloads }

// takesOwner reports whether k's statements name the account that owns the
// file: an Upload's, a PayForDownloads' and a StopPaying's.
func (k Kind) takesOwner() bool { return k == Upload || k == PayForDownloads || k == StopPaying }

// takesPayer reports whether k's statements name who pays: a Publish's and a
// PublishObject's.
func (k Kind) takesPayer() bool { return k == Publish || k == PublishObject }

// takesGrantee reports whether k's statements name a grantee: a
// GrantUpload's, a RevokeUpload's, and a GrantLogReader's and a
// RevokeLogReader's, whose grantee is the reader.
func (k Kind) takesGrantee() bool {
	return k == GrantUpload || k == RevokeUpload || k.namesLogReader()
}

// namesLogReader reports whether k's statements name a log reader, which
// they need, and the one label it reads, never empty.
func (k Kind) namesLogReader() bool { return k == GrantLogReader || k == RevokeLogReader }

// Statement is what a user signs. DataHash is every content kind's (an
// Upload's, a Delete's, a HotDownload's, the visibility kinds', the payer's
// two and a read grant's, an object id for a ReadObject), Owner an Upload's
// and the payer's two, FileSize an Upload's alone, Label an Upload's, a
// Delete's, a ListUploads' and a grant's or a revoke's, PaidBy a Publish's and
// a PublishObject's, Object a PayForDownloads' alone, Grantee a grant's or a
// revoke's (a log reader's reader), DailyByteCap a GrantUpload's alone, and
// ExpiresAt a read grant's alone; what a kind does not take is zero.
type Statement struct {
	Kind Kind
	// Owner is the account the file belongs to, a lowercase UUID; an
	// Upload's may be "", the signer's own account.
	Owner string
	// Label is the file's opaque label; empty is none.
	Label    []byte
	DataHash common.Hash
	FileSize uint64
	SignedAt uint64 // unix seconds
	// ExpiresAt is a Read's or a ReadObject's expiry, unix seconds.
	ExpiresAt uint64
	// Grantee is the account an upload grant names, or a log-reader grant's
	// reader, a lowercase UUID.
	Grantee string
	// DailyByteCap is a GrantUpload's cap, bytes a UTC day; 0 is uncapped.
	DailyByteCap uint64
	// PaidBy is who pays for the downloads of the file a Publish or a
	// PublishObject opens: PaidByOwner, an account id, or "" for each reader.
	PaidBy string
	// Object is whether a PayForDownloads pays for the pieces the file, an
	// object's list, names too.
	Object bool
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
	b := make([]byte, 0, 6*32)
	switch s.Kind {
	case Upload:
		b = append(b, uploadTypeHash...)
		b = append(b, crypto.Keccak256([]byte(s.Owner))...)
		b = append(b, crypto.Keccak256(s.Label)...)
		b = append(b, s.DataHash.Bytes()...)
		b = appendUint(b, s.FileSize)
	case Delete:
		b = append(b, deleteTypeHash...)
		b = append(b, crypto.Keccak256(s.Label)...)
		b = append(b, s.DataHash.Bytes()...)
	case HotDownload:
		b = append(b, hotTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
	case Publish:
		b = append(b, publishTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
		b = append(b, crypto.Keccak256([]byte(s.PaidBy))...)
	case PublishObject:
		b = append(b, publishObjectTypeHash...)
		b = append(b, s.DataHash.Bytes()...)
		b = append(b, crypto.Keccak256([]byte(s.PaidBy))...)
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
	case GrantUpload:
		b = append(b, grantUploadTypeHash...)
		b = append(b, crypto.Keccak256([]byte(s.Grantee))...)
		b = append(b, crypto.Keccak256(s.Label)...)
		b = appendUint(b, s.DailyByteCap)
	case RevokeUpload:
		b = append(b, revokeUploadTypeHash...)
		b = append(b, crypto.Keccak256([]byte(s.Grantee))...)
		b = append(b, crypto.Keccak256(s.Label)...)
	case ListUploadGrants:
		b = append(b, listUploadGrantsTypeHash...)
	case ListUploads:
		b = append(b, listUploadsTypeHash...)
		b = append(b, crypto.Keccak256(s.Label)...)
	case GrantLogReader:
		b = append(b, grantLogReaderTypeHash...)
		b = append(b, crypto.Keccak256([]byte(s.Grantee))...)
		b = append(b, crypto.Keccak256(s.Label)...)
	case RevokeLogReader:
		b = append(b, revokeLogReaderTypeHash...)
		b = append(b, crypto.Keccak256([]byte(s.Grantee))...)
		b = append(b, crypto.Keccak256(s.Label)...)
	case ListLogReaders:
		b = append(b, listLogReadersTypeHash...)
	case PayForDownloads:
		b = append(b, payForDownloadsTypeHash...)
		b = append(b, crypto.Keccak256([]byte(s.Owner))...)
		b = append(b, s.DataHash.Bytes()...)
		if s.Object {
			b = appendUint(b, 1)
		} else {
			b = appendUint(b, 0)
		}
	case StopPaying:
		b = append(b, stopPayingTypeHash...)
		b = append(b, crypto.Keccak256([]byte(s.Owner))...)
		b = append(b, s.DataHash.Bytes()...)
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
	return SignDigest(d.Digest(s), key)
}

// SignDigest signs an EIP-712 digest with key: 65 bytes, R ‖ S ‖ V with V
// in {0, 1}.
func SignDigest(digest [32]byte, key *ecdsa.PrivateKey) ([]byte, error) {
	sig, err := crypto.Sign(digest[:], key)
	if err != nil {
		return nil, errors.New("relayauth: sign failed")
	}
	return sig, nil
}

// Recover returns the address that signed s under d, as RecoverDigest
// does.
func Recover(d Domain, s Statement, sig []byte) (common.Address, error) {
	return RecoverDigest(d.Digest(s), sig)
}

// RecoverDigest returns the address that signed digest. A signature that is
// not 65 bytes, has V outside {0, 1} (a wallet's 27 and 28 included: clients
// normalize them), or recovers to no key is ErrInvalid. A high-S signature is
// accepted, as bindings accept it: nothing keys on the signature's bytes.
func RecoverDigest(digest [32]byte, sig []byte) (common.Address, error) {
	if len(sig) != crypto.SignatureLength {
		return common.Address{}, fmt.Errorf("%w: a %d-byte signature", ErrInvalid, len(sig))
	}
	if sig[crypto.RecoveryIDOffset] > 1 {
		return common.Address{}, fmt.Errorf("%w: recovery id %d, want 0 or 1", ErrInvalid, sig[crypto.RecoveryIDOffset])
	}
	pub, err := crypto.SigToPub(digest[:], sig)
	if err != nil {
		return common.Address{}, fmt.Errorf("%w: the signature recovers to no key", ErrInvalid)
	}
	return crypto.PubkeyToAddress(*pub), nil
}

// FromProto reads the statement a carried authorization makes, as the RPC
// names its kind, and its signature. Nil is ErrMissing, and a read grant or
// an agreement to pay, which no relayer carries, ErrInvalid. An owner on any
// kind but an Upload and a StopPaying, a label on any kind but an Upload, a
// Delete, a ListUploads and a grant or a revoke, a payer on any but a
// Publish and a PublishObject, a grantee on any kind but a grant or a
// revoke, and a cap on any but a GrantUpload, is ErrInvalid: the signature
// covers none of them. A StopPaying without its owner, and a GrantLogReader
// or a RevokeLogReader without its reader or its label, is ErrInvalid. A
// Standing, a List, a grant kind, a list of grants or of log
// readers or a ListUploads carrying a data hash or a file size is
// ErrInvalid, since none names content; for every other kind, a data hash
// other than 32 bytes is. The signature is checked by Recover.
func FromProto(kind Kind, a *layoutv1.RelayAuthorization) (Statement, []byte, error) {
	if a == nil {
		return Statement{}, nil, ErrMissing
	}
	if !kind.carried() {
		return Statement{}, nil, fmt.Errorf("%w: a %s is never carried", ErrInvalid, kind)
	}
	switch {
	case a.GetOwner() != "" && !kind.takesOwner():
		return Statement{}, nil, fmt.Errorf("%w: a %s with an owner", ErrInvalid, kind)
	case a.GetOwner() == "" && kind == StopPaying:
		return Statement{}, nil, fmt.Errorf("%w: a %s without its owner", ErrInvalid, kind)
	case len(a.GetLabel()) != 0 && !kind.takesLabel():
		return Statement{}, nil, fmt.Errorf("%w: a %s with a label", ErrInvalid, kind)
	case a.GetPaidBy() != "" && !kind.takesPayer():
		return Statement{}, nil, fmt.Errorf("%w: a %s with a payer", ErrInvalid, kind)
	case a.GetGrantee() != "" && !kind.takesGrantee():
		return Statement{}, nil, fmt.Errorf("%w: a %s with a grantee", ErrInvalid, kind)
	case a.GetDailyByteCap() != 0 && kind != GrantUpload:
		return Statement{}, nil, fmt.Errorf("%w: a %s with a daily byte cap", ErrInvalid, kind)
	case kind.namesLogReader() && (a.GetGrantee() == "" || len(a.GetLabel()) == 0):
		return Statement{}, nil, fmt.Errorf("%w: a %s without its reader or its label", ErrInvalid, kind)
	}
	s := Statement{Kind: kind, SignedAt: a.GetSignedAt(), PaidBy: a.GetPaidBy(), Grantee: a.GetGrantee(), DailyByteCap: a.GetDailyByteCap()}
	if len(a.GetLabel()) != 0 {
		s.Label = a.GetLabel()
	}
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
	if kind.takesOwner() {
		s.Owner = a.GetOwner()
	}
	if kind == Upload {
		s.FileSize = a.GetFileSize()
	}
	return s, a.GetSignature(), nil
}

// Proto is s with its signature, as a relayer carries it: the data hash of
// every kind that names content, the owner of an Upload and a StopPaying, the
// file size of an Upload alone, the label of an Upload, a Delete, a
// ListUploads and a grant or a revoke, the payer of a Publish and a
// PublishObject, the grantee of a grant or a revoke and the cap of a
// GrantUpload alone. A read grant or an agreement panics: no relayer carries
// one, so that is its caller's bug.
func (s Statement) Proto(sig []byte) *layoutv1.RelayAuthorization {
	if !s.Kind.carried() {
		panic("relayauth: a " + s.Kind.String() + " is never carried")
	}
	a := &layoutv1.RelayAuthorization{SignedAt: s.SignedAt, Signature: sig}
	if s.Kind.namesContent() {
		a.DataHash = s.DataHash.Bytes()
	}
	if s.Kind.takesLabel() {
		a.Label = s.Label
	}
	if s.Kind.takesOwner() {
		a.Owner = s.Owner
	}
	if s.Kind == Upload {
		a.FileSize = s.FileSize
	}
	if s.Kind.takesPayer() {
		a.PaidBy = s.PaidBy
	}
	if s.Kind.takesGrantee() {
		a.Grantee = s.Grantee
	}
	if s.Kind == GrantUpload {
		a.DailyByteCap = s.DailyByteCap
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
