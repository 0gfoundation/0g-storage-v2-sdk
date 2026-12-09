// Package authtls binds ephemeral self-signed TLS certificates to long-lived
// on-chain secp256k1 identity keys, replacing certificate authorities with
// chain state as the trust root.
//
// Every server (storage node and layout service) mints a fresh ECDSA P-256
// TLS keypair at startup and self-signs a certificate whose custom extension
// carries a signature by the identity key over the certificate's public key.
// Verifiers recover the signer address from that binding and compare it to
// the address the chain says the peer must have — no CA, no cert
// distribution, no pinning. Endpoints are routing hints only; possession of
// the bound TLS private key, proven by the handshake, is what authenticates.
package authtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// Binding contexts domain-separate the two identity kinds: a signature
// minted for a node cert must never verify as a layout-service cert, even
// if the same key were ever used for both roles.
const (
	// NodeCertContext binds a storage node's cert to its provider's
	// Operator key.
	NodeCertContext = "0g-node-cert-v1"
	// LayoutCertContext binds the layout service's cert to the settlement
	// signer key.
	LayoutCertContext = "0g-layout-cert-v1"
	// UserCertContext binds a client's cert to the key of the address an
	// upload is billed to. It is what lets the layout require that a caller
	// naming a payer actually controls it, rather than taking the request's
	// word for it. Minted at LayoutProviderID: a user is not a provider, so
	// the context string alone distinguishes the role.
	UserCertContext = "0g-user-cert-v1"
	// OperatorCertContext binds layoutctl's cert to a key the layout's
	// [auth] operators list names. It authorizes the reconfiguration verbs
	// and nothing else. Also minted at LayoutProviderID.
	//
	// User and operator are deliberately separate contexts rather than one
	// "client" context: a user cert presented to an admin RPC, its binding
	// read under the operator context, recovers an address no allowlist
	// names, so one connection carries one role and a customer's key can
	// never be mistaken for an operator's. A binding read under another
	// context than the one it was minted under still recovers some address,
	// never an error: a role is decided by comparing the address recovered
	// under the context the role expects, never by recovery succeeding.
	OperatorCertContext = "0g-operator-cert-v1"
	// LayoutProviderID is the providerID bound into layout-service certs.
	// The layout service is not a storage provider, so the field is a
	// fixed placeholder; the context string alone distinguishes the roles.
	LayoutProviderID uint64 = 0
)

// bindingOID identifies the X.509 extension that carries the binding. It is
// an arbitrary project-reserved arc under the IANA private-enterprise tree;
// its only job is to not collide with standard extensions.
var bindingOID = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 60723, 1, 1}

// bindingLen is the exact extension size: providerID (8 bytes big-endian)
// followed by a 65-byte compact secp256k1 signature. Anything else is
// malformed and rejected outright — there are no optional fields.
const bindingLen = 8 + 65

// bindingDigest is the message the identity key signs. It commits to the
// context (role separation), the providerID (so a cert for provider A
// cannot be replayed as provider B), and the SPKI DER (so the binding is
// useless with any other TLS keypair).
func bindingDigest(bindingContext string, providerID uint64, spkiDER []byte) []byte {
	var pid [8]byte
	binary.BigEndian.PutUint64(pid[:], providerID)
	return crypto.Keccak256([]byte(bindingContext), pid[:], spkiDER)
}

// Identity is a freshly minted ephemeral TLS keypair (ECDSA P-256) inside a
// self-signed X.509 cert whose binding extension carries: providerID (8B BE)
// || 65B compact secp256k1 signature by the identity key over
// keccak256(bindingContext || providerID(8B BE) || SPKI DER).
type Identity struct{ TLSCert tls.Certificate }

// NewIdentity generates an ephemeral P-256 TLS keypair and self-signs a
// certificate binding it to identityKey (secp256k1). The TLS key never
// leaves the process and is not persisted: a restart simply mints a fresh
// cert, and rotation of trust happens on chain, not in the cert.
func NewIdentity(bindingContext string, providerID uint64, identityKey *ecdsa.PrivateKey) (*Identity, error) {
	// The identity key MUST be secp256k1, because the whole binding rests on
	// ecrecover: VerifyBinding recovers an Ethereum address from this signature
	// and compares it to chain state, and recovery is only meaningful on the
	// curve the chain uses.
	//
	// go-ethereum's crypto.Sign does NOT reject a foreign curve on the default
	// cgo build — it pads the scalar and signs anyway, producing a binding that
	// recovers to a garbage address. Both production callers happen to derive
	// their keys through crypto.HexToECDSA (always S256), and a mismatch would
	// fail closed downstream when the recovered address matched nothing on
	// chain. So this guard fixes no live bug; it makes the LIBRARY safe for the
	// next caller, and turns a silent garbage binding into an error at the one
	// point that can still tell the difference.
	if identityKey == nil {
		return nil, errors.New("authtls: identity key is nil")
	}
	if identityKey.Curve != crypto.S256() {
		return nil, fmt.Errorf("authtls: identity key is on curve %v, want secp256k1: "+
			"the binding is verified by ecrecover, which is only meaningful on the chain's curve",
			curveName(identityKey.Curve))
	}

	tlsKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("authtls: generate TLS key: %w", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&tlsKey.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("authtls: marshal SPKI: %w", err)
	}
	sig, err := crypto.Sign(bindingDigest(bindingContext, providerID, spki), identityKey)
	if err != nil {
		return nil, fmt.Errorf("authtls: sign binding: %w", err)
	}
	binding := binary.BigEndian.AppendUint64(make([]byte, 0, bindingLen), providerID)
	binding = append(binding, sig...)

	// Random serial: uniqueness only matters to CAs, but some TLS caches
	// key on (issuer, serial), and every process mints the same issuer name.
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("authtls: generate serial: %w", err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: bindingContext},
		// NotBefore is backdated to tolerate clock skew between peers.
		// NotAfter is effectively "never": expiry is meaningless for
		// ephemeral self-signed certs — the binding carries the trust,
		// and revocation happens by rotating the identity key on chain.
		NotBefore:   now.Add(-time.Hour),
		NotAfter:    now.AddDate(10, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		ExtraExtensions: []pkix.Extension{
			{Id: bindingOID, Value: binding},
		},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &tlsKey.PublicKey, tlsKey)
	if err != nil {
		return nil, fmt.Errorf("authtls: create certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("authtls: parse minted certificate: %w", err)
	}
	return &Identity{TLSCert: tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  tlsKey,
		Leaf:        leaf,
	}}, nil
}

// curveName renders a curve for an error message. elliptic.Curve has no name
// accessor, and a nil Params() is possible for an exotic implementation, so this
// degrades to a readable placeholder rather than panicking inside an error path.
func curveName(c elliptic.Curve) string {
	if c == nil {
		return "<nil>"
	}
	if p := c.Params(); p != nil && p.Name != "" {
		return p.Name
	}
	return "<unnamed>"
}

// VerifyBinding parses the binding extension from leaf, recomputes the
// digest from the presented certificate's own SPKI and the extension's
// providerID, and recovers the signer address. Recomputing from the
// presented SPKI is the point: an extension lifted from another cert (or a
// cert re-signed with a different TLS key) yields a different digest, so
// the recovered address cannot be the identity that minted the binding.
//
// Callers must compare the returned signer (and providerID) to the address
// the chain expects; VerifyBinding alone only proves the extension is a
// well-formed signature over this cert's key by *some* key.
func VerifyBinding(bindingContext string, leaf *x509.Certificate) (providerID uint64, signer common.Address, err error) {
	var binding []byte
	for _, ext := range leaf.Extensions {
		if ext.Id.Equal(bindingOID) {
			binding = ext.Value
			break
		}
	}
	if binding == nil {
		return 0, common.Address{}, errors.New("authtls: certificate has no binding extension")
	}
	if len(binding) != bindingLen {
		return 0, common.Address{}, fmt.Errorf("authtls: binding extension is %d bytes, want %d", len(binding), bindingLen)
	}
	providerID = binary.BigEndian.Uint64(binding[:8])
	digest := bindingDigest(bindingContext, providerID, leaf.RawSubjectPublicKeyInfo)
	pub, err := crypto.SigToPub(digest, binding[8:])
	if err != nil {
		return 0, common.Address{}, fmt.Errorf("authtls: recover binding signer: %w", err)
	}
	return providerID, crypto.PubkeyToAddress(*pub), nil
}
