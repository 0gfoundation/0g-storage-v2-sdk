package main

import (
	"net/url"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// The testnet's StoragePayouts, account service and console are the switched
// deployment's: a non-zero address in its EIP-55 form, and two https URLs
// naming real hosts, none of them a placeholder.
func TestTestnetDefaultsNameTheDeployment(t *testing.T) {
	switch {
	case !common.IsHexAddress(testnetStoragePayouts):
		t.Errorf("testnetStoragePayouts %q is not an address", testnetStoragePayouts)
	case common.HexToAddress(testnetStoragePayouts) == (common.Address{}):
		t.Errorf("testnetStoragePayouts is the zero address")
	case common.HexToAddress(testnetStoragePayouts).Hex() != testnetStoragePayouts:
		t.Errorf("testnetStoragePayouts %q is not in its EIP-55 form %q", testnetStoragePayouts, common.HexToAddress(testnetStoragePayouts).Hex())
	}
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
