package authtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
)

func TestBindingRoundTrip(t *testing.T) {
	cases := []struct {
		name           string
		bindingContext string
		providerID     uint64
	}{
		{"node", NodeCertContext, 7},
		{"layout", LayoutCertContext, LayoutProviderID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key, err := crypto.GenerateKey()
			if err != nil {
				t.Fatalf("GenerateKey: %v", err)
			}
			id, err := NewIdentity(tc.bindingContext, tc.providerID, key)
			if err != nil {
				t.Fatalf("NewIdentity: %v", err)
			}

			// Re-parse the DER bytes rather than trusting any cached Leaf:
			// this is exactly what a verifier at the other end of a TLS
			// handshake sees.
			leaf, err := x509.ParseCertificate(id.TLSCert.Certificate[0])
			if err != nil {
				t.Fatalf("ParseCertificate: %v", err)
			}
			pid, signer, err := VerifyBinding(tc.bindingContext, leaf)
			if err != nil {
				t.Fatalf("VerifyBinding: %v", err)
			}
			if pid != tc.providerID {
				t.Errorf("providerID = %d, want %d", pid, tc.providerID)
			}
			if want := crypto.PubkeyToAddress(key.PublicKey); signer != want {
				t.Errorf("signer = %s, want %s", signer, want)
			}
		})
	}
}

// selfSignWithExtensions mints a throwaway self-signed P-256 cert carrying
// exactly the given extensions, for crafting malformed bindings.
func selfSignWithExtensions(t *testing.T, exts []pkix.Extension) *x509.Certificate {
	t.Helper()
	return selfSignKeyWithExtensions(t, mustGenP256(t), exts)
}

func mustGenP256(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	tlsKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	return tlsKey
}

func selfSignKeyWithExtensions(t *testing.T, tlsKey *ecdsa.PrivateKey, exts []pkix.Extension) *x509.Certificate {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber:    big.NewInt(1),
		NotBefore:       time.Now().Add(-time.Hour),
		NotAfter:        time.Now().Add(time.Hour),
		ExtraExtensions: exts,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &tlsKey.PublicKey, tlsKey)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	return leaf
}

// bindingExtension extracts the raw binding extension bytes from a cert
// minted by NewIdentity, so negative cases can transplant or truncate it.
func bindingExtension(t *testing.T, leaf *x509.Certificate) []byte {
	t.Helper()
	for _, ext := range leaf.Extensions {
		if ext.Id.Equal(bindingOID) {
			return ext.Value
		}
	}
	t.Fatal("minted cert has no binding extension")
	return nil
}

func TestVerifyBindingRejections(t *testing.T) {
	identityKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	identityAddr := crypto.PubkeyToAddress(identityKey.PublicKey)
	const pid = uint64(7)

	id, err := NewIdentity(NodeCertContext, pid, identityKey)
	if err != nil {
		t.Fatalf("NewIdentity: %v", err)
	}
	genuine := id.TLSCert.Leaf
	genuineExt := bindingExtension(t, genuine)

	cases := []struct {
		name           string
		bindingContext string
		leaf           *x509.Certificate
		// wantErr means the cert is structurally malformed and must be
		// refused before any recovery happens. Cases without it carry a
		// well-formed 65-byte signature, so recovery may mechanically
		// succeed — the defense is that the recovered signer cannot be
		// the identity address (asserted below for every case).
		wantErr bool
	}{
		{
			name:           "wrong bindingContext",
			bindingContext: LayoutCertContext,
			leaf:           genuine,
		},
		{
			name:           "mutated SPKI keeps old extension",
			bindingContext: NodeCertContext,
			leaf: selfSignWithExtensions(t, []pkix.Extension{
				{Id: bindingOID, Value: genuineExt},
			}),
		},
		{
			name:           "truncated extension",
			bindingContext: NodeCertContext,
			leaf: selfSignWithExtensions(t, []pkix.Extension{
				{Id: bindingOID, Value: genuineExt[:len(genuineExt)-1]},
			}),
			wantErr: true,
		},
		{
			name:           "oversized extension",
			bindingContext: NodeCertContext,
			leaf: selfSignWithExtensions(t, []pkix.Extension{
				{Id: bindingOID, Value: append(append([]byte{}, genuineExt...), 0x00)},
			}),
			wantErr: true,
		},
		{
			name:           "absent extension",
			bindingContext: NodeCertContext,
			leaf:           selfSignWithExtensions(t, nil),
			wantErr:        true,
		},
		{
			name:           "providerID mismatch between extension and digest",
			bindingContext: NodeCertContext,
			leaf: func() *x509.Certificate {
				// Sign the digest for providerID 9 but claim providerID 7
				// in the extension prefix: the verifier must recompute the
				// digest from the claimed value, breaking recovery.
				tlsKey := mustGenP256(t)
				spki, err := x509.MarshalPKIXPublicKey(&tlsKey.PublicKey)
				if err != nil {
					t.Fatalf("MarshalPKIXPublicKey: %v", err)
				}
				sig, err := crypto.Sign(bindingDigest(NodeCertContext, 9, spki), identityKey)
				if err != nil {
					t.Fatalf("Sign: %v", err)
				}
				ext := binary.BigEndian.AppendUint64(nil, pid)
				ext = append(ext, sig...)
				return selfSignKeyWithExtensions(t, tlsKey, []pkix.Extension{{Id: bindingOID, Value: ext}})
			}(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPID, signer, err := VerifyBinding(tc.bindingContext, tc.leaf)
			if tc.wantErr && err == nil {
				t.Fatalf("VerifyBinding = (%d, %s, nil), want error", gotPID, signer)
			}
			if err == nil && signer == identityAddr {
				t.Fatalf("VerifyBinding recovered the identity address %s from a tampered cert", signer)
			}
		})
	}
}

// ── identity-key curve guard (issue #231) ────────────────────────────────────

// A key on the wrong curve is refused, rather than signed anyway.
//
// This is the case go-ethereum's crypto.Sign does NOT catch on the default cgo
// build: it pads the scalar and signs, minting a binding whose ecrecover yields a
// garbage address. Nothing downstream can tell that from a legitimate binding for
// an unknown key, so the only place the difference is still knowable is here.
func TestNewIdentityRejectsForeignCurve(t *testing.T) {
	for _, curve := range []elliptic.Curve{elliptic.P256(), elliptic.P384(), elliptic.P521()} {
		key, err := ecdsa.GenerateKey(curve, rand.Reader)
		if err != nil {
			t.Fatalf("GenerateKey(%s): %v", curve.Params().Name, err)
		}
		id, err := NewIdentity(NodeCertContext, 7, key)
		if err == nil {
			t.Errorf("NewIdentity with a %s key succeeded, want a refusal", curve.Params().Name)
			continue
		}
		if id != nil {
			t.Errorf("NewIdentity with a %s key returned a non-nil identity alongside its error",
				curve.Params().Name)
		}
		// The message must name the curve that was supplied: an operator who
		// generated the wrong key type needs to know which one they have.
		if !strings.Contains(err.Error(), curve.Params().Name) {
			t.Errorf("error %q does not name the offending curve %s", err, curve.Params().Name)
		}
		if !strings.Contains(err.Error(), "secp256k1") {
			t.Errorf("error %q does not name the required curve", err)
		}
	}
}

// A nil key is a refusal, not a nil-dereference panic.
func TestNewIdentityRejectsNilKey(t *testing.T) {
	if _, err := NewIdentity(NodeCertContext, 7, nil); err == nil {
		t.Fatal("NewIdentity(nil) succeeded, want a refusal")
	}
}

// The guard does not reject the real thing: a secp256k1 key still mints an
// identity whose binding verifies back to its own address. Without this, the two
// tests above would pass on a NewIdentity that refused everything.
func TestNewIdentityAcceptsSecp256k1(t *testing.T) {
	key, err := crypto.GenerateKey() // always S256
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	id, err := NewIdentity(NodeCertContext, 7, key)
	if err != nil {
		t.Fatalf("NewIdentity with a secp256k1 key: %v", err)
	}
	pid, signer, err := VerifyBinding(NodeCertContext, id.TLSCert.Leaf)
	if err != nil {
		t.Fatalf("VerifyBinding: %v", err)
	}
	if pid != 7 {
		t.Errorf("providerID = %d, want 7", pid)
	}
	if want := crypto.PubkeyToAddress(key.PublicKey); signer != want {
		t.Errorf("recovered signer %s, want %s", signer, want)
	}
}
