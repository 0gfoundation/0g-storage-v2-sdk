// Package layoutaddr reads the address a client dials the layout service at:
// the client's and layoutctl's -layout, and the KV instance's
// kv.layout_address, whose Rust reader keeps the same rule against the same
// table (testdata/addresses.json).
package layoutaddr

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// Parse returns the host:port addr names. addr is host, host:port,
// https://host or https://host:port, with at most one trailing "/"; the port
// is 443 when absent, and an IPv6 host is bracketed. The scheme only spells
// the address as a URL: whether the dial is plaintext is the caller's
// transport setting, never the scheme. Anything else (another scheme, a
// path, a query, a user part, no host, a bad port) is an error naming the
// forms.
func Parse(addr string) (string, error) {
	a := strings.TrimSuffix(strings.TrimPrefix(addr, "https://"), "/")
	host, port := a, "443"
	if i := strings.LastIndexByte(a, ':'); i > strings.LastIndexByte(a, ']') {
		host, port = a[:i], a[i+1:]
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || !validHost(host) {
		return "", fmt.Errorf("layout address %q: give host, host:port, https://host or https://host:port (the port 443 when absent)", addr)
	}
	return host + ":" + strconv.FormatUint(n, 10), nil
}

// validHost is whether h is a bracketed IPv6 literal, or a name or IPv4
// address of letters, digits, '.', '-' and '_'.
func validHost(h string) bool {
	if ip, ok := strings.CutPrefix(h, "["); ok {
		ip, ok = strings.CutSuffix(ip, "]")
		return ok && strings.Contains(ip, ":") && net.ParseIP(ip) != nil
	}
	return h != "" && strings.IndexFunc(h, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '.' || r == '-' || r == '_')
	}) < 0
}
