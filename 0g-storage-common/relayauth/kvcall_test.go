package relayauth

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

var testKVCall = Statement{
	Kind:     KVCall,
	Instance: common.HexToAddress("0x1111111111111111111111111111111111111111"),
	Method:   "/kvinstance.v1.Instance/DropStream",
	BodyHash: sha256.Sum256([]byte{0x0a, 0x01, 0x07}),
	SignedAt: 1_762_000_000,
}

// A KVCall's digest is EIP-712's, as a wallet computes it: the method is a
// string, hashed as keccak256 of its UTF-8 bytes.
func TestKVCallDigestIsEIP712(t *testing.T) {
	td := apitypes.TypedData{
		Types: apitypes.Types{
			"EIP712Domain": {
				{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
				{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
			},
			"KVCall": {{Name: "instance", Type: "address"}, {Name: "method", Type: "string"}, {Name: "bodyHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
		},
		PrimaryType: "KVCall",
		Domain: apitypes.TypedDataDomain{
			Name: Name, Version: Version,
			ChainId:           (*math.HexOrDecimal256)(new(big.Int).SetUint64(testDomain.ChainID)),
			VerifyingContract: testDomain.VerifyingContract.Hex(),
		},
		Message: apitypes.TypedDataMessage{
			"instance": testKVCall.Instance.Hex(), "method": testKVCall.Method,
			"bodyHash": testKVCall.BodyHash.Hex(), "signedAt": new(big.Int).SetUint64(testKVCall.SignedAt),
		},
	}
	want, _, err := apitypes.TypedDataAndHash(td)
	if err != nil {
		t.Fatal(err)
	}
	if got := testDomain.Digest(testKVCall); !bytes.Equal(got[:], want) {
		t.Errorf("KVCall digest = %x, want EIP-712's %x", got, want)
	}
	if got := KVCall.String(); got != "KVCall" {
		t.Errorf("String = %q, want KVCall", got)
	}
}

// A KVCall recovers its signer for its own instance, method, body and time
// alone: any of them changed recovers another address, and it never
// verifies as a Delete, nor a Delete as a KVCall.
func TestAKVCallRecoversItsSignerForItsCallAlone(t *testing.T) {
	key, addr := mustKey(t)
	sig, err := Sign(testDomain, testKVCall, key)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Recover(testDomain, testKVCall, sig); err != nil || got != addr {
		t.Fatalf("Recover = %s, %v; want %s", got, err, addr)
	}
	otherMethod, otherInstance, otherBody, otherTime := testKVCall, testKVCall, testKVCall, testKVCall
	otherMethod.Method = "/kvinstance.v1.Instance/Status"
	otherInstance.Instance = common.HexToAddress("0x2222222222222222222222222222222222222222")
	otherBody.BodyHash = sha256.Sum256(nil)
	otherTime.SignedAt++
	asDelete := Statement{Kind: Delete, DataHash: testKVCall.BodyHash, SignedAt: testKVCall.SignedAt}
	for name, s := range map[string]Statement{"method": otherMethod, "instance": otherInstance, "body": otherBody, "time": otherTime, "as-delete": asDelete} {
		if got, err := Recover(testDomain, s, sig); err != nil || got == addr {
			t.Errorf("%s: Recover = %s, %v; want another address", name, got, err)
		}
	}
	delSig, err := Sign(testDomain, asDelete, key)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Recover(testDomain, testKVCall, delSig); err != nil || got == addr {
		t.Errorf("a Delete verified as a KVCall: Recover = %s, %v; want another address", got, err)
	}
}

// signedAt 2^64 - 1 encodes without overflow.
func TestAKVCallAtTheWidestTimeEncodes(t *testing.T) {
	key, addr := mustKey(t)
	s := testKVCall
	s.SignedAt = ^uint64(0)
	sig, err := Sign(testDomain, s, key)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Recover(testDomain, s, sig); err != nil || got != addr {
		t.Fatalf("Recover = %s, %v; want %s", got, err, addr)
	}
}

// A KVCall never travels in a RelayAuthorization: FromProto refuses the
// kind, and Proto panics on it.
func TestAKVCallIsNeverCarried(t *testing.T) {
	a := &layoutv1.RelayAuthorization{DataHash: testKVCall.BodyHash.Bytes(), SignedAt: 1, Signature: make([]byte, 65)}
	if _, _, err := FromProto(KVCall, a); !errors.Is(err, ErrInvalid) {
		t.Errorf("FromProto(KVCall) = %v, want ErrInvalid", err)
	}
	defer func() {
		if recover() == nil {
			t.Error("Proto of a KVCall did not panic")
		}
	}()
	testKVCall.Proto(make([]byte, 65))
}
