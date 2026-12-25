// Package kvauth encodes, signs and verifies the statements a client signs
// to call a KV node (K8): EIP-712 typed data in the KV domain,
//
//	EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)
//	  name "0G Storage KV", version "1", the relayer domain's chain and StoragePayouts
//	ZgKvRead(string method,bytes32 stream,bytes32 argsHash,uint64 at,uint64 issuedAt)
//	ZgKvOwner(string method,bytes16 owner,bytes32 argsHash,uint64 issuedAt)
//
// A ZgKvRead signs Get, Scan, Outcome and Stream; a ZgKvOwner signs Status,
// Deletable and Forget. method is the RPC name and argsHash the keccak256 of
// the call's other arguments (args.go). Signatures are 65 bytes, R ‖ S ‖ V.
package kvauth

import (
	"crypto/ecdsa"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// The domain's fixed strings.
const (
	Name    = "0G Storage KV"
	Version = "1"
)

const (
	domainType = "EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"
	readType   = "ZgKvRead(string method,bytes32 stream,bytes32 argsHash,uint64 at,uint64 issuedAt)"
	ownerType  = "ZgKvOwner(string method,bytes16 owner,bytes32 argsHash,uint64 issuedAt)"
)

// The type hashes and the hashed domain strings, computed once.
var (
	domainTypeHash = crypto.Keccak256([]byte(domainType))
	readTypeHash   = crypto.Keccak256([]byte(readType))
	ownerTypeHash  = crypto.Keccak256([]byte(ownerType))
	hashedName     = crypto.Keccak256([]byte(Name))
	hashedVersion  = crypto.Keccak256([]byte(Version))
)

// Domain binds a statement to one chain and one deployment. It has
// relayauth.Domain's fields in their order, so relayauth.Domain(d) converts.
type Domain struct {
	ChainID uint64
	// VerifyingContract is the deployment's StoragePayouts.
	VerifyingContract common.Address
}

// Testnet is the testnet's KV domain: relayauth's testnet chain and
// StoragePayouts.
func Testnet() Domain { return Domain(relayauth.Testnet()) }

// Separator is the domain separator:
// keccak256(typeHash ‖ keccak256(name) ‖ keccak256(version) ‖ chainId ‖ verifyingContract).
func (d Domain) Separator() [32]byte {
	b := make([]byte, 0, 5*32)
	b = append(b, domainTypeHash...)
	b = append(b, hashedName...)
	b = append(b, hashedVersion...)
	b = appendUint(b, d.ChainID)
	b = append(b, common.LeftPadBytes(d.VerifyingContract.Bytes(), 32)...)
	return crypto.Keccak256Hash(b)
}

// Read is a ZgKvRead: a call on one stream, read at At (0: the stream's
// applied position).
type Read struct {
	Method   string
	Stream   [32]byte
	ArgsHash [32]byte
	At       uint64
	IssuedAt uint64 // unix seconds
}

// Owner is a ZgKvOwner: a call on one owner's replica.
type Owner struct {
	Method   string
	Owner    [16]byte
	ArgsHash [32]byte
	IssuedAt uint64 // unix seconds
}

// StructHash is r's EIP-712 struct hash.
func (r Read) StructHash() [32]byte {
	b := make([]byte, 0, 6*32)
	b = append(b, readTypeHash...)
	b = append(b, crypto.Keccak256([]byte(r.Method))...)
	b = append(b, r.Stream[:]...)
	b = append(b, r.ArgsHash[:]...)
	b = appendUint(b, r.At)
	b = appendUint(b, r.IssuedAt)
	return crypto.Keccak256Hash(b)
}

// StructHash is o's EIP-712 struct hash: the bytes16 owner fills its word's
// first 16 bytes, zero-padded on the right.
func (o Owner) StructHash() [32]byte {
	b := make([]byte, 0, 5*32)
	b = append(b, ownerTypeHash...)
	b = append(b, crypto.Keccak256([]byte(o.Method))...)
	b = append(b, common.RightPadBytes(o.Owner[:], 32)...)
	b = append(b, o.ArgsHash[:]...)
	b = appendUint(b, o.IssuedAt)
	return crypto.Keccak256Hash(b)
}

// ReadDigest is what a ZgKvRead's signer signs:
// keccak256(0x1901 ‖ separator ‖ structHash).
func (d Domain) ReadDigest(r Read) [32]byte { return d.digest(r.StructHash()) }

// OwnerDigest is what a ZgKvOwner's signer signs.
func (d Domain) OwnerDigest(o Owner) [32]byte { return d.digest(o.StructHash()) }

func (d Domain) digest(structHash [32]byte) [32]byte {
	sep := d.Separator()
	return crypto.Keccak256Hash([]byte{0x19, 0x01}, sep[:], structHash[:])
}

// ErrInvalid is a signature that recovers no signer.
var ErrInvalid = errors.New("kvauth: invalid signature")

// SignRead signs r under d with key: 65 bytes, R ‖ S ‖ V with V in {0, 1}.
func SignRead(d Domain, r Read, key *ecdsa.PrivateKey) ([]byte, error) {
	return sign(d.ReadDigest(r), key)
}

// SignOwner signs o under d with key, as SignRead signs.
func SignOwner(d Domain, o Owner, key *ecdsa.PrivateKey) ([]byte, error) {
	return sign(d.OwnerDigest(o), key)
}

// RecoverRead returns the address that signed r under d. A signature that
// is not 65 bytes, has V outside {0, 1, 27, 28}, or recovers to no key is
// ErrInvalid; a high-S signature is accepted.
func RecoverRead(d Domain, r Read, sig []byte) (common.Address, error) {
	return recoverSigner(d.ReadDigest(r), sig)
}

// RecoverOwner returns the address that signed o under d, as RecoverRead
// does.
func RecoverOwner(d Domain, o Owner, sig []byte) (common.Address, error) {
	return recoverSigner(d.OwnerDigest(o), sig)
}

func sign(digest [32]byte, key *ecdsa.PrivateKey) ([]byte, error) {
	sig, err := crypto.Sign(digest[:], key)
	if err != nil {
		return nil, errors.New("kvauth: sign failed")
	}
	return sig, nil
}

func recoverSigner(digest [32]byte, sig []byte) (common.Address, error) {
	if len(sig) != crypto.SignatureLength {
		return common.Address{}, fmt.Errorf("%w: a %d-byte signature", ErrInvalid, len(sig))
	}
	v := sig[crypto.RecoveryIDOffset]
	if v == 27 || v == 28 {
		v -= 27
	}
	if v > 1 {
		return common.Address{}, fmt.Errorf("%w: recovery id %d", ErrInvalid, sig[crypto.RecoveryIDOffset])
	}
	norm := append(sig[:crypto.RecoveryIDOffset:crypto.RecoveryIDOffset], v)
	pub, err := crypto.SigToPub(digest[:], norm)
	if err != nil {
		return common.Address{}, fmt.Errorf("%w: the signature recovers to no key", ErrInvalid)
	}
	return crypto.PubkeyToAddress(*pub), nil
}

func appendUint(b []byte, v uint64) []byte {
	var w [32]byte
	binary.BigEndian.PutUint64(w[24:], v)
	return append(b, w[:]...)
}
