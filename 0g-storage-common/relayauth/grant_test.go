package relayauth

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"google.golang.org/protobuf/proto"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

var (
	testRead       = Statement{Kind: Read, DataHash: testUpload.DataHash, SignedAt: 1_762_000_000, ExpiresAt: 1_762_086_400}
	testReadObject = Statement{Kind: ReadObject, DataHash: common.HexToHash("0x" + strings.Repeat("7a", 32)), SignedAt: 1_762_000_000, ExpiresAt: 1_762_086_400}
)

// A grant's digest is EIP-712's in the relayauth domain, computed as a wallet
// computes it; signed under another chain or another verifying contract it
// recovers someone else (private-reads-design.md §6.1).
func TestGrantDigestsAreEIP712InTheRelayDomain(t *testing.T) {
	key, addr := mustKey(t)
	for _, s := range []Statement{testRead, testReadObject} {
		hashField := map[Kind]string{Read: "dataHash", ReadObject: "objectId"}[s.Kind]
		td := apitypes.TypedData{
			Types: apitypes.Types{
				"EIP712Domain": {
					{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
					{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
				},
				s.Kind.String(): {{Name: hashField, Type: "bytes32"}, {Name: "signedAt", Type: "uint64"}, {Name: "expiresAt", Type: "uint64"}},
			},
			PrimaryType: s.Kind.String(),
			Domain: apitypes.TypedDataDomain{
				Name: Name, Version: Version,
				ChainId:           (*math.HexOrDecimal256)(new(big.Int).SetUint64(testDomain.ChainID)),
				VerifyingContract: testDomain.VerifyingContract.Hex(),
			},
			Message: apitypes.TypedDataMessage{hashField: s.DataHash.Hex(),
				"signedAt": new(big.Int).SetUint64(s.SignedAt), "expiresAt": new(big.Int).SetUint64(s.ExpiresAt)},
		}
		want, _, err := apitypes.TypedDataAndHash(td)
		if err != nil {
			t.Fatal(err)
		}
		if got := testDomain.Digest(s); !bytes.Equal(got[:], want) {
			t.Errorf("%s digest = %x, want EIP-712's %x", s.Kind, got, want)
		}
		for _, other := range []Domain{{ChainID: 16601, VerifyingContract: testDomain.VerifyingContract},
			{ChainID: testDomain.ChainID, VerifyingContract: common.HexToAddress("0x01")}} {
			sig, err := Sign(other, s, key)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := Recover(testDomain, s, sig); err == nil && got == addr {
				t.Errorf("%s signed under %+v recovers the signer under the deployment's domain", s.Kind, other)
			}
		}
	}
}

// A grant never travels as a RelayAuthorization: read from one it is
// invalid, and making one of it is its caller's bug.
func TestGrantsAreNeverCarried(t *testing.T) {
	sig := bytes.Repeat([]byte{7}, 65)
	for _, k := range []Kind{Read, ReadObject} {
		if _, _, err := FromProto(k, testDelete.Proto(sig)); !errors.Is(err, ErrInvalid) {
			t.Errorf("FromProto(%s) err = %v, want ErrInvalid", k, err)
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s.Proto did not panic", k)
				}
			}()
			Statement{Kind: k, DataHash: testUpload.DataHash, SignedAt: 1, ExpiresAt: 2}.Proto(sig)
		}()
	}
}

// No grant verifies as another statement naming the same content, nor
// another statement as a grant (§6.1, "Their own types").
func TestNoGrantVerifiesAsAnotherStatement(t *testing.T) {
	key, addr := mustKey(t)
	kinds := []Kind{Read, ReadObject, Delete, HotDownload, Publish, PublishObject, Unpublish, EndReadGrants}
	for _, a := range kinds {
		s := Statement{Kind: a, DataHash: testUpload.DataHash, SignedAt: 1_762_000_000}
		if a == Read || a == ReadObject {
			s.ExpiresAt = 1_762_086_400
		}
		sig, err := Sign(testDomain, s, key)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range kinds {
			if a == b || (a != Read && a != ReadObject && b != Read && b != ReadObject) {
				continue
			}
			as := s
			as.Kind = b
			if b != Read && b != ReadObject {
				as.ExpiresAt = 0
			} else {
				as.ExpiresAt = 1_762_086_400
			}
			if got, err := Recover(testDomain, as, sig); err == nil && got == addr {
				t.Errorf("a %s's signature recovers its signer as a %s", a, b)
			}
		}
	}
}

func TestReadKindsNameTheirTypes(t *testing.T) {
	if Read != 9 || ReadObject != 10 {
		t.Errorf("Read = %d, ReadObject = %d, want 9 and 10", Read, ReadObject)
	}
	if Read.String() != "Read" || ReadObject.String() != "ReadObject" {
		t.Errorf("names %q %q", Read.String(), ReadObject.String())
	}
}

func mustGrant(t *testing.T, object bool) Grant {
	t.Helper()
	key, _ := mustKey(t)
	g, err := SignGrant(testDomain, object, testUpload.DataHash, 1_762_000_000, 1_762_086_400, key)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// A grant encodes to 152 base64url characters of its 114 bytes, type ‖ hash
// ‖ signedAt ‖ expiresAt ‖ signature, and parses back to itself (§6.1).
func TestAGrantRoundTrips(t *testing.T) {
	for _, object := range []bool{false, true} {
		g := mustGrant(t, object)
		enc := g.Encode()
		if len(enc) != GrantEncodedLen || strings.Trim(enc, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			t.Fatalf("encoding %q is not %d base64url characters", enc, GrantEncodedLen)
		}
		raw, err := base64.RawURLEncoding.DecodeString(enc)
		if err != nil || len(raw) != GrantSize {
			t.Fatalf("decodes to %d bytes (%v), want %d", len(raw), err, GrantSize)
		}
		wantType := byte(1)
		if object {
			wantType = 2
		}
		if raw[0] != wantType || !bytes.Equal(raw[1:33], testUpload.DataHash[:]) ||
			binary.BigEndian.Uint64(raw[33:41]) != 1_762_000_000 || binary.BigEndian.Uint64(raw[41:49]) != 1_762_086_400 ||
			!bytes.Equal(raw[49:], g.Signature) || raw[113] > 1 {
			t.Errorf("object %v: bytes %x", object, raw)
		}
		back, err := ParseGrant(enc)
		if err != nil || back.Object != g.Object || back.Hash != g.Hash || back.SignedAt != g.SignedAt ||
			back.ExpiresAt != g.ExpiresAt || !bytes.Equal(back.Signature, g.Signature) {
			t.Errorf("object %v: parsed %+v (%v), want %+v", object, back, err, g)
		}
		if want := (Statement{Kind: Read, DataHash: g.Hash, SignedAt: g.SignedAt, ExpiresAt: g.ExpiresAt}); object {
			want.Kind = ReadObject
			if !reflect.DeepEqual(g.Statement(), want) {
				t.Errorf("statement %+v, want %+v", g.Statement(), want)
			}
		} else if !reflect.DeepEqual(g.Statement(), want) {
			t.Errorf("statement %+v, want %+v", g.Statement(), want)
		}
	}
}

// Padding, the standard alphabet, another length and a type other than 1 or
// 2 are malformed (§6.1).
func TestParseGrantIsStrict(t *testing.T) {
	enc := mustGrant(t, false).Encode()
	raw, _ := base64.RawURLEncoding.DecodeString(enc)
	retyped := func(b byte) string {
		r := bytes.Clone(raw)
		r[0] = b
		return base64.RawURLEncoding.EncodeToString(r)
	}
	for name, bad := range map[string]string{
		"151 characters": enc[:151],
		"153 characters": enc + "A",
		"padded":         enc[:150] + "==",
		"a +":            "+" + enc[1:],
		"a /":            "/" + enc[1:],
		"type 0":         retyped(0),
		"type 3":         retyped(3),
		"empty":          "",
	} {
		if _, err := ParseGrant(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// A grant pasted with a stray character, from a terminal or a URL encoder,
// is malformed, never read as a neighbouring grant.
func TestParseGrantRefusesPastedNoise(t *testing.T) {
	enc := mustGrant(t, false).Encode()
	for name, bad := range map[string]string{
		"a newline":         enc + "\n",
		"a space":           enc + " ",
		"a last newline":    enc[:151] + "\n",
		"an encoded =":      enc + "%3D",
		"a leading space":   " " + enc,
		"a last space":      enc[:151] + " ",
		"a carriage return": enc + "\r\n",
	} {
		if _, err := ParseGrant(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// A grant travels to the layout as a layout.v1.ReadGrant and back unchanged;
// a hash or signature of another length, or no message, is invalid.
func TestGrantProtoRoundTrips(t *testing.T) {
	for _, object := range []bool{false, true} {
		g := mustGrant(t, object)
		p := g.Proto()
		if !proto.Equal(p, &layoutv1.ReadGrant{DataHash: g.Hash[:], SignedAt: g.SignedAt, ExpiresAt: g.ExpiresAt, Signature: g.Signature, Object: object}) {
			t.Errorf("proto %v", p)
		}
		back, err := GrantFromProto(p)
		if err != nil || back.Encode() != g.Encode() {
			t.Errorf("object %v: back %+v (%v), want %+v", object, back, err, g)
		}
	}
	g := mustGrant(t, false)
	short, unsigned := g.Proto(), g.Proto()
	short.DataHash = short.DataHash[:31]
	unsigned.Signature = unsigned.Signature[:64]
	for name, p := range map[string]*layoutv1.ReadGrant{"a 31-byte hash": short, "a 64-byte signature": unsigned, "nil": nil} {
		if _, err := GrantFromProto(p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// Signer is the key that signed the grant's own type; a wallet's V of 27 is
// invalid, and a ReadObject grant read as a Read recovers someone else.
func TestSignerRecoversTheKey(t *testing.T) {
	_, addr := mustKey(t)
	g := mustGrant(t, true)
	if got, err := g.Signer(testDomain); err != nil || got != addr {
		t.Errorf("signer %s (%v), want %s", got, err, addr)
	}
	v27 := g
	v27.Signature = bytes.Clone(g.Signature)
	v27.Signature[64] += 27
	if _, err := v27.Signer(testDomain); !errors.Is(err, ErrInvalid) {
		t.Errorf("V of 27: err = %v, want ErrInvalid", err)
	}
	flipped := g
	flipped.Object = false
	if got, err := flipped.Signer(testDomain); err == nil && got == addr {
		t.Error("a ReadObject grant read as a Read recovers its signer")
	}
}

// Check runs the token checks 3 and 4 of §6.2 at each boundary: expiry
// first, then the window, the order of the times and the longest life.
func TestCheckAtEachBoundary(t *testing.T) {
	const signed, window = 1_762_000_000, 900 * time.Second
	at := func(n uint64) time.Time { return time.Unix(int64(n), 0) }
	grant := func(signedAt, expiresAt uint64) Grant {
		return Grant{Hash: testUpload.DataHash, SignedAt: signedAt, ExpiresAt: expiresAt}
	}
	e := uint64(signed + 86_400)
	for _, c := range []struct {
		name string
		g    Grant
		now  uint64
		want error
	}{
		{"at its expiry", grant(signed, e), e, nil},
		{"a second past its expiry", grant(signed, e), e + 1, ErrGrantExpired},
		{"the longest life", grant(signed, signed+604_800), signed, nil},
		{"a second longer", grant(signed, signed+604_801), signed, ErrInvalid},
		{"signed a window ahead", grant(signed+900, e), signed, nil},
		{"signed past the window", grant(signed+901, e), signed, ErrInvalid},
		{"signed after it expires", grant(e+1, e), e, ErrInvalid},
		{"expired and too long", grant(signed, signed+604_801), signed + 604_802, ErrGrantExpired},
	} {
		if err := c.g.Check(at(c.now), window, MaxGrantLife); !errors.Is(err, c.want) || (c.want == nil) != (err == nil) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	g := grant(signed, e)
	if g.Expired(at(e)) || !g.Expired(at(e+1)) {
		t.Errorf("Expired at %d = %v, at %d = %v; want false, true", e, g.Expired(at(e)), e+1, g.Expired(at(e+1)))
	}
}
