package authtls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

// ServerTLS returns a server config presenting id's certificate.
//
// Client certs are requested but never required or verified at handshake
// time (tls.RequestClientCert, no ClientCAs): data-plane callers present no
// cert at all, and there is no CA that could vouch for the ones that do —
// the binding replaces CA verification and is checked per-RPC via
// PeerBinding, only on the methods that need it.
func ServerTLS(id *Identity) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{id.TLSCert},
		ClientAuth:   tls.RequestClientCert,
	}
}

// ClientTLS returns a dial config that presents id as the client certificate
// (nil = present none, for data-plane callers) and accepts the server only
// if its leaf carries a binding for exactly (bindingContext, wantProviderID,
// wantSigner). A mismatch fails the TLS handshake, so an impostor at the
// endpoint is indistinguishable from the peer being down.
func ClientTLS(id *Identity, bindingContext string, wantProviderID uint64, wantSigner common.Address) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		// InsecureSkipVerify only disables the stock CA-chain and hostname
		// checks, which cannot work here: certs are self-signed and
		// endpoints are just routing hints. It is not insecure, because
		// VerifyPeerCertificate below still runs and requires the leaf to
		// be bound to the exact on-chain identity we intend to reach —
		// a strictly stronger check than knowing the peer's hostname.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("authtls: server presented no certificate")
			}
			leaf, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return fmt.Errorf("authtls: parse server leaf: %w", err)
			}
			providerID, signer, err := VerifyBinding(bindingContext, leaf)
			if err != nil {
				return err
			}
			if providerID != wantProviderID || signer != wantSigner {
				return fmt.Errorf("authtls: server binding is (provider %d, signer %s), want (provider %d, signer %s)",
					providerID, signer, wantProviderID, wantSigner)
			}
			return nil
		},
	}
	if id != nil {
		cfg.Certificates = []tls.Certificate{id.TLSCert}
	}
	return cfg
}

// PeerBinding extracts and verifies the client-certificate binding of the
// connection behind a server-side ctx. ok=false when no client cert was
// presented or its binding does not verify.
//
// The binding must be verified here, not trusted: ServerTLS requests client
// certs without validating them, so at this point the cert is nothing more
// than bytes the peer chose to send. The handshake has, however, already
// proven possession of the cert's private key, which is why a verified
// binding identifies the signer.
func PeerBinding(ctx context.Context, bindingContext string) (providerID uint64, signer common.Address, ok bool) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return 0, common.Address{}, false
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(tlsInfo.State.PeerCertificates) == 0 {
		return 0, common.Address{}, false
	}
	providerID, signer, err := VerifyBinding(bindingContext, tlsInfo.State.PeerCertificates[0])
	if err != nil {
		return 0, common.Address{}, false
	}
	return providerID, signer, true
}

// SignerSource reports the address that layout-service cert bindings must
// recover to, StoragePayouts.layoutServiceSigner(). The gate's caller supplies
// it; this package has no implementation that reads the chain.
type SignerSource interface {
	LayoutServiceSigner(ctx context.Context) (common.Address, error)
}

// OperatorSource reports the operator address that a node cert binding for
// the given provider must recover to. The production implementation reads
// ProviderRegistry.getProvider(id); operators are immutable per provider
// id, so implementations may cache them forever.
type OperatorSource interface {
	Operator(ctx context.Context, providerID uint64) (common.Address, error)
}
