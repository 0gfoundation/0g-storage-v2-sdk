package relayauth

import (
	"bytes"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

var (
	testDomain   = Domain{ChainID: 16602, VerifyingContract: common.HexToAddress("0x8a3366f6e2f44dada740ea725c24f11a180ccecd")}
	testUpload   = Statement{Kind: Upload, DataHash: common.HexToHash("0x0102030405060708091011121314151617181920212223242526272829303132"), FileSize: 1 << 30, SignedAt: 1_762_000_000}
	testDelete   = Statement{Kind: Delete, DataHash: testUpload.DataHash, SignedAt: 1_762_000_000}
	testHot      = Statement{Kind: HotDownload, DataHash: testUpload.DataHash, SignedAt: 1_762_000_000}
	testStanding = Statement{Kind: Standing, SignedAt: 1_762_000_000}
	testList     = Statement{Kind: List, SignedAt: 1_762_000_000}

	testPublish       = Statement{Kind: Publish, DataHash: testUpload.DataHash, SignedAt: 1_762_000_000}
	testPublishObject = Statement{Kind: PublishObject, DataHash: testUpload.DataHash, SignedAt: 1_762_000_000}
	testUnpublish     = Statement{Kind: Unpublish, DataHash: testUpload.DataHash, SignedAt: 1_762_000_000}
	testEndReadGrants = Statement{Kind: EndReadGrants, DataHash: testUpload.DataHash, SignedAt: 1_762_000_000}
)

func mustKey(t *testing.T) (*ecdsa.PrivateKey, common.Address) {
	t.Helper()
	k, err := crypto.HexToECDSA("4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318")
	if err != nil {
		t.Fatal(err)
	}
	return k, crypto.PubkeyToAddress(k.PublicKey)
}

// The digest is EIP-712's, computed the way a wallet computes it: what
// go-ethereum's typed-data hasher makes of the same domain and message.
func TestDigestIsEIP712(t *testing.T) {
	for _, s := range []Statement{testUpload, testDelete, testHot, testStanding, testList,
		testPublish, testPublishObject, testUnpublish, testEndReadGrants} {
		td := apitypes.TypedData{
			Types: apitypes.Types{
				"EIP712Domain": {
					{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
					{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
				},
				"Upload":        {{Name: "dataHash", Type: "bytes32"}, {Name: "fileSize", Type: "uint64"}, {Name: "signedAt", Type: "uint64"}},
				"Delete":        {{Name: "dataHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
				"HotDownload":   {{Name: "dataHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
				"Standing":      {{Name: "signedAt", Type: "uint64"}},
				"List":          {{Name: "signedAt", Type: "uint64"}},
				"Publish":       {{Name: "dataHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
				"PublishObject": {{Name: "dataHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
				"Unpublish":     {{Name: "dataHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
				"EndReadGrants": {{Name: "dataHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
			},
			PrimaryType: s.Kind.String(),
			Domain: apitypes.TypedDataDomain{
				Name: Name, Version: Version,
				ChainId:           (*math.HexOrDecimal256)(new(big.Int).SetUint64(testDomain.ChainID)),
				VerifyingContract: testDomain.VerifyingContract.Hex(),
			},
			Message: apitypes.TypedDataMessage{"signedAt": new(big.Int).SetUint64(s.SignedAt)},
		}
		switch s.Kind {
		case Upload:
			td.Message["dataHash"], td.Message["fileSize"] = s.DataHash.Hex(), new(big.Int).SetUint64(s.FileSize)
		case Delete, HotDownload, Publish, PublishObject, Unpublish, EndReadGrants:
			td.Message["dataHash"] = s.DataHash.Hex()
		}
		want, _, err := apitypes.TypedDataAndHash(td)
		if err != nil {
			t.Fatal(err)
		}
		if got := testDomain.Digest(s); !bytes.Equal(got[:], want) {
			t.Errorf("%s digest = %x, want EIP-712's %x", s.Kind, got, want)
		}
	}
}

func TestASignedStatementRecoversItsSigner(t *testing.T) {
	key, addr := mustKey(t)
	for _, s := range []Statement{testUpload, testDelete, testHot, testStanding, testList} {
		sig, err := Sign(testDomain, s, key)
		if err != nil {
			t.Fatal(err)
		}
		if len(sig) != 65 || sig[64] > 1 {
			t.Fatalf("%s: signature %x is not 65 bytes with V in {0, 1}", s.Kind, sig)
		}
		got, err := Recover(testDomain, s, sig)
		if err != nil || got != addr {
			t.Errorf("%s recovers %s (%v), want %s", s.Kind, got, err, addr)
		}
	}
}

// A statement verified as another, or under another domain, recovers some
// other address, never an error: the caller compares the address.
func TestAStatementElsewhereRecoversAnotherAddress(t *testing.T) {
	key, addr := mustKey(t)
	sig, err := Sign(testDomain, testUpload, key)
	if err != nil {
		t.Fatal(err)
	}
	asDelete := testUpload
	asDelete.Kind = Delete
	otherChain, otherContract := testDomain, testDomain
	otherChain.ChainID++
	otherContract.VerifyingContract = common.HexToAddress("0x0000000000000000000000000000000000000001")
	otherSize, otherTime := testUpload, testUpload
	otherSize.FileSize++
	otherTime.SignedAt++
	for name, c := range map[string]struct {
		d Domain
		s Statement
	}{
		"verified as a Delete": {testDomain, asDelete},
		"another chain":        {otherChain, testUpload},
		"another contract":     {otherContract, testUpload},
		"another size":         {testDomain, otherSize},
		"another time":         {testDomain, otherTime},
	} {
		if got, err := Recover(c.d, c.s, sig); err == nil && got == addr {
			t.Errorf("%s: recovers the signer", name)
		}
	}
}

// A Delete and a HotDownload have the same fields, so only their type hashes
// tell them apart: a Delete's signature never recovers its signer as a
// HotDownload of the same content and time, nor the reverse. A relayer
// cannot turn a request for a ticket into an erasure.
func TestDeleteAndHotDownloadNeverVerifyAsEachOther(t *testing.T) {
	key, addr := mustKey(t)
	for _, c := range []struct{ signed, verified Statement }{{testDelete, testHot}, {testHot, testDelete}} {
		sig, err := Sign(testDomain, c.signed, key)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Recover(testDomain, c.verified, sig); err == nil && got == addr {
			t.Errorf("a %s's signature recovers its signer as a %s", c.signed.Kind, c.verified.Kind)
		}
	}
}

// A Standing and a List hash their type and signedAt alone: neither names
// content, so only their type hashes tell them apart, and neither's
// signature recovers its signer as the other.
func TestStandingAndListStructHashes(t *testing.T) {
	for _, c := range []struct {
		kind Kind
		typ  string
	}{{Standing, "Standing(uint64 signedAt)"}, {List, "List(uint64 signedAt)"}} {
		st := Statement{Kind: c.kind, SignedAt: 1_762_002_700}
		want := crypto.Keccak256Hash(crypto.Keccak256([]byte(c.typ)), common.LeftPadBytes(big.NewInt(1_762_002_700).Bytes(), 32))
		if st.StructHash() != want {
			t.Errorf("%s: struct hash %s, want %s", c.kind, st.StructHash(), want)
		}
	}
	key, signer := mustKey(t)
	listSig, err := Sign(testDomain, Statement{Kind: List, SignedAt: 9}, key)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := Recover(testDomain, Statement{Kind: Standing, SignedAt: 9}, listSig); got == signer {
		t.Fatal("a List signature recovers to its signer as a Standing")
	}
	standingSig, err := Sign(testDomain, Statement{Kind: Standing, SignedAt: 9}, key)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := Recover(testDomain, Statement{Kind: List, SignedAt: 9}, standingSig); got == signer {
		t.Fatal("a Standing signature recovers to its signer as a List")
	}
}

// A Standing and a List name no content: carried with a data hash or a file
// size, either is invalid; carried without, it is its kind and time alone,
// and Proto carries neither, whatever the statement holds, so it reads back.
func TestFromProtoStandingAndListTakeNoContent(t *testing.T) {
	for _, kind := range []Kind{Standing, List} {
		if _, _, err := FromProto(kind, &layoutv1.RelayAuthorization{DataHash: make([]byte, 32), SignedAt: 1}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s with a data hash: %v, want ErrInvalid", kind, err)
		}
		if _, _, err := FromProto(kind, &layoutv1.RelayAuthorization{FileSize: 1, SignedAt: 1}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s with a file size: %v, want ErrInvalid", kind, err)
		}
		st, _, err := FromProto(kind, &layoutv1.RelayAuthorization{SignedAt: 7, Signature: make([]byte, 65)})
		if err != nil || st != (Statement{Kind: kind, SignedAt: 7}) {
			t.Errorf("%s: %v %v", kind, st, err)
		}
		sig := bytes.Repeat([]byte{7}, 65)
		a := Statement{Kind: kind, DataHash: testUpload.DataHash, FileSize: 5, SignedAt: 7}.Proto(sig)
		if len(a.GetDataHash()) != 0 || a.GetFileSize() != 0 {
			t.Errorf("%s carries data hash %x, file size %d; want neither", kind, a.GetDataHash(), a.GetFileSize())
		}
		if st, got, err := FromProto(kind, a); err != nil || st != (Statement{Kind: kind, SignedAt: 7}) || !bytes.Equal(got, sig) {
			t.Errorf("%s round trip = %+v %x %v", kind, st, got, err)
		}
	}
}

// The RPC decides the kind, so a kind relayauth does not know is a bug of
// its caller's: it has a name of its own, never Upload's, and hashing it
// panics rather than sign or verify it as some other statement.
func TestAnUnknownKindIsNoUpload(t *testing.T) {
	unknown := Kind(99)
	if got := unknown.String(); got != "Kind(99)" {
		t.Errorf("String = %q, want Kind(99)", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("StructHash of an unknown kind did not panic")
		}
	}()
	Statement{Kind: unknown, DataHash: testUpload.DataHash, SignedAt: 1}.StructHash()
}

func TestRecoverRefusesAMalformedSignature(t *testing.T) {
	key, _ := mustKey(t)
	sig, err := Sign(testDomain, testUpload, key)
	if err != nil {
		t.Fatal(err)
	}
	v27 := bytes.Clone(sig)
	v27[64] += 27
	v2 := bytes.Clone(sig)
	v2[64] = 2
	zero := make([]byte, 65)
	for name, bad := range map[string][]byte{
		"V of 27 or 28": v27, "V of 2": v2, "64 bytes": sig[:64], "66 bytes": append(bytes.Clone(sig), 0),
		"empty": nil, "all zero": zero,
	} {
		if _, err := Recover(testDomain, testUpload, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// The high-S twin of a signature (S' = N − S, V flipped) recovers the same
// address and is accepted, as bindings accept it.
func TestRecoverAcceptsAHighSSignature(t *testing.T) {
	key, addr := mustKey(t)
	sig, err := Sign(testDomain, testUpload, key)
	if err != nil {
		t.Fatal(err)
	}
	high := bytes.Clone(sig)
	s := new(big.Int).Sub(crypto.S256().Params().N, new(big.Int).SetBytes(sig[32:64]))
	s.FillBytes(high[32:64])
	high[64] ^= 1
	if got, err := Recover(testDomain, testUpload, high); err != nil || got != addr {
		t.Errorf("high S recovers %s (%v), want %s", got, err, addr)
	}
}

func TestFromProto(t *testing.T) {
	if _, _, err := FromProto(Upload, nil); !errors.Is(err, ErrMissing) {
		t.Errorf("nil: err = %v, want ErrMissing", err)
	}
	if _, _, err := FromProto(Upload, &layoutv1.RelayAuthorization{DataHash: make([]byte, 31)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a 31-byte hash: err = %v, want ErrInvalid", err)
	}
	sig := bytes.Repeat([]byte{7}, 65)
	s, got, err := FromProto(Upload, testUpload.Proto(sig))
	if err != nil || s != testUpload || !bytes.Equal(got, sig) {
		t.Errorf("Upload round trip = %+v %x %v, want %+v", s, got, err, testUpload)
	}
	// A Delete's size is no part of it, whatever the message carries.
	a := testDelete.Proto(sig)
	a.FileSize = 99
	if s, _, err := FromProto(Delete, a); err != nil || s != testDelete {
		t.Errorf("Delete = %+v %v, want %+v", s, err, testDelete)
	}
	if testDelete.Proto(sig).GetFileSize() != 0 {
		t.Error("a Delete carries a file size")
	}
	// Nor is a HotDownload's.
	a = testHot.Proto(sig)
	a.FileSize = 99
	if s, _, err := FromProto(HotDownload, a); err != nil || s != testHot {
		t.Errorf("HotDownload = %+v %v, want %+v", s, err, testHot)
	}
	if testHot.Proto(sig).GetFileSize() != 0 {
		t.Error("a HotDownload carries a file size")
	}
	// The visibility statements travel as a Delete does: a data hash, no size.
	for _, st := range []Statement{testPublish, testPublishObject, testUnpublish, testEndReadGrants} {
		a := st.Proto(sig)
		if a.GetFileSize() != 0 {
			t.Errorf("a %s carries a file size", st.Kind)
		}
		if s, got, err := FromProto(st.Kind, a); err != nil || s != st || !bytes.Equal(got, sig) {
			t.Errorf("%s round trip = %+v %x %v, want %+v", st.Kind, s, got, err, st)
		}
		if _, _, err := FromProto(st.Kind, &layoutv1.RelayAuthorization{DataHash: make([]byte, 31)}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s with a 31-byte hash: err = %v, want ErrInvalid", st.Kind, err)
		}
	}
}

// The visibility kinds follow KVCall, so no kind before them changes value,
// and each is named by its EIP-712 type.
func TestVisibilityKindsNameTheirTypes(t *testing.T) {
	if Publish != 6 || PublishObject != 7 || Unpublish != 8 || EndReadGrants != 9 {
		t.Errorf("kinds = %d %d %d %d, want 6 7 8 9", Publish, PublishObject, Unpublish, EndReadGrants)
	}
	for k, want := range map[Kind]string{Publish: "Publish", PublishObject: "PublishObject", Unpublish: "Unpublish", EndReadGrants: "EndReadGrants"} {
		if got := k.String(); got != want {
			t.Errorf("String = %q, want %q", got, want)
		}
	}
}

func TestWithin(t *testing.T) {
	now := time.Unix(1_762_000_000, 0)
	const w = 15 * time.Minute
	for _, c := range []struct {
		signedAt uint64
		want     bool
	}{
		{1_762_000_000, true},
		{1_762_000_000 - 900, true},
		{1_762_000_000 + 900, true},
		{1_762_000_000 - 901, false},
		{1_762_000_000 + 901, false},
		{0, false},
		{^uint64(0), false},
	} {
		if got := Within(c.signedAt, now, w); got != c.want {
			t.Errorf("Within(%d) = %v, want %v", c.signedAt, got, c.want)
		}
	}
}

// Every statement that names content has its own type, so a signature over
// one never recovers its signer as another: a wallet that signed a Publish
// has not signed an Unpublish, nor a Delete (private-reads-design.md §8.4).
func TestContentStatementsNeverVerifyAsEachOther(t *testing.T) {
	key, addr := mustKey(t)
	kinds := []Kind{Delete, HotDownload, Publish, PublishObject, Unpublish, EndReadGrants}
	for _, a := range kinds {
		s := Statement{Kind: a, DataHash: testDelete.DataHash, SignedAt: 1_762_000_000}
		sig, err := Sign(testDomain, s, key)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range kinds {
			as := s
			as.Kind = b
			got, err := Recover(testDomain, as, sig)
			if (a == b) != (err == nil && got == addr) {
				t.Errorf("%s signed, recovered as %s: %s (%v)", a, b, got.Hex(), err)
			}
		}
	}
}
