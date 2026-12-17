package relayauth

import "github.com/ethereum/go-ethereum/common"

// The testnet's signing domain: the chain's id and its StoragePayouts, in
// EIP-55 form. The client CLI's and kvload's -chain-id and -payouts default
// to them (kv-remote-access-design.md §10.2); a library takes its domain
// from its caller and has no default.
const (
	TestnetChainID        = 16602
	TestnetStoragePayouts = "0xcc1C3838D7E0DD987780fff7f28EAC7c70C5489b"
)

// Testnet is the testnet's signing domain.
func Testnet() Domain {
	return Domain{ChainID: TestnetChainID, VerifyingContract: common.HexToAddress(TestnetStoragePayouts)}
}
