package sdk_test

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakegate"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// §10, test 19: over TLS, a client given the instance's roots succeeds;
// one verifying against the system roots fails its first call, reaching
// no handler, though making it succeeded; a plaintext client cannot call
// a TLS instance.
func TestDialVerifiesTheInstancesCertificate(t *testing.T) {
	cert, pool, _ := fakegate.Cert(t)
	g := &fakegate.Gate{}
	key := testKey(t)
	g.Caller = crypto.PubkeyToAddress(key.PublicKey)
	addr := fakegate.Start(t, g, grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}})))
	_, port, _ := net.SplitHostPort(addr)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	withKey := sdk.WithKey(key, g.Domain, g.Operator)

	for _, a := range []string{addr, "localhost:" + port} {
		c, err := sdk.Dial(a, withKey, sdk.WithRootCAs(pool))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Status(ctx); err != nil {
			t.Fatalf("Status at %s with the instance's roots: %v", a, err)
		}
		_ = c.Close()
	}
	n := len(g.Seen())

	c, err := sdk.Dial(addr, withKey)
	if err != nil {
		t.Fatalf("Dial with the system roots = %v; want a client, since it connects nothing", err)
	}
	defer c.Close()
	if _, err := c.Status(ctx); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("Status verified against the system roots = %v; want a certificate failure", err)
	}
	plain, err := sdk.Dial(addr, withKey, sdk.WithInsecure())
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if _, err := plain.Status(ctx); err == nil {
		t.Fatal("a plaintext Status reached a TLS instance")
	}
	if len(g.Seen()) != n {
		t.Fatal("a call that failed verification, or went in plaintext, reached the handler")
	}
}
