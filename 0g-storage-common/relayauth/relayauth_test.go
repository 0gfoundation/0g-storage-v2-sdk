package relayauth

import (
	"bytes"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"reflect"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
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

	testOwner           = "0193a8f0-6c1e-7a00-8000-00000000000a"
	testUploadForOwner  = Statement{Kind: Upload, Owner: testOwner, Label: []byte("zg-kv"), DataHash: testUpload.DataHash, FileSize: 7, SignedAt: 1_800_000_000}
	testDeleteLabelled  = Statement{Kind: Delete, Label: []byte("zg-kv"), DataHash: testUpload.DataHash, SignedAt: 1_800_000_000}
	testUploadZeroLabel = Statement{Kind: Upload, Label: []byte{0}, DataHash: testUpload.DataHash, FileSize: 7, SignedAt: 1_800_000_000}

	testPublishPaid       = Statement{Kind: Publish, PaidBy: PaidByOwner, DataHash: testUpload.DataHash, SignedAt: 1_800_000_000}
	testPublishObjectPaid = Statement{Kind: PublishObject, PaidBy: testOwner, DataHash: testUpload.DataHash, SignedAt: 1_800_000_000}
)

// same reports whether two statements are one: a nil and an empty label are
// both none.
func same(a, b Statement) bool {
	la, lb := a.Label, b.Label
	a.Label, b.Label = nil, nil
	return reflect.DeepEqual(a, b) && bytes.Equal(la, lb)
}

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
		testPublish, testPublishObject, testUnpublish, testEndReadGrants,
		testUploadForOwner, testDeleteLabelled, testUploadZeroLabel, testPublishPaid, testPublishObjectPaid} {
		td := apitypes.TypedData{
			Types: apitypes.Types{
				"EIP712Domain": {
					{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
					{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
				},
				"Upload": {
					{Name: "owner", Type: "string"}, {Name: "label", Type: "bytes"},
					{Name: "dataHash", Type: "bytes32"}, {Name: "fileSize", Type: "uint64"}, {Name: "signedAt", Type: "uint64"},
				},
				"Delete":        {{Name: "label", Type: "bytes"}, {Name: "dataHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
				"HotDownload":   {{Name: "dataHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
				"Standing":      {{Name: "signedAt", Type: "uint64"}},
				"List":          {{Name: "signedAt", Type: "uint64"}},
				"Publish":       {{Name: "dataHash", Type: "bytes32"}, {Name: "paidBy", Type: "string"}, {Name: "signedAt", Type: "uint64"}},
				"PublishObject": {{Name: "dataHash", Type: "bytes32"}, {Name: "paidBy", Type: "string"}, {Name: "signedAt", Type: "uint64"}},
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
			td.Message["owner"], td.Message["label"] = s.Owner, hexutil.Bytes(s.Label)
			td.Message["dataHash"], td.Message["fileSize"] = s.DataHash.Hex(), new(big.Int).SetUint64(s.FileSize)
		case Delete:
			td.Message["label"], td.Message["dataHash"] = hexutil.Bytes(s.Label), s.DataHash.Hex()
		case Publish, PublishObject:
			td.Message["dataHash"], td.Message["paidBy"] = s.DataHash.Hex(), s.PaidBy
		case HotDownload, Unpublish, EndReadGrants:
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
	for _, s := range []Statement{testUpload, testDelete, testHot, testStanding, testList, testUploadForOwner, testDeleteLabelled} {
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

// SignDigest and RecoverDigest are Sign and Recover on a digest, for a
// statement of another domain to sign and recover its own digests with.
func TestSignDigestAndRecoverDigestAreSignAndRecover(t *testing.T) {
	key, addr := mustKey(t)
	sig, err := Sign(testDomain, testUpload, key)
	if err != nil {
		t.Fatal(err)
	}
	byDigest, err := SignDigest(testDomain.Digest(testUpload), key)
	if err != nil || !bytes.Equal(byDigest, sig) {
		t.Fatalf("SignDigest = %x (%v), want Sign's %x", byDigest, err, sig)
	}
	if got, err := RecoverDigest(testDomain.Digest(testUpload), sig); err != nil || got != addr {
		t.Errorf("RecoverDigest = %s (%v), want %s", got, err, addr)
	}
	if _, err := RecoverDigest(testDomain.Digest(testUpload), sig[:64]); !errors.Is(err, ErrInvalid) {
		t.Errorf("RecoverDigest of 64 bytes: err = %v, want ErrInvalid", err)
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

// A Delete's signature never recovers its signer as a HotDownload of the
// same content and time, nor the reverse: a relayer cannot turn a request
// for a ticket into an erasure.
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
		if err != nil || !same(st, Statement{Kind: kind, SignedAt: 7}) {
			t.Errorf("%s: %v %v", kind, st, err)
		}
		sig := bytes.Repeat([]byte{7}, 65)
		a := Statement{Kind: kind, DataHash: testUpload.DataHash, FileSize: 5, SignedAt: 7}.Proto(sig)
		if len(a.GetDataHash()) != 0 || a.GetFileSize() != 0 {
			t.Errorf("%s carries data hash %x, file size %d; want neither", kind, a.GetDataHash(), a.GetFileSize())
		}
		if st, got, err := FromProto(kind, a); err != nil || !same(st, Statement{Kind: kind, SignedAt: 7}) || !bytes.Equal(got, sig) {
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
	if err != nil || !same(s, testUpload) || !bytes.Equal(got, sig) {
		t.Errorf("Upload round trip = %+v %x %v, want %+v", s, got, err, testUpload)
	}
	// A Delete's size is no part of it, whatever the message carries.
	a := testDelete.Proto(sig)
	a.FileSize = 99
	if s, _, err := FromProto(Delete, a); err != nil || !same(s, testDelete) {
		t.Errorf("Delete = %+v %v, want %+v", s, err, testDelete)
	}
	if testDelete.Proto(sig).GetFileSize() != 0 {
		t.Error("a Delete carries a file size")
	}
	// Nor is a HotDownload's.
	a = testHot.Proto(sig)
	a.FileSize = 99
	if s, _, err := FromProto(HotDownload, a); err != nil || !same(s, testHot) {
		t.Errorf("HotDownload = %+v %v, want %+v", s, err, testHot)
	}
	if testHot.Proto(sig).GetFileSize() != 0 {
		t.Error("a HotDownload carries a file size")
	}
	// The visibility statements travel as a HotDownload does: a data hash, no size.
	for _, st := range []Statement{testPublish, testPublishObject, testUnpublish, testEndReadGrants} {
		a := st.Proto(sig)
		if a.GetFileSize() != 0 {
			t.Errorf("a %s carries a file size", st.Kind)
		}
		if s, got, err := FromProto(st.Kind, a); err != nil || !same(s, st) || !bytes.Equal(got, sig) {
			t.Errorf("%s round trip = %+v %x %v, want %+v", st.Kind, s, got, err, st)
		}
		if _, _, err := FromProto(st.Kind, &layoutv1.RelayAuthorization{DataHash: make([]byte, 31)}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s with a 31-byte hash: err = %v, want ErrInvalid", st.Kind, err)
		}
	}
}

// The visibility kinds follow List, so no kind before them changes value,
// and each is named by its EIP-712 type.
func TestVisibilityKindsNameTheirTypes(t *testing.T) {
	if Publish != 5 || PublishObject != 6 || Unpublish != 7 || EndReadGrants != 8 {
		t.Errorf("kinds = %d %d %d %d, want 5 6 7 8", Publish, PublishObject, Unpublish, EndReadGrants)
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

// LB-06: an Upload names its owner ("" for the signer's own account) and its
// label, a Delete its label: each is part of what is signed, so statements
// differing only there have distinct digests, and each travels through
// Proto and FromProto unchanged.
func TestUploadStatementCoversOwnerAndLabel(t *testing.T) {
	if uploadType != "Upload(string owner,bytes label,bytes32 dataHash,uint64 fileSize,uint64 signedAt)" {
		t.Errorf("Upload type %q", uploadType)
	}
	base := Statement{Kind: Upload, DataHash: testUpload.DataHash, FileSize: 7, SignedAt: 1_800_000_000}
	own, other, labelled := base, base, base
	other.Owner = testOwner
	labelled.Label = []byte("zg-kv")
	sig := bytes.Repeat([]byte{7}, 65)
	seen := map[common.Hash]bool{}
	for _, st := range []Statement{own, other, labelled, testUploadForOwner} {
		seen[testDomain.Digest(st)] = true
		a := st.Proto(sig)
		if a.GetOwner() != st.Owner || !bytes.Equal(a.GetLabel(), st.Label) {
			t.Errorf("%+v carries owner %q, label %x", st, a.GetOwner(), a.GetLabel())
		}
		if back, _, err := FromProto(Upload, a); err != nil || !same(back, st) {
			t.Errorf("round trip of %+v = %+v %v", st, back, err)
		}
	}
	if len(seen) != 4 {
		t.Errorf("%d distinct digests over 4 statements", len(seen))
	}
}

// A Publish and a PublishObject name who pays (paid-by-design.md §3): it is
// part of what is signed, so a relayer cannot change it, and it travels
// through Proto and FromProto unchanged. No other kind here names one.
func TestPublishStatementsCoverWhoPays(t *testing.T) {
	if publishType != "Publish(bytes32 dataHash,string paidBy,uint64 signedAt)" {
		t.Errorf("Publish type %q", publishType)
	}
	if publishObjectType != "PublishObject(bytes32 dataHash,string paidBy,uint64 signedAt)" {
		t.Errorf("PublishObject type %q", publishObjectType)
	}
	sig := bytes.Repeat([]byte{7}, 65)
	for _, kind := range []Kind{Publish, PublishObject} {
		seen := map[common.Hash]bool{}
		for _, payer := range []string{"", PaidByOwner, testOwner} {
			st := Statement{Kind: kind, PaidBy: payer, DataHash: testUpload.DataHash, SignedAt: 1_800_000_000}
			seen[testDomain.Digest(st)] = true
			a := st.Proto(sig)
			if a.GetPaidBy() != payer {
				t.Errorf("a %s paid by %q carries %q", kind, payer, a.GetPaidBy())
			}
			if back, _, err := FromProto(kind, a); err != nil || !same(back, st) {
				t.Errorf("round trip of %+v = %+v %v", st, back, err)
			}
		}
		if len(seen) != 3 {
			t.Errorf("%d distinct %s digests over 3 payers", len(seen), kind)
		}
	}
	for _, st := range []Statement{testUpload, testDelete, testHot, testStanding, testList, testUnpublish, testEndReadGrants,
		testRevokeUpload, testListGrants, testGrantLogReader, testRevokeLogReader, testListLogReaders} {
		a := st.Proto(sig)
		a.PaidBy = PaidByOwner
		if _, _, err := FromProto(st.Kind, a); !errors.Is(err, ErrInvalid) {
			t.Errorf("a %s with a payer: %v, want ErrInvalid", st.Kind, err)
		}
		st.PaidBy = PaidByOwner
		if a := st.Proto(sig); a.GetPaidBy() != "" {
			t.Errorf("a %s carries payer %q", st.Kind, a.GetPaidBy())
		}
	}
}

// LB-06: a Delete names its label and no owner: a labelled and an unlabelled
// Delete differ, and a carried Delete with an owner is invalid.
func TestDeleteStatementCoversTheLabel(t *testing.T) {
	if deleteType != "Delete(bytes label,bytes32 dataHash,uint64 signedAt)" {
		t.Errorf("Delete type %q", deleteType)
	}
	unlabelled := testDeleteLabelled
	unlabelled.Label = nil
	if testDomain.Digest(testDeleteLabelled) == testDomain.Digest(unlabelled) {
		t.Error("a labelled and an unlabelled Delete have one digest")
	}
	sig := bytes.Repeat([]byte{7}, 65)
	a := testDeleteLabelled.Proto(sig)
	if a.GetOwner() != "" || !bytes.Equal(a.GetLabel(), []byte("zg-kv")) {
		t.Errorf("a Delete carries owner %q, label %x", a.GetOwner(), a.GetLabel())
	}
	if back, _, err := FromProto(Delete, a); err != nil || !same(back, testDeleteLabelled) {
		t.Errorf("round trip = %+v %v", back, err)
	}
	a.Owner = testOwner
	if _, _, err := FromProto(Delete, a); !errors.Is(err, ErrInvalid) {
		t.Errorf("a Delete with an owner: %v, want ErrInvalid", err)
	}
}

// Only an Upload names an owner, and only an Upload, a Delete, a
// GrantUpload and a RevokeUpload a label: any kind here carried with either
// is invalid, since its signature covers neither, and Proto carries neither
// for it.
func TestOnlyUploadAndDeleteCarryOwnerOrLabel(t *testing.T) {
	for _, st := range []Statement{testHot, testStanding, testList, testPublish, testPublishObject, testUnpublish, testEndReadGrants} {
		withOwner := st.Proto(nil)
		withOwner.Owner = testOwner
		withLabel := st.Proto(nil)
		withLabel.Label = []byte("zg-kv")
		for name, a := range map[string]*layoutv1.RelayAuthorization{"an owner": withOwner, "a label": withLabel} {
			if _, _, err := FromProto(st.Kind, a); !errors.Is(err, ErrInvalid) {
				t.Errorf("a %s with %s: %v, want ErrInvalid", st.Kind, name, err)
			}
		}
		st.Owner, st.Label = testOwner, []byte("zg-kv")
		if a := st.Proto(nil); a.GetOwner() != "" || len(a.GetLabel()) != 0 {
			t.Errorf("a %s carries owner %q, label %x", st.Kind, a.GetOwner(), a.GetLabel())
		}
	}
}

var (
	testGrantee       = "0193a8f0-6c1e-7a00-8000-00000000000b"
	testGrantUpload   = Statement{Kind: GrantUpload, Grantee: testGrantee, Label: []byte("zg-kv"), DailyByteCap: 2 << 20, SignedAt: 1_800_000_000}
	testRevokeUpload  = Statement{Kind: RevokeUpload, Grantee: testGrantee, Label: []byte("zg-kv"), SignedAt: 1_800_000_000}
	testListGrants    = Statement{Kind: ListUploadGrants, SignedAt: 1_800_000_000}
	testGrantStmts    = []Statement{testGrantUpload, testRevokeUpload, testListGrants}
	testGrantUncapped = Statement{Kind: GrantUpload, Grantee: testGrantee, SignedAt: 1_800_000_000}
)

// GR-23: the grant statements' types are exactly the overview's, their
// digests EIP-712's as a wallet computes them, and each recovers its signer.
func TestGrantStatementsAreEIP712(t *testing.T) {
	for k, want := range map[Kind]string{
		GrantUpload:      "GrantUpload(string grantee,bytes label,uint64 dailyByteCap,uint64 signedAt)",
		RevokeUpload:     "RevokeUpload(string grantee,bytes label,uint64 signedAt)",
		ListUploadGrants: "ListUploadGrants(uint64 signedAt)",
	} {
		got := map[Kind]string{GrantUpload: grantUploadType, RevokeUpload: revokeUploadType, ListUploadGrants: listUploadGrantsType}[k]
		if got != want {
			t.Errorf("%s type %q, want %q", k, got, want)
		}
	}
	key, addr := mustKey(t)
	for _, s := range append(testGrantStmts, testGrantUncapped) {
		td := apitypes.TypedData{
			Types: apitypes.Types{
				"EIP712Domain": {
					{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
					{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
				},
				"GrantUpload": {
					{Name: "grantee", Type: "string"}, {Name: "label", Type: "bytes"},
					{Name: "dailyByteCap", Type: "uint64"}, {Name: "signedAt", Type: "uint64"},
				},
				"RevokeUpload":     {{Name: "grantee", Type: "string"}, {Name: "label", Type: "bytes"}, {Name: "signedAt", Type: "uint64"}},
				"ListUploadGrants": {{Name: "signedAt", Type: "uint64"}},
			},
			PrimaryType: s.Kind.String(),
			Domain: apitypes.TypedDataDomain{
				Name: Name, Version: Version,
				ChainId:           (*math.HexOrDecimal256)(new(big.Int).SetUint64(testDomain.ChainID)),
				VerifyingContract: testDomain.VerifyingContract.Hex(),
			},
			Message: apitypes.TypedDataMessage{"signedAt": new(big.Int).SetUint64(s.SignedAt)},
		}
		if s.Kind != ListUploadGrants {
			td.Message["grantee"], td.Message["label"] = s.Grantee, hexutil.Bytes(s.Label)
		}
		if s.Kind == GrantUpload {
			td.Message["dailyByteCap"] = new(big.Int).SetUint64(s.DailyByteCap)
		}
		want, _, err := apitypes.TypedDataAndHash(td)
		if err != nil {
			t.Fatal(err)
		}
		if got := testDomain.Digest(s); !bytes.Equal(got[:], want) {
			t.Errorf("%s digest = %x, want EIP-712's %x", s.Kind, got, want)
		}
		sig, err := Sign(testDomain, s, key)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Recover(testDomain, s, sig); err != nil || got != addr {
			t.Errorf("%s recovers %s (%v), want %s", s.Kind, got, err, addr)
		}
	}
}

// GR-23: grantee, label and cap are each part of what a GrantUpload signs,
// grantee and label of a RevokeUpload's; each grant statement travels
// through Proto and FromProto unchanged, with no data hash or file size.
func TestGrantStatementsRoundTrip(t *testing.T) {
	otherGrantee, otherLabel, otherCap := testGrantUpload, testGrantUpload, testGrantUpload
	otherGrantee.Grantee = testOwner
	otherLabel.Label = []byte("zg-kw")
	otherCap.DailyByteCap++
	revokeOther := testRevokeUpload
	revokeOther.Label = nil
	seen := map[common.Hash]bool{}
	all := []Statement{testGrantUpload, otherGrantee, otherLabel, otherCap, testGrantUncapped, testRevokeUpload, revokeOther, testListGrants}
	for _, s := range all {
		seen[testDomain.Digest(s)] = true
	}
	if len(seen) != len(all) {
		t.Errorf("%d distinct digests over %d statements", len(seen), len(all))
	}
	sig := bytes.Repeat([]byte{7}, 65)
	for _, s := range testGrantStmts {
		a := s.Proto(sig)
		if len(a.GetDataHash()) != 0 || a.GetFileSize() != 0 || a.GetOwner() != "" {
			t.Errorf("%s carries data hash %x, size %d, owner %q", s.Kind, a.GetDataHash(), a.GetFileSize(), a.GetOwner())
		}
		if a.GetGrantee() != s.Grantee || !bytes.Equal(a.GetLabel(), s.Label) || a.GetDailyByteCap() != s.DailyByteCap {
			t.Errorf("%s carries grantee %q, label %x, cap %d", s.Kind, a.GetGrantee(), a.GetLabel(), a.GetDailyByteCap())
		}
		if back, got, err := FromProto(s.Kind, a); err != nil || !same(back, s) || !bytes.Equal(got, sig) {
			t.Errorf("%s round trip = %+v %x %v", s.Kind, back, got, err)
		}
		for name, bad := range map[string]*layoutv1.RelayAuthorization{
			"a data hash": {DataHash: make([]byte, 32), SignedAt: 1},
			"a file size": {FileSize: 1, SignedAt: 1},
			"an owner":    {Owner: testOwner, SignedAt: 1},
		} {
			if _, _, err := FromProto(s.Kind, bad); !errors.Is(err, ErrInvalid) {
				t.Errorf("a %s with %s: %v, want ErrInvalid", s.Kind, name, err)
			}
		}
	}
}

// GR-23, LG-03: only a GrantUpload, a RevokeUpload, a GrantLogReader and a
// RevokeLogReader name a grantee (a log reader's is its reader), only a
// GrantUpload a cap, and a ListUploadGrants and a ListLogReaders no label:
// any other kind carried with one is invalid, and Proto carries none for it.
func TestOnlyGrantStatementsCarryGranteeOrCap(t *testing.T) {
	kinds := []Statement{testUpload, testDelete, testHot, testStanding, testList, testPublish, testPublishObject,
		testUnpublish, testEndReadGrants, testRevokeUpload, testListGrants, testGrantLogReader, testRevokeLogReader,
		testListLogReaders}
	for _, st := range kinds {
		takes := st.Kind == RevokeUpload || st.Kind == GrantLogReader || st.Kind == RevokeLogReader
		withCap := st.Proto(nil)
		withCap.DailyByteCap = 1
		bad := map[string]*layoutv1.RelayAuthorization{"a cap": withCap}
		if !takes {
			withGrantee := st.Proto(nil)
			withGrantee.Grantee = testGrantee
			bad["a grantee"] = withGrantee
		}
		for name, a := range bad {
			if _, _, err := FromProto(st.Kind, a); !errors.Is(err, ErrInvalid) {
				t.Errorf("a %s with %s: %v, want ErrInvalid", st.Kind, name, err)
			}
		}
		if !takes {
			st.Grantee = testGrantee
		}
		st.DailyByteCap = 1
		if a := st.Proto(nil); (!takes && a.GetGrantee() != "") || a.GetDailyByteCap() != 0 {
			t.Errorf("a %s carries grantee %q, cap %d", st.Kind, a.GetGrantee(), a.GetDailyByteCap())
		}
	}
	for _, st := range []Statement{testListGrants, testListLogReaders} {
		withLabel := st.Proto(nil)
		withLabel.Label = []byte("zg-kv")
		if _, _, err := FromProto(st.Kind, withLabel); !errors.Is(err, ErrInvalid) {
			t.Errorf("a %s with a label: %v, want ErrInvalid", st.Kind, err)
		}
	}
}

// The grant kinds follow ReadObject, so no kind before them changes value,
// and each is named by its EIP-712 type; ListUploadGrants and List differ
// in their type hashes alone, and neither's signature verifies as the other.
func TestGrantKindsNameTheirTypes(t *testing.T) {
	if GrantUpload != 11 || RevokeUpload != 12 || ListUploadGrants != 13 {
		t.Errorf("kinds = %d %d %d, want 11 12 13", GrantUpload, RevokeUpload, ListUploadGrants)
	}
	// LG-03: the log-reader kinds follow ListUploads.
	if GrantLogReader != 15 || RevokeLogReader != 16 || ListLogReaders != 17 {
		t.Errorf("kinds = %d %d %d, want 15 16 17", GrantLogReader, RevokeLogReader, ListLogReaders)
	}
	for k, want := range map[Kind]string{GrantUpload: "GrantUpload", RevokeUpload: "RevokeUpload", ListUploadGrants: "ListUploadGrants",
		GrantLogReader: "GrantLogReader", RevokeLogReader: "RevokeLogReader", ListLogReaders: "ListLogReaders"} {
		if got := k.String(); got != want {
			t.Errorf("String = %q, want %q", got, want)
		}
	}
	key, signer := mustKey(t)
	sig, err := Sign(testDomain, Statement{Kind: ListUploadGrants, SignedAt: 9}, key)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := Recover(testDomain, Statement{Kind: List, SignedAt: 9}, sig); got == signer {
		t.Fatal("a ListUploadGrants signature recovers to its signer as a List")
	}
	// LG-03: a ListLogReaders is neither a List nor a ListUploadGrants.
	sig, err = Sign(testDomain, Statement{Kind: ListLogReaders, SignedAt: 9}, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []Kind{List, ListUploadGrants} {
		if got, _ := Recover(testDomain, Statement{Kind: k, SignedAt: 9}, sig); got == signer {
			t.Errorf("a ListLogReaders signature recovers to its signer as a %s", k)
		}
	}
}

var testListUploads = Statement{Kind: ListUploads, Label: []byte("zg-kv"), SignedAt: 1_800_000_000}

// LU-16: a ListUploads's type is exactly the overview's, its digest
// EIP-712's as a wallet computes it, and it recovers its signer.
func TestListUploadsStatementIsEIP712(t *testing.T) {
	if listUploadsType != "ListUploads(bytes label,uint64 signedAt)" {
		t.Errorf("ListUploads type %q", listUploadsType)
	}
	if ListUploads != 14 || ListUploads.String() != "ListUploads" {
		t.Errorf("kind %d %q, want 14 ListUploads", ListUploads, ListUploads)
	}
	td := apitypes.TypedData{
		Types: apitypes.Types{
			"EIP712Domain": {
				{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
				{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
			},
			"ListUploads": {{Name: "label", Type: "bytes"}, {Name: "signedAt", Type: "uint64"}},
		},
		PrimaryType: "ListUploads",
		Domain: apitypes.TypedDataDomain{
			Name: Name, Version: Version,
			ChainId:           (*math.HexOrDecimal256)(new(big.Int).SetUint64(testDomain.ChainID)),
			VerifyingContract: testDomain.VerifyingContract.Hex(),
		},
		Message: apitypes.TypedDataMessage{
			"label":    hexutil.Bytes(testListUploads.Label),
			"signedAt": new(big.Int).SetUint64(testListUploads.SignedAt),
		},
	}
	want, _, err := apitypes.TypedDataAndHash(td)
	if err != nil {
		t.Fatal(err)
	}
	if got := testDomain.Digest(testListUploads); !bytes.Equal(got[:], want) {
		t.Errorf("digest = %x, want EIP-712's %x", got, want)
	}
	key, addr := mustKey(t)
	sig, err := Sign(testDomain, testListUploads, key)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Recover(testDomain, testListUploads, sig); err != nil || got != addr {
		t.Errorf("recovers %s (%v), want %s", got, err, addr)
	}
	if got, _ := Recover(testDomain, Statement{Kind: List, SignedAt: testListUploads.SignedAt}, sig); got == addr {
		t.Error("a ListUploads signature recovers to its signer as a List")
	}
}

// LU-16: the label is part of what a ListUploads signs, and it travels
// through Proto and FromProto unchanged with no owner, data hash, file
// size, grantee or cap; one carried with any of them is invalid.
func TestListUploadsStatementRoundTrip(t *testing.T) {
	other := testListUploads
	other.Label = []byte("zg-kw")
	if testDomain.Digest(testListUploads) == testDomain.Digest(other) {
		t.Error("ListUploads under two labels have one digest")
	}
	sig := bytes.Repeat([]byte{7}, 65)
	a := testListUploads.Proto(sig)
	if len(a.GetDataHash()) != 0 || a.GetFileSize() != 0 || a.GetOwner() != "" || a.GetGrantee() != "" || a.GetDailyByteCap() != 0 {
		t.Errorf("a ListUploads carries %+v", a)
	}
	if !bytes.Equal(a.GetLabel(), testListUploads.Label) {
		t.Errorf("a ListUploads carries label %x", a.GetLabel())
	}
	if back, got, err := FromProto(ListUploads, a); err != nil || !same(back, testListUploads) || !bytes.Equal(got, sig) {
		t.Errorf("round trip = %+v %x %v", back, got, err)
	}
	for name, bad := range map[string]*layoutv1.RelayAuthorization{
		"a data hash": {Label: []byte("zg-kv"), DataHash: make([]byte, 32), SignedAt: 1},
		"a file size": {Label: []byte("zg-kv"), FileSize: 1, SignedAt: 1},
		"an owner":    {Label: []byte("zg-kv"), Owner: testOwner, SignedAt: 1},
		"a grantee":   {Label: []byte("zg-kv"), Grantee: testGrantee, SignedAt: 1},
		"a cap":       {Label: []byte("zg-kv"), DailyByteCap: 1, SignedAt: 1},
	} {
		if _, _, err := FromProto(ListUploads, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("a ListUploads with %s: %v, want ErrInvalid", name, err)
		}
	}
}

var (
	testGrantLogReader  = Statement{Kind: GrantLogReader, Grantee: testGrantee, Label: []byte("zg-kv"), SignedAt: 1_800_000_000}
	testRevokeLogReader = Statement{Kind: RevokeLogReader, Grantee: testGrantee, Label: []byte("zg-kv"), SignedAt: 1_800_000_000}
	testListLogReaders  = Statement{Kind: ListLogReaders, SignedAt: 1_800_000_000}
	testLogReaderStmts  = []Statement{testGrantLogReader, testRevokeLogReader, testListLogReaders}
)

// LG-03: the log-reader statements' types are exactly the spec's (§7.1), the
// reader signed as the type's reader, their digests EIP-712's as a wallet
// computes them, and each recovers its signer.
func TestLogReaderStatementsAreEIP712(t *testing.T) {
	for k, want := range map[Kind]string{
		GrantLogReader:  "GrantLogReader(string reader,bytes label,uint64 signedAt)",
		RevokeLogReader: "RevokeLogReader(string reader,bytes label,uint64 signedAt)",
		ListLogReaders:  "ListLogReaders(uint64 signedAt)",
	} {
		got := map[Kind]string{GrantLogReader: grantLogReaderType, RevokeLogReader: revokeLogReaderType, ListLogReaders: listLogReadersType}[k]
		if got != want {
			t.Errorf("%s type %q, want %q", k, got, want)
		}
	}
	key, addr := mustKey(t)
	readerAndLabel := []apitypes.Type{{Name: "reader", Type: "string"}, {Name: "label", Type: "bytes"}, {Name: "signedAt", Type: "uint64"}}
	for _, s := range testLogReaderStmts {
		td := apitypes.TypedData{
			Types: apitypes.Types{
				"EIP712Domain": {
					{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
					{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
				},
				"GrantLogReader":  readerAndLabel,
				"RevokeLogReader": readerAndLabel,
				"ListLogReaders":  {{Name: "signedAt", Type: "uint64"}},
			},
			PrimaryType: s.Kind.String(),
			Domain: apitypes.TypedDataDomain{
				Name: Name, Version: Version,
				ChainId:           (*math.HexOrDecimal256)(new(big.Int).SetUint64(testDomain.ChainID)),
				VerifyingContract: testDomain.VerifyingContract.Hex(),
			},
			Message: apitypes.TypedDataMessage{"signedAt": new(big.Int).SetUint64(s.SignedAt)},
		}
		if s.Kind != ListLogReaders {
			td.Message["reader"], td.Message["label"] = s.Grantee, hexutil.Bytes(s.Label)
		}
		want, _, err := apitypes.TypedDataAndHash(td)
		if err != nil {
			t.Fatal(err)
		}
		if got := testDomain.Digest(s); !bytes.Equal(got[:], want) {
			t.Errorf("%s digest = %x, want EIP-712's %x", s.Kind, got, want)
		}
		sig, err := Sign(testDomain, s, key)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Recover(testDomain, s, sig); err != nil || got != addr {
			t.Errorf("%s recovers %s (%v), want %s", s.Kind, got, err, addr)
		}
	}
}

// LG-03: reader and label are each part of what a GrantLogReader and a
// RevokeLogReader sign, and neither verifies as the other or as an upload
// grant; each log-reader statement travels through Proto and FromProto
// unchanged, the reader as the grantee, with no owner, data hash, file size
// or cap. A grant or a revoke without a reader or a label is invalid, as is
// a ListLogReaders with a grantee or a label.
func TestLogReaderStatementsRoundTrip(t *testing.T) {
	otherReader, otherLabel := testGrantLogReader, testGrantLogReader
	otherReader.Grantee = testOwner
	otherLabel.Label = []byte("zg-kw")
	asRevokeUpload := testRevokeLogReader
	asRevokeUpload.Kind = RevokeUpload
	seen := map[common.Hash]bool{}
	all := []Statement{testGrantLogReader, otherReader, otherLabel, testRevokeLogReader, asRevokeUpload, testListLogReaders}
	for _, s := range all {
		seen[testDomain.Digest(s)] = true
	}
	if len(seen) != len(all) {
		t.Errorf("%d distinct digests over %d statements", len(seen), len(all))
	}
	sig := bytes.Repeat([]byte{7}, 65)
	for _, s := range testLogReaderStmts {
		a := s.Proto(sig)
		if len(a.GetDataHash()) != 0 || a.GetFileSize() != 0 || a.GetOwner() != "" || a.GetDailyByteCap() != 0 {
			t.Errorf("%s carries %+v", s.Kind, a)
		}
		if a.GetGrantee() != s.Grantee || !bytes.Equal(a.GetLabel(), s.Label) {
			t.Errorf("%s carries grantee %q, label %x", s.Kind, a.GetGrantee(), a.GetLabel())
		}
		if back, got, err := FromProto(s.Kind, a); err != nil || !same(back, s) || !bytes.Equal(got, sig) {
			t.Errorf("%s round trip = %+v %x %v", s.Kind, back, got, err)
		}
		bad := map[string]*layoutv1.RelayAuthorization{
			"a data hash": {Grantee: s.Grantee, Label: s.Label, DataHash: make([]byte, 32), SignedAt: 1},
			"a file size": {Grantee: s.Grantee, Label: s.Label, FileSize: 1, SignedAt: 1},
			"an owner":    {Grantee: s.Grantee, Label: s.Label, Owner: testOwner, SignedAt: 1},
			"a cap":       {Grantee: s.Grantee, Label: s.Label, DailyByteCap: 1, SignedAt: 1},
		}
		if s.Kind == ListLogReaders {
			bad["a grantee"] = &layoutv1.RelayAuthorization{Grantee: testGrantee, SignedAt: 1}
			bad["a label"] = &layoutv1.RelayAuthorization{Label: []byte("zg-kv"), SignedAt: 1}
		} else {
			bad["no reader"] = &layoutv1.RelayAuthorization{Label: s.Label, SignedAt: 1}
			bad["no label"] = &layoutv1.RelayAuthorization{Grantee: s.Grantee, SignedAt: 1}
		}
		for name, a := range bad {
			if _, _, err := FromProto(s.Kind, a); !errors.Is(err, ErrInvalid) {
				t.Errorf("a %s with %s: %v, want ErrInvalid", s.Kind, name, err)
			}
		}
	}
}
