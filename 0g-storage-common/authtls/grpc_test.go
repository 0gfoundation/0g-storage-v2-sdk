package authtls_test

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/authtls"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// recordingHealth is a health-style echo server that records what
// PeerBinding saw for the most recent Check call, so tests can assert the
// server-side view of the client certificate.
type recordingHealth struct {
	healthpb.UnimplementedHealthServer

	mu     sync.Mutex
	pid    uint64
	signer common.Address
	ok     bool
}

func (s *recordingHealth) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	pid, signer, ok := authtls.PeerBinding(ctx, authtls.LayoutCertContext)
	s.mu.Lock()
	s.pid, s.signer, s.ok = pid, signer, ok
	s.mu.Unlock()
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func (s *recordingHealth) last() (uint64, common.Address, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pid, s.signer, s.ok
}

// startServer serves the health service over ServerTLS(id) on a loopback
// port and returns the dialable address.
func startServer(t *testing.T, id *authtls.Identity, h healthpb.HealthServer) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(authtls.ServerTLS(id))))
	healthpb.RegisterHealthServer(srv, h)
	go srv.Serve(lis) //nolint:errcheck // Stop makes Serve return; nothing to report.
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

// healthCheck dials addr with the given client TLS config and performs one
// Check RPC, returning its error. A binding failure surfaces here: the
// handshake is lazy, so the first RPC is what forces and reports it.
func healthCheck(t *testing.T, addr string, cfg *tls.Config) error {
	t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	return err
}

func TestGRPCServerBinding(t *testing.T) {
	nodeKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	nodeAddr := crypto.PubkeyToAddress(nodeKey.PublicKey)
	const pid = uint64(7)

	nodeID, err := authtls.NewIdentity(authtls.NodeCertContext, pid, nodeKey)
	if err != nil {
		t.Fatalf("NewIdentity(node): %v", err)
	}
	layoutKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	layoutID, err := authtls.NewIdentity(authtls.LayoutCertContext, authtls.LayoutProviderID, layoutKey)
	if err != nil {
		t.Fatalf("NewIdentity(layout): %v", err)
	}

	addr := startServer(t, nodeID, &recordingHealth{})

	t.Run("bound server accepted", func(t *testing.T) {
		if err := healthCheck(t, addr, authtls.ClientTLS(layoutID, authtls.NodeCertContext, pid, nodeAddr)); err != nil {
			t.Fatalf("Check: %v", err)
		}
	})

	t.Run("evil twin rejected", func(t *testing.T) {
		// An impostor at the node's endpoint with a well-formed binding by
		// its own key: the recovered signer is not the operator address,
		// so the dialer's handshake must fail.
		evilKey, err := crypto.GenerateKey()
		if err != nil {
			t.Fatalf("GenerateKey: %v", err)
		}
		evilID, err := authtls.NewIdentity(authtls.NodeCertContext, pid, evilKey)
		if err != nil {
			t.Fatalf("NewIdentity(evil): %v", err)
		}
		evilEndpoint := startServer(t, evilID, &recordingHealth{})
		if err := healthCheck(t, evilEndpoint, authtls.ClientTLS(layoutID, authtls.NodeCertContext, pid, nodeAddr)); err == nil {
			t.Fatal("Check against evil twin succeeded, want handshake failure")
		}
	})

	t.Run("wrong wantProviderID rejected", func(t *testing.T) {
		if err := healthCheck(t, addr, authtls.ClientTLS(layoutID, authtls.NodeCertContext, pid+1, nodeAddr)); err == nil {
			t.Fatal("Check with wrong providerID succeeded, want handshake failure")
		}
	})
}

func TestPeerBinding(t *testing.T) {
	nodeKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	nodeAddr := crypto.PubkeyToAddress(nodeKey.PublicKey)
	nodeID, err := authtls.NewIdentity(authtls.NodeCertContext, 7, nodeKey)
	if err != nil {
		t.Fatalf("NewIdentity(node): %v", err)
	}
	layoutKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	layoutAddr := crypto.PubkeyToAddress(layoutKey.PublicKey)
	layoutID, err := authtls.NewIdentity(authtls.LayoutCertContext, authtls.LayoutProviderID, layoutKey)
	if err != nil {
		t.Fatalf("NewIdentity(layout): %v", err)
	}

	rec := &recordingHealth{}
	addr := startServer(t, nodeID, rec)

	t.Run("client cert binding visible per-RPC", func(t *testing.T) {
		if err := healthCheck(t, addr, authtls.ClientTLS(layoutID, authtls.NodeCertContext, 7, nodeAddr)); err != nil {
			t.Fatalf("Check: %v", err)
		}
		pid, signer, ok := rec.last()
		if !ok {
			t.Fatal("PeerBinding ok=false, want layout binding")
		}
		if pid != authtls.LayoutProviderID || signer != layoutAddr {
			t.Fatalf("PeerBinding = (%d, %s), want (%d, %s)", pid, signer, authtls.LayoutProviderID, layoutAddr)
		}
	})

	t.Run("no client cert means ok=false", func(t *testing.T) {
		// A data-plane caller presents no client cert; the handshake still
		// succeeds (RequestClientCert never rejects) and PeerBinding
		// reports the absence instead of erroring the connection.
		if err := healthCheck(t, addr, authtls.ClientTLS(nil, authtls.NodeCertContext, 7, nodeAddr)); err != nil {
			t.Fatalf("Check: %v", err)
		}
		if _, _, ok := rec.last(); ok {
			t.Fatal("PeerBinding ok=true without a client cert")
		}
	})
}
