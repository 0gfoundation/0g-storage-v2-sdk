package relayauth

import (
	"bytes"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

const testPayer = "0193a8f0-6c1e-7a00-8000-00000000000b"

var (
	testPay       = Statement{Kind: PayForDownloads, Owner: testOwner, DataHash: testUpload.DataHash, SignedAt: 1_800_000_000}
	testPayObject = Statement{Kind: PayForDownloads, Owner: testOwner, DataHash: testUpload.DataHash, Object: true, SignedAt: 1_800_000_000}
	testStop      = Statement{Kind: StopPaying, Owner: testOwner, DataHash: testUpload.DataHash, SignedAt: 1_800_000_000}
)

// A PayForDownloads and a StopPaying hash as a wallet hashes their typed
// data (paid-by-design.md §4).
func TestThePayersStatementsAreEIP712(t *testing.T) {
	for _, s := range []Statement{testPay, testPayObject, testStop} {
		td := apitypes.TypedData{
			Types: apitypes.Types{
				"EIP712Domain": {
					{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
					{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
				},
				"PayForDownloads": {
					{Name: "owner", Type: "string"}, {Name: "dataHash", Type: "bytes32"},
					{Name: "object", Type: "bool"}, {Name: "signedAt", Type: "uint64"},
				},
				"StopPaying": {{Name: "owner", Type: "string"}, {Name: "dataHash", Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}},
			},
			PrimaryType: s.Kind.String(),
			Domain: apitypes.TypedDataDomain{
				Name: Name, Version: Version,
				ChainId:           (*math.HexOrDecimal256)(new(big.Int).SetUint64(testDomain.ChainID)),
				VerifyingContract: testDomain.VerifyingContract.Hex(),
			},
			Message: apitypes.TypedDataMessage{"owner": s.Owner, "dataHash": s.DataHash.Hex(), "signedAt": new(big.Int).SetUint64(s.SignedAt)},
		}
		if s.Kind == PayForDownloads {
			td.Message["object"] = s.Object
		}
		want, _, err := apitypes.TypedDataAndHash(td)
		if err != nil {
			t.Fatal(err)
		}
		if got := testDomain.Digest(s); !bytes.Equal(got[:], want) {
			t.Errorf("%s (object %t) digest = %x, want EIP-712's %x", s.Kind, s.Object, got, want)
		}
	}
}

// An agreement covers the file's owner, its content and whether it is for an
// object's pieces too, and a stop the first two: none is another's, whatever
// field differs.
func TestThePayersStatementsCoverEachField(t *testing.T) {
	seen := map[common.Hash]string{}
	for name, s := range map[string]Statement{
		"an agreement":             testPay,
		"for an object":            testPayObject,
		"another owner's file":     {Kind: PayForDownloads, Owner: testPayer, DataHash: testPay.DataHash, SignedAt: testPay.SignedAt},
		"other content":            {Kind: PayForDownloads, Owner: testOwner, DataHash: common.Hash{1}, SignedAt: testPay.SignedAt},
		"another time":             {Kind: PayForDownloads, Owner: testOwner, DataHash: testPay.DataHash, SignedAt: testPay.SignedAt + 1},
		"a stop":                   testStop,
		"another owner's stop":     {Kind: StopPaying, Owner: testPayer, DataHash: testStop.DataHash, SignedAt: testStop.SignedAt},
		"a publish of the content": {Kind: Publish, DataHash: testPay.DataHash, PaidBy: testOwner, SignedAt: testPay.SignedAt},
	} {
		d := testDomain.Digest(s)
		if other, dup := seen[d]; dup {
			t.Errorf("%s and %s have one digest", name, other)
		}
		seen[d] = name
	}
}

// A StopPaying travels on its call with the owner it names, which it needs;
// a PayForDownloads travels in the publish's own fields, never as a
// statement a relayer carries.
func TestAStopIsCarriedAndAnAgreementIsNot(t *testing.T) {
	sig := bytes.Repeat([]byte{7}, 65)
	a := testStop.Proto(sig)
	if a.GetOwner() != testOwner || !bytes.Equal(a.GetDataHash(), testStop.DataHash[:]) {
		t.Errorf("a stop carries owner %q, hash %x", a.GetOwner(), a.GetDataHash())
	}
	if back, got, err := FromProto(StopPaying, a); err != nil || !same(back, testStop) || !bytes.Equal(got, sig) {
		t.Errorf("round trip = %+v %v, want %+v", back, err, testStop)
	}
	for name, spoil := range map[string]func(*layoutv1.RelayAuthorization){
		"no owner":     func(a *layoutv1.RelayAuthorization) { a.Owner = "" },
		"a label":      func(a *layoutv1.RelayAuthorization) { a.Label = []byte("l") },
		"a payer":      func(a *layoutv1.RelayAuthorization) { a.PaidBy = testPayer },
		"a grantee":    func(a *layoutv1.RelayAuthorization) { a.Grantee = testPayer },
		"a short hash": func(a *layoutv1.RelayAuthorization) { a.DataHash = a.DataHash[:31] },
	} {
		bad := testStop.Proto(sig)
		spoil(bad)
		if _, _, err := FromProto(StopPaying, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("a stop with %s: %v, want ErrInvalid", name, err)
		}
	}
	if _, _, err := FromProto(PayForDownloads, testStop.Proto(sig)); !errors.Is(err, ErrInvalid) {
		t.Errorf("a carried agreement: %v, want ErrInvalid", err)
	}
	defer func() {
		if recover() == nil {
			t.Error("Proto carries an agreement")
		}
	}()
	testPay.Proto(sig)
}

// An agreement recovers to its signer only for the file it names, and as an
// object's only when signed as one.
func TestAnAgreementRecoversItsSignerForItsFileAlone(t *testing.T) {
	key, addr := mustKey(t)
	p, err := Agree(testDomain, testPayer, testPay, key)
	if err != nil {
		t.Fatal(err)
	}
	if p.Account != testPayer || p.SignedAt != testPay.SignedAt {
		t.Fatalf("Agree = %+v", p)
	}
	if got, err := Recover(testDomain, testPay, p.Signature); err != nil || got != addr {
		t.Errorf("recovers %s (%v), want %s", got, err, addr)
	}
	if got, err := Recover(testDomain, testPayObject, p.Signature); err == nil && got == addr {
		t.Error("a file's agreement recovers its signer for an object")
	}
}

// A payer is passed on as text: "owner", nothing for each reader, or an
// agreement, which names the account, its time and its signature. Anything
// else, a bare account id among it, is refused.
func TestPayerText(t *testing.T) {
	sig := bytes.Repeat([]byte{0xab}, 65)
	hexSig := strings.Repeat("ab", 65)
	for text, want := range map[string]Payer{
		"":                                  {},
		"owner":                             {Account: PaidByOwner},
		testPayer + ".1800000000." + hexSig: {Account: testPayer, SignedAt: 1_800_000_000, Signature: sig},
	} {
		got, err := ParsePayer(text)
		if err != nil || got.Account != want.Account || got.SignedAt != want.SignedAt || !bytes.Equal(got.Signature, want.Signature) {
			t.Errorf("ParsePayer(%q) = %+v, %v", text, got, err)
		}
		if s := want.String(); s != text {
			t.Errorf("String = %q, want %q", s, text)
		}
	}
	for name, bad := range map[string]string{
		"a bare account id":      testPayer,
		"no time":                testPayer + ".." + hexSig,
		"time zero":              testPayer + ".0." + hexSig,
		"a signed time":          testPayer + ".+1800000000." + hexSig,
		"a time led by 0":        testPayer + ".01800000000." + hexSig,
		"a time past 64 bits":    testPayer + ".18446744073709551616." + hexSig,
		"a short signature":      testPayer + ".1800000000." + hexSig[2:],
		"a signature in capital": testPayer + ".1800000000." + strings.ToUpper(hexSig),
		"0x before it":           testPayer + ".1800000000.0x" + hexSig,
		"a fourth part":          testPayer + ".1800000000." + hexSig + ".",
		"a space after":          testPayer + ".1800000000." + hexSig + " ",
		"an id in capitals":      strings.ToUpper(testPayer) + ".1800000000." + hexSig,
		"the owner's agreement":  "owner.1800000000." + hexSig,
		"no account":             ".1800000000." + hexSig,
		"another word":           "readers",
	} {
		if p, err := ParsePayer(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %+v, %v; want ErrInvalid", name, p, err)
		}
	}
}
