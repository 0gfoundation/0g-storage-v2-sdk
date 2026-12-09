package transfer

// Options.UserKey: the client half of the layout's billed-RPC gate. What matters
// is that a real TLS handshake carries a binding the server can recover to the
// right address, and that a malformed key never reaches a log.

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
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// bindingRecorder is a layout server that records the user-context binding of
// whoever called GetLayout.
type bindingRecorder struct {
	layoutv1.UnimplementedLayoutServiceServer
	seen chan string // recovered address, or "" when there was no binding
}

func (b *bindingRecorder) GetLayout(ctx context.Context, _ *layoutv1.GetLayoutRequest) (*layoutv1.GetLayoutResponse, error) {
	got := ""
	if _, addr, ok := authtls.PeerBinding(ctx, authtls.UserCertContext); ok {
		got = addr.Hex()
	}
	select {
	case b.seen <- got:
	default:
	}
	return &layoutv1.GetLayoutResponse{Epoch: 1}, nil
}

// serveLayoutTLS starts a layout server presenting a chain-bound identity and
// returns its address plus its signer (what a client verifies it against).
func serveLayoutTLS(t *testing.T) (addr, signer string, rec *bindingRecorder) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	id, err := authtls.NewIdentity(authtls.LayoutCertContext, authtls.LayoutProviderID, key)
	if err != nil {
		t.Fatalf("NewIdentity: %v", err)
	}
	rec = &bindingRecorder{seen: make(chan string, 1)}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(authtls.ServerTLS(id))))
	layoutv1.RegisterLayoutServiceServer(gs, rec)

	lis, lerr := net.Listen("tcp", "127.0.0.1:0")
	if lerr != nil {
		t.Fatalf("net.Listen: %v", lerr)
	}
	go gs.Serve(lis) //nolint:errcheck
	t.Cleanup(gs.Stop)
	return lis.Addr().String(), crypto.PubkeyToAddress(key.PublicKey).Hex(), rec
}

// callGetLayout drives one round trip so the server can observe the binding.
func callGetLayout(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := layoutv1.NewLayoutServiceClient(conn).GetLayout(ctx, &layoutv1.GetLayoutRequest{}); err != nil {
		t.Fatalf("GetLayout: %v", err)
	}
}

// A configured UserKey reaches the server as a user-context binding recovering
// to that key's address — which is exactly what the billed RPCs compare against.
func TestDialLayoutPresentsUserBinding(t *testing.T) {
	userKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	want := crypto.PubkeyToAddress(userKey.PublicKey).Hex()
	addr, signer, rec := serveLayoutTLS(t)

	conn, err := DialLayout(addr, Options{
		LayoutServiceAddress: signer,
		UserKey:              "0x" + hex.EncodeToString(crypto.FromECDSA(userKey)),
	})
	if err != nil {
		t.Fatalf("DialLayout: %v", err)
	}
	defer conn.Close()
	callGetLayout(t, conn)

	if got := <-rec.seen; got != want {
		t.Fatalf("server saw binding %q, want %q", got, want)
	}
}

// The 0x prefix is optional, since a key pasted from either kind of tooling
// should work.
func TestDialLayoutUserKeyPrefixOptional(t *testing.T) {
	userKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	want := crypto.PubkeyToAddress(userKey.PublicKey).Hex()
	addr, signer, rec := serveLayoutTLS(t)

	conn, err := DialLayout(addr, Options{
		LayoutServiceAddress: signer,
		UserKey:              hex.EncodeToString(crypto.FromECDSA(userKey)), // no prefix
	})
	if err != nil {
		t.Fatalf("DialLayout: %v", err)
	}
	defer conn.Close()
	callGetLayout(t, conn)

	if got := <-rec.seen; got != want {
		t.Fatalf("server saw binding %q, want %q", got, want)
	}
}

// No key means an anonymous connection: correct for reads and the raw upload
// path, and refused by the billed RPCs.
func TestDialLayoutWithoutUserKeyIsAnonymous(t *testing.T) {
	addr, signer, rec := serveLayoutTLS(t)

	conn, err := DialLayout(addr, Options{LayoutServiceAddress: signer})
	if err != nil {
		t.Fatalf("DialLayout: %v", err)
	}
	defer conn.Close()
	callGetLayout(t, conn)

	if got := <-rec.seen; got != "" {
		t.Fatalf("server saw binding %q, want none", got)
	}
}

// A malformed key is rejected, and the error says NOTHING about the value — not
// its content and not its length. An error string is the easiest way for a
// private key to end up in a log.
func TestDialLayoutMalformedUserKeyLeaksNothing(t *testing.T) {
	const secret = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeZZ"
	_, err := DialLayout("127.0.0.1:1", Options{
		LayoutServiceAddress: "0x1111111111111111111111111111111111111111",
		UserKey:              secret,
	})
	if err == nil {
		t.Fatal("DialLayout with a malformed UserKey succeeded")
	}
	msg := err.Error()
	if strings.Contains(msg, secret) || strings.Contains(msg, secret[:8]) {
		t.Fatalf("error leaked the key: %q", msg)
	}
	if strings.Contains(msg, "64") || strings.Contains(msg, "length") {
		t.Fatalf("error leaked the key's length: %q", msg)
	}
	if !strings.Contains(msg, "UserKey") {
		t.Fatalf("error %q should name the offending option", msg)
	}
}
