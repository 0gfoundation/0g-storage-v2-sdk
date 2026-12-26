package sdk_test

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/testcert"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// GO-04
func TestDialOptions(t *testing.T) {
	addr := fakenode.Start(t, &fakenode.Node{})
	c, err := sdk.Dial(ctx, addr, key10, sdk.Options{Insecure: true})
	must(t, err)
	defer c.Close()
	if c.MaxResends() != 3 || c.OutcomePoll() != time.Second || c.Domain() != kvauth.Testnet() { // export_test.go accessors
		t.Fatal("defaults")
	}
	for name, o := range map[string]sdk.Options{
		"negative resends": {Insecure: true, MaxResends: -1},
		"negative poll":    {Insecure: true, OutcomePoll: -time.Millisecond},
		"tls and insecure": {Insecure: true, TLS: &tls.Config{}},
	} {
		if _, err := sdk.Dial(ctx, addr, key10, o); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// The guards' own refusals, before any call (codes.Unknown: no RPC
	// status), within a bound no connect attempt fits in.
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := sdk.Dial(bounded, "10.0.0.1:7600", key10, sdk.Options{Insecure: true}); err == nil ||
		!strings.Contains(err.Error(), "loopback") || status.Code(err) != codes.Unknown {
		t.Errorf("plaintext to a non-loopback host: %v; want the loopback refusal", err)
	}
	if _, err := sdk.Dial(bounded, "kv.example", key10, sdk.Options{}); err == nil ||
		!strings.Contains(err.Error(), "host:port") || status.Code(err) != codes.Unknown {
		t.Errorf("an address without a port: %v; want the host:port refusal", err)
	}
	if _, err := sdk.Dial(ctx, addr, nil, sdk.Options{Insecure: true}); err == nil {
		t.Error("a nil key accepted")
	}
	// Plaintext to localhost dials the loopback addresses.
	_, port, _ := net.SplitHostPort(addr)
	local, err := sdk.Dial(ctx, "localhost:"+port, key10, sdk.Options{Insecure: true})
	must(t, err)
	must(t, local.Close())
}

// GO-05, GO-02
func TestDialAsksParamsOnce(t *testing.T) {
	n := &fakenode.Node{}
	dialWith(t, n, sdk.Options{Insecure: true})
	if got := len(n.Calls("Params")); got != 1 {
		t.Fatalf("Params asked %d times, want 1", got)
	}
	unread := &fakenode.Node{Params: func() (*kvinstancev1.ParamsReply, error) {
		return nil, status.Error(codes.Unavailable, "no layout yet")
	}}
	if _, err := sdk.Dial(ctx, fakenode.Start(t, unread), key10, sdk.Options{Insecure: true}); status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v, want Unavailable", err)
	}
	// GO-02: a node that has not read the layout answers chunk size 0.
	zero := &fakenode.Node{Params: func() (*kvinstancev1.ParamsReply, error) { return &kvinstancev1.ParamsReply{}, nil }}
	if _, err := sdk.Dial(ctx, fakenode.Start(t, zero), key10, sdk.Options{Insecure: true}); err == nil {
		t.Fatal("chunk size 0 accepted")
	}
	// GO-15 checks that later writes ask it no more.
}

// DK-01: Account is the node's account from Params at Dial, the one an owner
// makes its log reader; "" while the node has not looked its key up.
func TestAccountIsTheNodesFromParams(t *testing.T) {
	const id = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	n := &fakenode.Node{Params: func() (*kvinstancev1.ParamsReply, error) {
		return &kvinstancev1.ParamsReply{ChunkSize: 4096, AccountId: id}, nil
	}}
	c := dialWith(t, n, sdk.Options{Insecure: true})
	if got := c.Account(); got != id {
		t.Fatalf("Account() = %q, want %q", got, id)
	}
	if got := len(n.Calls("Params")); got != 1 {
		t.Fatalf("Params asked %d times, want 1", got)
	}
	if got := dialWith(t, &fakenode.Node{}, sdk.Options{Insecure: true}).Account(); got != "" {
		t.Fatalf("Account() before the node's lookup = %q, want empty", got)
	}
}

// GO-01: TLS by default, verified; the caller's roots are honoured.
func TestDialVerifiesTheNode(t *testing.T) {
	cert, pool, _ := testcert.Cert(t)
	addr := fakenode.Start(t, &fakenode.Node{}, grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}})))
	if _, err := sdk.Dial(ctx, addr, key10, sdk.Options{}); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("system roots: %v, want a verification failure", err)
	}
	c, err := sdk.Dial(ctx, addr, key10, sdk.Options{TLS: &tls.Config{RootCAs: pool}})
	must(t, err)
	must(t, c.Close())
	_, other, _ := testcert.Cert(t) // another self-signed CA
	if _, err := sdk.Dial(ctx, addr, key10, sdk.Options{TLS: &tls.Config{RootCAs: other}}); err == nil {
		t.Fatal("a wrong CA accepted")
	}
}
