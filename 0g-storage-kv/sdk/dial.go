package sdk

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

// The HTTP/2 keepalive Dial sets: a ping after keepaliveTime without a frame
// while a call runs, answered within keepaliveTimeout, and none while idle.
const (
	keepaliveTime    = 30 * time.Second
	keepaliveTimeout = 10 * time.Second
)

// connect is a connection to addr, host:port, that connects nothing yet. Over
// TLS it verifies the node's certificate for addr's host against cfg's roots,
// or the system roots when cfg is nil. Plaintext goes to a loopback host
// alone: localhost is dialled as 127.0.0.1 and then [::1], asking no resolver.
func connect(addr string, cfg *tls.Config, plaintext bool) (*grpc.ClientConn, error) {
	host, port, err := hostOf(addr)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		cfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	creds := credentials.NewTLS(cfg)
	if plaintext {
		if !loopback(host) {
			return nil, fmt.Errorf("kv: plaintext goes to a loopback host alone, not %s: dial it over TLS", host)
		}
		creds = insecure.NewCredentials()
	}
	target := "dns:///" + addr
	dopts := []grpc.DialOption{grpc.WithTransportCredentials(creds),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: keepaliveTime, Timeout: keepaliveTimeout})}
	if plaintext && strings.EqualFold(host, "localhost") {
		// Plaintext never leaves the host, whatever a resolver says.
		target = "passthrough:///" + addr
		dopts = append(dopts, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return dialLoopback(ctx, port)
		}))
	}
	conn, err := grpc.NewClient(target, dopts...)
	if err != nil {
		return nil, fmt.Errorf("kv: dial %s: %w", addr, err)
	}
	return conn, nil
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
func dialTCP(ctx context.Context, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

// dialLoopback dials port at 127.0.0.1 and then at [::1]: localhost as the
// loopback addresses, asking no resolver.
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
