// Package hostport checks dial endpoints, the form every config names a
// node or service to dial by (config-conventions.md §5): a host and a port
// from 1 to 65535, with no scheme. The layout's config, the client's private
// endpoints and the relayer's config all check them here. It also says
// which hosts are this machine, the only ones a URL may name over plain
// HTTP, what a client's address is counted under, and the metadata key a
// relayed call names its end client in.
package hostport

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
)

// Check returns nil when s is a dial endpoint, else why it is not.
func Check(s string) error {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return err
	}
	if host == "" {
		return errors.New("a host is required")
	}
	if p, err := strconv.ParseUint(port, 10, 16); err != nil || p == 0 {
		return fmt.Errorf("port %q is not a number from 1 to 65535", port)
	}
	return nil
}

// Loopback reports whether host names this machine: localhost, or an
// address in 127.0.0.0/8 or ::1. A URL to anywhere else must be https,
// since whoever sees a signed request or a ticket in the clear could use
// it; the client checks the relayer's and the tickets' URLs by it, and
// the layout the URL a hot node reports.
func Loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// ClientIPMetadata is the gRPC metadata key under which the relayer names
// the end client a relayed layout call is made for, whose IP the call's
// account lookups count against, as a direct call's count against its peer's
// (storage-accounts-design.md §6). The layout believes it from a listed
// relayer alone.
const ClientIPMetadata = "zg-client-ip"

// ClientKey is what a limit counts a client's address under: an IPv6
// address's /64, which one host can hold whole, taking fresh addresses from
// it at will to spread its count over; any other string as it is (an IPv4
// address, an IPv4-mapped IPv6 one, a string that is no address). The
// relayer's per-address request and begin rates (private-reads-design.md
// §14) and the layout's lookups per client (storage-accounts-design.md §6)
// count by it.
func ClientKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is6() || a.Is4In6() {
		return ip
	}
	p, _ := a.Prefix(64)
	return p.String()
}
