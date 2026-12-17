package main

import (
	"net/url"
	"strings"
	"testing"
)

// The testnet's account service and console are the switched deployment's:
// two https URLs naming real hosts, none of them a placeholder. Its signing
// domain is relayauth's, which relayauth's tests pin.
func TestTestnetDefaultsNameTheDeployment(t *testing.T) {
	for name, raw := range map[string]string{"testnetAccountService": testnetAccountService, "testnetConsole": testnetConsole} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" {
			t.Errorf("%s %q is not an https URL", name, raw)
			continue
		}
		if strings.HasSuffix(u.Hostname(), ".example") {
			t.Errorf("%s %q names a placeholder host", name, raw)
		}
	}
}
