package sdk_test

import (
	"context"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/resolver"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakegate"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// watchDials records each address the localhost dialer dials until the
// test ends.
func watchDials(t *testing.T) func() []string {
	var mu sync.Mutex
	var dialled []string
	orig := *sdk.DialTCP
	*sdk.DialTCP = func(ctx context.Context, addr string) (net.Conn, error) {
		mu.Lock()
		dialled = append(dialled, addr)
		mu.Unlock()
		return orig(ctx, addr)
	}
	t.Cleanup(func() { *sdk.DialTCP = orig })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(dialled)
	}
}

// countingDNS stands in for grpc's dns resolver until the test ends, and
// counts the resolvers it builds.
type countingDNS struct {
	resolver.Builder
	built atomic.Int32
}

func (d *countingDNS) Build(t resolver.Target, cc resolver.ClientConn, o resolver.BuildOptions) (resolver.Resolver, error) {
	d.built.Add(1)
	return d.Builder.Build(t, cc, o)
}

// watchDNS counts the dns resolvers grpc builds until the test ends. The
// registry is global, so no test here runs in parallel.
func watchDNS(t *testing.T) *atomic.Int32 {
	orig := resolver.Get("dns")
	d := &countingDNS{Builder: orig}
	resolver.Register(d)
	t.Cleanup(func() { resolver.Register(orig) })
	return &d.built
}

// D14: plaintext never leaves the host, whatever a resolver says: a
// plaintext Dial to localhost dials the loopback address 127.0.0.1 itself,
// a literal no resolver is asked about, and reaches the instance there.
// The host's own resolver may well answer 127.0.0.1 too, so the test also
// counts grpc's dns resolvers: none is built.
func TestPlaintextLocalhostDialsTheLoopbackAddressAskingNoResolver(t *testing.T) {
	dialled, built := watchDials(t), watchDNS(t)
	_, port, err := net.SplitHostPort(fakegate.Start(t, &fakegate.Gate{Open: true}))
	if err != nil {
		t.Fatal(err)
	}
	c, err := sdk.Dial("localhost:"+port, sdk.WithInsecure())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetStream(context.Background(), stream0); err != nil {
		t.Fatalf("GetStream through localhost: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if got, want := dialled(), []string{"127.0.0.1:" + port}; !slices.Equal(got, want) {
		t.Fatalf("dialled %v; want %v, the loopback literal alone", got, want)
	}
	if n := built.Load(); n != 0 {
		t.Fatalf("grpc built %d dns resolvers for localhost; want none", n)
	}
}

// D14: with nothing at 127.0.0.1, localhost's dialer dials [::1], the
// other loopback address, at the same port.
func TestTheLocalhostDialerFallsBackToIPv6Loopback(t *testing.T) {
	lis, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback here: %v", err)
	}
	defer lis.Close()
	_, port, _ := net.SplitHostPort(lis.Addr().String())
	v4, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Skipf("127.0.0.1:%s is taken: %v", port, err)
	}
	_ = v4.Close() // free, so a dial there is refused
	dialled := watchDials(t)
	conn, err := sdk.DialLoopback(context.Background(), port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := conn.RemoteAddr().String(); got != "[::1]:"+port {
		t.Fatalf("connected to %s; want [::1]:%s", got, port)
	}
	if got, want := dialled(), []string{"127.0.0.1:" + port, "[::1]:" + port}; !slices.Equal(got, want) {
		t.Fatalf("dialled %v; want %v", got, want)
	}
}
