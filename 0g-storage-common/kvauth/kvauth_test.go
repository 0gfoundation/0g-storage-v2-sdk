package kvauth

import (
	"bytes"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

var (
	testOwner = [16]byte{15: 1}
	testRead  = Read{Method: "Get", Stream: [32]byte{0: 0xaa, 31: 0xbb}, ArgsHash: [32]byte{0: 1, 31: 2}, At: 7, IssuedAt: 1_766_000_000}
	testOwn   = Owner{Method: "Status", Owner: testOwner, ArgsHash: [32]byte{0: 3, 31: 4}, IssuedAt: 1_766_000_000}
)

func keccak(s string) []byte { return crypto.Keccak256([]byte(s)) }

func word(v uint64) []byte { return common.LeftPadBytes(new(big.Int).SetUint64(v).Bytes(), 32) }

// FM-13: the type strings and the domain separator.
func TestTypes(t *testing.T) {
	if got, want := readTypeHash, keccak("ZgKvRead(string method,bytes32 stream,bytes32 argsHash,uint64 at,uint64 issuedAt)"); !bytes.Equal(got, want) {
		t.Errorf("ZgKvRead type hash = %x, want %x", got, want)
	}
	if got, want := ownerTypeHash, keccak("ZgKvOwner(string method,bytes16 owner,bytes32 argsHash,uint64 issuedAt)"); !bytes.Equal(got, want) {
		t.Errorf("ZgKvOwner type hash = %x, want %x", got, want)
	}
	if Name != "0G Storage KV" || Version != "1" {
		t.Errorf("domain strings %q %q, want %q %q", Name, Version, "0G Storage KV", "1")
	}
	d := Testnet()
	if relayauth.Domain(d) != relayauth.Testnet() {
		t.Errorf("Testnet() = %+v, want relayauth's %+v", d, relayauth.Testnet())
	}
	var pre []byte
	pre = append(pre, keccak("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)")...)
	pre = append(pre, keccak("0G Storage KV")...)
	pre = append(pre, keccak("1")...)
	pre = append(pre, word(16602)...)
	pre = append(pre, common.LeftPadBytes(common.HexToAddress(relayauth.TestnetStoragePayouts).Bytes(), 32)...)
	if got, want := d.Separator(), crypto.Keccak256(pre); !bytes.Equal(got[:], want) {
		t.Errorf("testnet separator = %x, want %x", got, want)
	}
}

// FM-14: bytes16 owner is left-aligned in its 32-byte word; string method is
// keccak'd.
func TestTypesOwnerIsLeftAligned(t *testing.T) {
	var pre []byte
	pre = append(pre, ownerTypeHash...)
	pre = append(pre, keccak("Status")...)
	pre = append(pre, testOwner[:]...)
	pre = append(pre, make([]byte, 16)...)
	pre = append(pre, testOwn.ArgsHash[:]...)
	pre = append(pre, word(testOwn.IssuedAt)...)
	if got, want := testOwn.StructHash(), crypto.Keccak256(pre); !bytes.Equal(got[:], want) {
		t.Errorf("ZgKvOwner struct hash = %x, want %x", got, want)
	}
	pre = pre[:0]
	pre = append(pre, readTypeHash...)
	pre = append(pre, keccak("Get")...)
	pre = append(pre, testRead.Stream[:]...)
	pre = append(pre, testRead.ArgsHash[:]...)
	pre = append(pre, word(testRead.At)...)
	pre = append(pre, word(testRead.IssuedAt)...)
	if got, want := testRead.StructHash(), crypto.Keccak256(pre); !bytes.Equal(got[:], want) {
		t.Errorf("ZgKvRead struct hash = %x, want %x", got, want)
	}
}

// FM-13, FM-14: both digests are EIP-712's, computed as a wallet computes
// them.
func TestTypesDigestsAreEIP712(t *testing.T) {
	d := Testnet()
	typed := func(primary string, fields []apitypes.Type, msg apitypes.TypedDataMessage) []byte {
		td := apitypes.TypedData{
			Types: apitypes.Types{
				"EIP712Domain": {
					{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
					{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
				},
				primary: fields,
			},
			PrimaryType: primary,
			Domain: apitypes.TypedDataDomain{
				Name: Name, Version: Version,
				ChainId:           (*math.HexOrDecimal256)(new(big.Int).SetUint64(d.ChainID)),
				VerifyingContract: d.VerifyingContract.Hex(),
			},
			Message: msg,
		}
		h, _, err := apitypes.TypedDataAndHash(td)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	want := typed("ZgKvRead", []apitypes.Type{
		{Name: "method", Type: "string"}, {Name: "stream", Type: "bytes32"}, {Name: "argsHash", Type: "bytes32"},
		{Name: "at", Type: "uint64"}, {Name: "issuedAt", Type: "uint64"},
	}, apitypes.TypedDataMessage{
		"method": testRead.Method, "stream": hexutil.Encode(testRead.Stream[:]), "argsHash": hexutil.Encode(testRead.ArgsHash[:]),
		"at": new(big.Int).SetUint64(testRead.At), "issuedAt": new(big.Int).SetUint64(testRead.IssuedAt),
	})
	if got := d.ReadDigest(testRead); !bytes.Equal(got[:], want) {
		t.Errorf("ZgKvRead digest = %x, want EIP-712's %x", got, want)
	}
	want = typed("ZgKvOwner", []apitypes.Type{
		{Name: "method", Type: "string"}, {Name: "owner", Type: "bytes16"}, {Name: "argsHash", Type: "bytes32"},
		{Name: "issuedAt", Type: "uint64"},
	}, apitypes.TypedDataMessage{
		"method": testOwn.Method, "owner": hexutil.Encode(testOwn.Owner[:]), "argsHash": hexutil.Encode(testOwn.ArgsHash[:]),
		"issuedAt": new(big.Int).SetUint64(testOwn.IssuedAt),
	})
	if got := d.OwnerDigest(testOwn); !bytes.Equal(got[:], want) {
		t.Errorf("ZgKvOwner digest = %x, want EIP-712's %x", got, want)
	}
	other := Domain{ChainID: d.ChainID + 1, VerifyingContract: d.VerifyingContract}
	if other.ReadDigest(testRead) == d.ReadDigest(testRead) || other.OwnerDigest(testOwn) == d.OwnerDigest(testOwn) {
		t.Error("a digest does not depend on the chain id")
	}
}

// FM-16: a key signs a Read and an Owner; each recovers to the key's address
// with V 0/1 and 27/28; V 29, a 64-byte signature, and a changed method or
// args hash recover another address or fail.
func TestSign(t *testing.T) {
	key, err := crypto.HexToECDSA("4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318")
	if err != nil {
		t.Fatal(err)
	}
	addr := crypto.PubkeyToAddress(key.PublicKey)
	d := Testnet()
	type pair struct {
		name    string
		sign    func() ([]byte, error)
		recover func(sig []byte) (common.Address, error)
		changed []func(sig []byte) (common.Address, error)
	}
	otherMethod, otherArgs := testRead, testRead
	otherMethod.Method, otherArgs.ArgsHash = "Scan", [32]byte{0: 9}
	otherOwnMethod, otherOwnArgs := testOwn, testOwn
	otherOwnMethod.Method, otherOwnArgs.ArgsHash = "Forget", [32]byte{0: 9}
	for _, p := range []pair{
		{"read", func() ([]byte, error) { return SignRead(d, testRead, key) },
			func(sig []byte) (common.Address, error) { return RecoverRead(d, testRead, sig) },
			[]func([]byte) (common.Address, error){
				func(sig []byte) (common.Address, error) { return RecoverRead(d, otherMethod, sig) },
				func(sig []byte) (common.Address, error) { return RecoverRead(d, otherArgs, sig) },
			}},
		{"owner", func() ([]byte, error) { return SignOwner(d, testOwn, key) },
			func(sig []byte) (common.Address, error) { return RecoverOwner(d, testOwn, sig) },
			[]func([]byte) (common.Address, error){
				func(sig []byte) (common.Address, error) { return RecoverOwner(d, otherOwnMethod, sig) },
				func(sig []byte) (common.Address, error) { return RecoverOwner(d, otherOwnArgs, sig) },
			}},
	} {
		sig, err := p.sign()
		if err != nil {
			t.Fatal(err)
		}
		if len(sig) != 65 || sig[64] > 1 {
			t.Fatalf("%s: a %d-byte signature with V %d, want 65 bytes, V 0 or 1", p.name, len(sig), sig[len(sig)-1])
		}
		wallet := bytes.Clone(sig)
		wallet[64] += 27
		for _, s := range [][]byte{sig, wallet} {
			if got, err := p.recover(s); err != nil || got != addr {
				t.Errorf("%s: V %d recovers %s, %v; want %s", p.name, s[64], got, err, addr)
			}
		}
		flipped := bytes.Clone(sig)
		flipped[64] ^= 1
		if got, err := p.recover(flipped); err == nil && got == addr {
			t.Errorf("%s: the other recovery id recovers the signer", p.name)
		}
		v29 := bytes.Clone(sig)
		v29[64] = 29
		for _, s := range [][]byte{v29, sig[:64], append(bytes.Clone(sig), 0)} {
			if got, err := p.recover(s); err == nil {
				t.Errorf("%s: a %d-byte signature with last byte %d recovers %s, want an error", p.name, len(s), s[len(s)-1], got)
			}
		}
		for i, c := range p.changed {
			if got, err := c(sig); err == nil && got == addr {
				t.Errorf("%s: changed statement %d recovers the signer", p.name, i)
			}
		}
		if _, err := p.recover(sig); err != nil {
			t.Errorf("%s: recovering mutated the signature: %v", p.name, err)
		}
	}
}
