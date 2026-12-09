package transfer

import (
	"context"
	"encoding/hex"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/authtls"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// ── secure-transport helpers ─────────────────────────────────────────────────

// securePool returns a unit pool in the verified-TLS default (InsecureTransport
// left false), closed on cleanup.
func securePool(t *testing.T) *unitPool {
	t.Helper()
	resolved, err := Options{}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	p := newUnitPool(resolved)
	t.Cleanup(p.Close)
	return p
}

// startFakeTLS starts f behind an authtls.ServerTLS server presenting id and
// returns its dial address. id must be minted with authtls.NodeCertContext.
func startFakeTLS(t testing.TB, f *fakeUnit, id *authtls.Identity) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(authtls.ServerTLS(id))))
	storagev1.RegisterStorageUnitServer(gs, f)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	return lis.Addr().String()
}

// nodeIdentity mints a node cert bound to a fresh operator key for providerID
// and returns the identity plus the operator's EIP-55 address string.
func nodeIdentity(t testing.TB, providerID uint64) (*authtls.Identity, string) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	id, err := authtls.NewIdentity(authtls.NodeCertContext, providerID, key)
	if err != nil {
		t.Fatalf("NewIdentity(node): %v", err)
	}
	return id, crypto.PubkeyToAddress(key.PublicKey).Hex()
}

// writeOnce issues one Write over cli, forcing the (lazy) TLS handshake, and
// returns its error.
func writeOnce(t *testing.T, cli storagev1.StorageUnitClient) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := cli.Write(ctx, &storagev1.WriteRequest{Epoch: 1, Position: 0, Payload: []byte("payload")})
	return err
}

// ── node dials ───────────────────────────────────────────────────────────────

// A node whose server cert binds to the operator address GetLayout reported is
// accepted: the RPC completes over verified TLS.
func TestUnitPool_SecureNodeDial_GoodBindingWrites(t *testing.T) {
	const pid = uint64(7)
	nodeID, operator := nodeIdentity(t, pid)
	addr := startFakeTLS(t, newFakeUnit(&seqClock{}), nodeID)

	p := securePool(t)
	cli, err := p.client(layout.NodeRef{ProviderID: pid, Endpoint: addr, OperatorAddress: operator})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	if err := writeOnce(t, cli); err != nil {
		t.Fatalf("Write over verified TLS: %v", err)
	}
}

// An impostor serving a well-formed binding for the provider id, but signed by
// its OWN key, recovers to a signer that is not the operator GetLayout reported
// — so the handshake fails and the RPC never lands. An impostor at the endpoint
// is indistinguishable from the node being down.
func TestUnitPool_SecureNodeDial_EvilTwinRefused(t *testing.T) {
	const pid = uint64(7)
	_, operator := nodeIdentity(t, pid) // the real operator GetLayout would report

	evilKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey(evil): %v", err)
	}
	evilID, err := authtls.NewIdentity(authtls.NodeCertContext, pid, evilKey)
	if err != nil {
		t.Fatalf("NewIdentity(evil): %v", err)
	}
	addr := startFakeTLS(t, newFakeUnit(&seqClock{}), evilID)

	p := securePool(t)
	cli, err := p.client(layout.NodeRef{ProviderID: pid, Endpoint: addr, OperatorAddress: operator})
	if err != nil {
		t.Fatalf("client (lazy dial should not error yet): %v", err)
	}
	if err := writeOnce(t, cli); err == nil {
		t.Fatal("Write against evil twin succeeded, want handshake failure")
	}
}

// Fail closed: in secure mode a node with no operator address is a per-node
// dial error before any connection is created — never a plaintext fallback.
func TestUnitPool_SecureNodeDial_EmptyOperatorFailsClosed(t *testing.T) {
	p := securePool(t)
	_, err := p.client(layout.NodeRef{ProviderID: 42, Endpoint: "127.0.0.1:1", OperatorAddress: ""})
	if err == nil {
		t.Fatal("client with empty operator address: want fail-closed error, got nil")
	}
	if !strings.Contains(err.Error(), "node 42: no operator address") {
		t.Errorf("error %q must be the fail-closed dial error naming the node", err)
	}
}

// Insecure mode dials nodes plaintext (dev/test only): a plain gRPC fake (no
// TLS identity, no operator address) is dialed and written successfully.
func TestUnitPool_InsecureNodeDial_Plaintext(t *testing.T) {
	addr := startFake(t, newFakeUnit(&seqClock{}))

	resolved, err := Options{InsecureTransport: true}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	p := newUnitPool(resolved)
	t.Cleanup(p.Close)

	cli, err := p.client(layout.NodeRef{ProviderID: 1, Endpoint: addr})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	if err := writeOnce(t, cli); err != nil {
		t.Fatalf("Write over plaintext: %v", err)
	}
}

// ── layout dial (DialLayout) ─────────────────────────────────────────────────

// startLayoutFakeServer serves a fakeLayout. id == nil ⇒ plaintext; otherwise
// authtls.ServerTLS(id) (id minted with authtls.LayoutCertContext).
func startLayoutFakeServer(t *testing.T, id *authtls.Identity) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var gs *grpc.Server
	if id == nil {
		gs = grpc.NewServer()
	} else {
		gs = grpc.NewServer(grpc.Creds(credentials.NewTLS(authtls.ServerTLS(id))))
	}
	layoutv1.RegisterLayoutServiceServer(gs, &fakeLayout{epoch: 1, chunkSize: 256})
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	return lis.Addr().String()
}

// layoutIdentity mints a layout-service cert bound to a fresh signer key and
// returns the identity plus that key's EIP-55 address string.
func layoutIdentity(t *testing.T) (*authtls.Identity, string) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	id, err := authtls.NewIdentity(authtls.LayoutCertContext, authtls.LayoutProviderID, key)
	if err != nil {
		t.Fatalf("NewIdentity(layout): %v", err)
	}
	return id, crypto.PubkeyToAddress(key.PublicKey).Hex()
}

// getLayout forces the handshake by issuing one GetLayout over conn.
func getLayout(t *testing.T, conn *grpc.ClientConn) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := layoutv1.NewLayoutServiceClient(conn).GetLayout(ctx, &layoutv1.GetLayoutRequest{})
	return err
}

// A secure DialLayout with no LayoutServiceAddress is an error naming the field:
// there is nothing to verify the server against.
func TestDialLayout_SecureRequiresAddress(t *testing.T) {
	_, err := DialLayout("127.0.0.1:1", Options{})
	if err == nil {
		t.Fatal("secure DialLayout with no LayoutServiceAddress: want error, got nil")
	}
	if !strings.Contains(err.Error(), "LayoutServiceAddress") {
		t.Errorf("error %q must name LayoutServiceAddress", err)
	}
}

// A non-hex LayoutServiceAddress is rejected before any dial.
func TestDialLayout_SecureRejectsInvalidAddress(t *testing.T) {
	_, err := DialLayout("127.0.0.1:1", Options{LayoutServiceAddress: "not-an-address"})
	if err == nil {
		t.Fatal("secure DialLayout with invalid address: want error, got nil")
	}
}

// InsecureTransport dials the layout plaintext (dev/test only): GetLayout
// succeeds against a plain gRPC layout fake.
func TestDialLayout_InsecureDialsPlaintext(t *testing.T) {
	addr := startLayoutFakeServer(t, nil)
	conn, err := DialLayout(addr, Options{InsecureTransport: true})
	if err != nil {
		t.Fatalf("DialLayout(insecure): %v", err)
	}
	defer conn.Close()
	if err := getLayout(t, conn); err != nil {
		t.Fatalf("GetLayout over plaintext: %v", err)
	}
}

// DialLayout reads its address as layoutaddr does: a URL reaches the server
// at its host:port, in plaintext as InsecureTransport says, not as the scheme
// does; an address of no accepted form is refused before any dial, in either
// mode.
func TestDialLayout_ReadsALayoutAddress(t *testing.T) {
	addr := startLayoutFakeServer(t, nil)
	conn, err := DialLayout("https://"+addr+"/", Options{InsecureTransport: true})
	if err != nil {
		t.Fatalf("DialLayout(https://%s/): %v", addr, err)
	}
	defer conn.Close()
	if err := getLayout(t, conn); err != nil {
		t.Fatalf("GetLayout at https://%s/: %v", addr, err)
	}
	_, signer := layoutIdentity(t)
	for _, opts := range []Options{{InsecureTransport: true}, {LayoutServiceAddress: signer}} {
		for _, bad := range []string{"http://" + addr, addr + "/v1"} {
			if _, err := DialLayout(bad, opts); err == nil || !strings.Contains(err.Error(), "https://host:port") {
				t.Errorf("DialLayout(%q, insecure %v) = %v, want the forms named", bad, opts.InsecureTransport, err)
			}
		}
	}
}

// A secure DialLayout accepts the layout server only if its cert binds to the
// configured LayoutServiceAddress: the right address handshakes and serves; a
// wrong one is refused (indistinguishable from the service being down).
func TestDialLayout_SecureVerifiesLayoutBinding(t *testing.T) {
	layoutID, want := layoutIdentity(t)
	addr := startLayoutFakeServer(t, layoutID)

	conn, err := DialLayout(addr, Options{LayoutServiceAddress: want})
	if err != nil {
		t.Fatalf("DialLayout(secure, right address): %v", err)
	}
	defer conn.Close()
	if err := getLayout(t, conn); err != nil {
		t.Fatalf("GetLayout over verified TLS: %v", err)
	}

	_, wrong := layoutIdentity(t) // a different signer's address
	badConn, err := DialLayout(addr, Options{LayoutServiceAddress: wrong})
	if err != nil {
		t.Fatalf("DialLayout(secure, wrong address, lazy): %v", err)
	}
	defer badConn.Close()
	if err := getLayout(t, badConn); err == nil {
		t.Fatal("GetLayout with wrong LayoutServiceAddress succeeded, want handshake failure")
	}
}

// userRecorder is a node that records the user-context binding of each writer.
type userRecorder struct {
	*fakeUnit
	seen chan string // recovered address, or "" when there was no binding
}

func (u userRecorder) Write(ctx context.Context, req *storagev1.WriteRequest) (*storagev1.WriteResponse, error) {
	got := ""
	if _, addr, ok := authtls.PeerBinding(ctx, authtls.UserCertContext); ok {
		got = addr.Hex()
	}
	u.seen <- got
	return u.fakeUnit.Write(ctx, req)
}

// A node dial presents the user's certificate when the upload has a UserKey,
// so a secure node can match a write capability to its caller; without one
// the dial is anonymous.
func TestUnitPool_SecureNodeDial_PresentsUserBinding(t *testing.T) {
	userKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	user := crypto.PubkeyToAddress(userKey.PublicKey).Hex()
	for _, tc := range []struct {
		name, key, want string
	}{
		{"with a user key", hex.EncodeToString(crypto.FromECDSA(userKey)), user},
		{"anonymous", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pid = uint64(7)
			nodeID, operator := nodeIdentity(t, pid)
			rec := userRecorder{fakeUnit: newFakeUnit(&seqClock{}), seen: make(chan string, 1)}
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(authtls.ServerTLS(nodeID))))
			storagev1.RegisterStorageUnitServer(gs, rec)
			go func() { _ = gs.Serve(lis) }()
			t.Cleanup(gs.Stop)

			resolved, err := Options{UserKey: tc.key}.withDefaults()
			if err != nil {
				t.Fatalf("withDefaults: %v", err)
			}
			p := newUnitPool(resolved)
			t.Cleanup(p.Close)
			cli, err := p.client(layout.NodeRef{ProviderID: pid, Endpoint: lis.Addr().String(), OperatorAddress: operator})
			if err != nil {
				t.Fatalf("client: %v", err)
			}
			if err := writeOnce(t, cli); err != nil {
				t.Fatalf("Write: %v", err)
			}
			if got := <-rec.seen; got != tc.want {
				t.Fatalf("node saw binding %q, want %q", got, tc.want)
			}
		})
	}
}
