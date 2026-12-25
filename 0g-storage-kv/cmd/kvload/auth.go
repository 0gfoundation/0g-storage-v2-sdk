package main

import (
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// keyEnv holds the signer's hex key when -key names no file.
const keyEnv = "KVLOAD_KEY"

// auth is the flags that sign every call: the key, from -key's file or
// KVLOAD_KEY, and the domain, the testnet's unless -chain-id and -payouts
// name another.
type auth struct {
	key     *string
	chainID *uint64
	payouts *string
}

func newAuth(fs *flag.FlagSet) *auth {
	return &auth{
		key:     fs.String("key", "", "path to a 0600 file holding the signer's hex key; without it, "+keyEnv+" holds the key"),
		chainID: fs.Uint64("chain-id", relayauth.TestnetChainID, "the signing domain's chain id"),
		payouts: fs.String("payouts", relayauth.TestnetStoragePayouts, "the signing domain's StoragePayouts address"),
	}
}

// parse is the key and the domain it signs under, or the flags' problem; no
// error shows the key.
func (a *auth) parse() (*ecdsa.PrivateKey, kvauth.Domain, error) {
	switch {
	case !common.IsHexAddress(*a.payouts) || common.HexToAddress(*a.payouts) == (common.Address{}):
		return nil, kvauth.Domain{}, fmt.Errorf("-payouts %q is not a nonzero address", *a.payouts)
	case *a.chainID == 0:
		return nil, kvauth.Domain{}, errors.New("-chain-id must be nonzero")
	}
	k, err := a.signer()
	if err != nil {
		return nil, kvauth.Domain{}, err
	}
	return k, kvauth.Domain{ChainID: *a.chainID, VerifyingContract: common.HexToAddress(*a.payouts)}, nil
}

// signer reads the key from -key's file, which no group or other may read,
// else from KVLOAD_KEY. A -key that is itself a key is refused: argv is
// world-readable.
func (a *auth) signer() (*ecdsa.PrivateKey, error) {
	from, key := keyEnv, strings.TrimSpace(os.Getenv(keyEnv))
	if path := *a.key; path != "" {
		if isHexKey(path) {
			return nil, errors.New("-key takes the path of a 0600 file holding the key, not the key itself: argv is world-readable, so treat this key as leaked")
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("-key: %w", err)
		}
		if perm := info.Mode().Perm(); perm&0o077 != 0 {
			return nil, fmt.Errorf("-key %s has mode %#o: a key file must not be group- or world-readable (chmod 600)", path, perm)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("-key: %w", err)
		}
		from, key = "-key", strings.TrimSpace(string(b))
	}
	if key == "" {
		return nil, fmt.Errorf("-key (or %s) is required: every call is signed", keyEnv)
	}
	k, err := crypto.HexToECDSA(strings.TrimPrefix(strings.TrimPrefix(key, "0x"), "0X"))
	if err != nil {
		return nil, fmt.Errorf("the %s key is not a hex secp256k1 private key", from)
	}
	return k, nil
}

// isHexKey says whether v is a private key rather than a path: 64 hex
// digits, with or without 0x.
func isHexKey(v string) bool {
	h := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "0x"), "0X")
	_, err := hex.DecodeString(h)
	return len(h) == 64 && err == nil
}
