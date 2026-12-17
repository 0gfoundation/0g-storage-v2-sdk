package sdk

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk/internal/callsign"
)

// The HTTP/2 keepalive Dial sets (kv-remote-access-design.md §10.1): a ping
// after keepaliveTime without a frame while a call runs, answered within
// keepaliveTimeout, and none while idle. Variables so the package's test
// can shorten them; nothing outside it sets them.
var (
	keepaliveTime    = 30 * time.Second
	keepaliveTimeout = 10 * time.Second
)

type dialOpts struct {
	keyed    bool
	key      *ecdsa.PrivateKey
	domain   relayauth.Domain
	instance common.Address
	roots    *x509.CertPool
	rootsSet bool
	insecure bool
}

// DialOption configures Dial or New.
type DialOption func(*dialOpts)

// WithKey signs every call with key, the caller's storage key, under
// domain, for the instance whose operator address is instance (the address
// Status answers as operator), as a guarded instance requires. A client
// without it sends no signature, for an open instance on loopback. The key
// and the address are checked when the client is made.
func WithKey(key *ecdsa.PrivateKey, domain relayauth.Domain, instance common.Address) DialOption {
	return func(o *dialOpts) { o.keyed, o.key, o.domain, o.instance = true, key, domain, instance }
}

// WithRootCAs verifies the instance's certificate against roots instead of
// the system roots.
func WithRootCAs(roots *x509.CertPool) DialOption {
	return func(o *dialOpts) { o.roots, o.rootsSet = roots, true }
}

// WithInsecure dials in plaintext, which Dial allows to a loopback host
// alone: an IP literal that is loopback, or localhost, which it dials as
// 127.0.0.1 and then [::1], asking no resolver.
func WithInsecure() DialOption { return func(o *dialOpts) { o.insecure = true } }

func collect(opts []DialOption) (dialOpts, *callsign.Signer, error) {
	var o dialOpts
	for _, f := range opts {
		f(&o)
	}
	if !o.keyed {
		return o, nil, nil
	}
	s, err := callsign.New(o.key, o.domain, o.instance)
	return o, s, err
}

// Dial is a client of the instance at addr, host:port. It verifies the
// instance's certificate for addr's host against the system roots, or
// WithRootCAs's; WithInsecure dials in plaintext to a loopback host alone,
// localhost as 127.0.0.1 and then [::1], asking no resolver.
// It connects nothing: a TLS failure, an unreachable host or a refused key
// surfaces on the first call.
func Dial(addr string, opts ...DialOption) (*Client, error) {
	o, signer, err := collect(opts)
	if err != nil {
		return nil, err
	}
	host, port, err := hostOf(addr)
	if err != nil {
		return nil, err
	}
	creds := credentials.NewTLS(&tls.Config{RootCAs: o.roots, MinVersion: tls.VersionTLS12})
	switch {
	case o.rootsSet && o.roots == nil:
		return nil, errors.New("kv: WithRootCAs needs a pool of roots")
	case o.insecure && o.rootsSet:
		return nil, errors.New("kv: WithInsecure dials in plaintext, which verifies no roots: drop WithRootCAs or WithInsecure")
	case o.insecure && !loopback(host):
		return nil, fmt.Errorf("kv: plaintext goes to a loopback host alone, not %s: dial it over TLS", host)
	case o.insecure:
		creds = insecure.NewCredentials()
	}
	target := "dns:///" + addr
	dopts := []grpc.DialOption{grpc.WithTransportCredentials(creds),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: keepaliveTime, Timeout: keepaliveTimeout})}
	if o.insecure && strings.EqualFold(host, "localhost") {
		// Plaintext never leaves the host, whatever a resolver says (D14).
		target = "passthrough:///" + addr
		dopts = append(dopts, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return dialLoopback(ctx, port)
		}))
	}
	conn, err := grpc.NewClient(target, dopts...)
	if err != nil {
		return nil, fmt.Errorf("kv: dial %s: %w", addr, err)
	}
	return newClient(conn, signer, conn.Close), nil
}

// New is a client over conn, a connection its caller built (the SDK's
// contract suite among them). It takes WithKey and refuses the transport
// options, and Close closes nothing. The SDK cannot see conn's transport,
// so a caller that brings its own connection keeps Dial's rule itself: a
// key signs over TLS, or over plaintext to a loopback host alone.
func New(conn grpc.ClientConnInterface, opts ...DialOption) (*Client, error) {
	o, signer, err := collect(opts)
	if err != nil {
		return nil, err
	}
	if o.insecure || o.rootsSet {
		return nil, errors.New("kv: New takes a connection already built: WithInsecure and WithRootCAs belong to Dial")
	}
	return newClient(conn, signer, nil), nil
}

// hostOf is addr's host and port, addr being host:port with a port of 1 to
// 65535.
func hostOf(addr string) (host, port string, _ error) {
	host, port, err := net.SplitHostPort(addr)
	if err == nil && host != "" {
		if p, perr := strconv.ParseUint(port, 10, 16); perr == nil && p > 0 {
			return host, port, nil
		}
	}
	return "", "", fmt.Errorf("kv: the address %q is not host:port", addr)
}

// loopback says whether host is a loopback IP literal or localhost.
func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// dialTCP dials addr over TCP.
var dialTCP = func(ctx context.Context, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

// dialLoopback dials port at 127.0.0.1 and then at [::1]: localhost as the
// loopback addresses, asking no resolver (kv-remote-access-design.md D14).
func dialLoopback(ctx context.Context, port string) (net.Conn, error) {
	conn, err := dialTCP(ctx, net.JoinHostPort("127.0.0.1", port))
	if err == nil {
		return conn, nil
	}
	if conn, err6 := dialTCP(ctx, net.JoinHostPort("::1", port)); err6 == nil {
		return conn, nil
	}
	return nil, err
}
