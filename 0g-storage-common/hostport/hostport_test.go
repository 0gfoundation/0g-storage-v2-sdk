package hostport

import "testing"

// A dial endpoint is a host and a port from 1 to 65535, with no scheme
// (config-conventions.md §5).
func TestCheck(t *testing.T) {
	for _, ok := range []string{"10.0.0.11:9000", "node.example:443", "[::1]:9000", "localhost:1", "h:65535"} {
		if err := Check(ok); err != nil {
			t.Errorf("Check(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "10.0.0.11", ":9000", "10.0.0.11:", "10.0.0.11:900o", "10.0.0.11:0", "10.0.0.11:99999", "https://node.example:443", "a:b:c"} {
		if err := Check(bad); err == nil {
			t.Errorf("Check(%q) = nil, want an error", bad)
		}
	}
}

// A client's key is an IPv6 address's /64, and any other string as it is.
func TestClientKey(t *testing.T) {
	for ip, want := range map[string]string{
		"203.0.113.9":          "203.0.113.9",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2::":       "2001:db8:1:2::/64",
		"::ffff:203.0.113.9":   "::ffff:203.0.113.9",
		"fe80::1%eth0":         "fe80::/64",
		"not an address":       "not an address",
	} {
		if got := ClientKey(ip); got != want {
			t.Errorf("ClientKey(%q) = %q, want %q", ip, got, want)
		}
	}
}

// Loopback is localhost, 127.0.0.0/8 and ::1, and no other host.
func TestLoopback(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1", "127.1.2.3", "::1"} {
		if !Loopback(host) {
			t.Errorf("Loopback(%q) = false, want true", host)
		}
	}
	for _, host := range []string{"", "hot.example", "localhost.example", "10.0.0.11", "2001:db8::1", "[::1]", "0.0.0.0"} {
		if Loopback(host) {
			t.Errorf("Loopback(%q) = true, want false", host)
		}
	}
}

// The relayer sends and the layout reads the end client's IP under one key;
// renaming it is a wire change, which both must take at once.
func TestClientIPMetadataIsTheWireKey(t *testing.T) {
	if ClientIPMetadata != "zg-client-ip" {
		t.Errorf("ClientIPMetadata = %q, want zg-client-ip", ClientIPMetadata)
	}
}
