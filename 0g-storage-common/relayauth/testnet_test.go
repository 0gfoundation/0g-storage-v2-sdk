package relayauth

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// The testnet's signing domain is the switched deployment's: chain 16602,
// and a non-zero StoragePayouts in its EIP-55 form, the one copy the client
// CLI's and kvload's -chain-id and -payouts default to
// (kv-remote-access-design.md §10.2).
func TestTestnetDomainNamesTheDeployment(t *testing.T) {
	if TestnetChainID != 16602 {
		t.Errorf("TestnetChainID = %d, want 16602", TestnetChainID)
	}
	switch a := common.HexToAddress(TestnetStoragePayouts); {
	case !common.IsHexAddress(TestnetStoragePayouts):
		t.Errorf("TestnetStoragePayouts %q is not an address", TestnetStoragePayouts)
	case a == (common.Address{}):
		t.Errorf("TestnetStoragePayouts is the zero address")
	case a.Hex() != TestnetStoragePayouts:
		t.Errorf("TestnetStoragePayouts %q is not in its EIP-55 form %q", TestnetStoragePayouts, a.Hex())
	}
	if d := Testnet(); d.ChainID != TestnetChainID || d.VerifyingContract != common.HexToAddress(TestnetStoragePayouts) {
		t.Errorf("Testnet() = %+v, want the two constants", d)
	}
}
