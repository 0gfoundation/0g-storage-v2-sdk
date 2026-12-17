package main

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/tomlconf"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// envUserKey holds the caller's storage key itself, and wins over
// -user-key: an environment is not visible to every user of the host, as
// a command line is.
const envUserKey = "KVLOAD_USER_KEY"

// auth is the flags that sign and secure every call
// (kv-remote-access-design.md §10.2): the caller's key, its signing
// domain, each instance's operator address, and the transport.
type auth struct {
	userKey   *string
	chainID   *uint64
	payouts   *string
	opFlag    string // operator or operators
	operators *string
	ca        *string
	insecure  *bool
}

func newAuth(fs *flag.FlagSet, many bool) *auth {
	a := &auth{opFlag: "operator"}
	a.userKey = fs.String("user-key", "", "path to a 0600 file holding the caller's hex storage key, which signs every call (or "+envUserKey+")")
	a.chainID = fs.Uint64("chain-id", relayauth.TestnetChainID, "the signing domain's chain id")
	a.payouts = fs.String("payouts", relayauth.TestnetStoragePayouts, "the signing domain's StoragePayouts address")
	if many {
		a.opFlag = "operators"
		a.operators = fs.String(a.opFlag, "", "each instance's operator address, comma-separated in -instances' order; required with a key")
	} else {
		a.operators = fs.String(a.opFlag, "", "the instance's operator address, which its Status answers; required with a key")
	}
	a.ca = fs.String("ca", "", "path to PEM roots that verify the instances' certificates, instead of the system roots")
	a.insecure = fs.Bool("insecure", false, "dial in plaintext, to a loopback address alone")
	return a
}

// options are each of n instances' dial options, or the flags' problem.
func (a *auth) options(n int) ([][]sdk.DialOption, error) {
	var base []sdk.DialOption
	switch {
	case *a.ca != "" && *a.insecure:
		return nil, errors.New("-ca verifies a TLS instance and -insecure dials in plaintext: drop one")
	case *a.insecure:
		base = append(base, sdk.WithInsecure())
	case *a.ca != "":
		roots, err := readRoots(*a.ca)
		if err != nil {
			return nil, err
		}
		base = append(base, sdk.WithRootCAs(roots))
	}
	out := make([][]sdk.DialOption, n)
	for i := range out {
		out[i] = base
	}
	key, err := a.key()
	if err != nil {
		return nil, err
	}
	if key == nil {
		if *a.operators != "" {
			return nil, fmt.Errorf("-%s names the instance a key signs for: give -user-key or %s", a.opFlag, envUserKey)
		}
		return out, nil
	}
	if *a.chainID == 0 {
		return nil, errors.New("-chain-id must name a chain")
	}
	if !isAddress(*a.payouts) {
		return nil, fmt.Errorf("-payouts %q is not an address", *a.payouts)
	}
	domain := relayauth.Domain{ChainID: *a.chainID, VerifyingContract: common.HexToAddress(*a.payouts)}
	ops := strings.Split(*a.operators, ",")
	if *a.operators == "" || len(ops) != n {
		return nil, fmt.Errorf("-%s must name each instance's operator address, %d in all, in the instances' order", a.opFlag, n)
	}
	for i, op := range ops {
		if !isAddress(op) {
			return nil, fmt.Errorf("-%s %q is not an address", a.opFlag, op)
		}
		out[i] = append(append([]sdk.DialOption(nil), base...), sdk.WithKey(key, domain, common.HexToAddress(op)))
	}
	return out, nil
}

// key is the caller's key: KVLOAD_USER_KEY's, else the one in -user-key's
// file; nil when neither is given. A -user-key that is itself a key is
// refused as leaked, whether or not KVLOAD_USER_KEY is set, and no error
// quotes a key.
func (a *auth) key() (*ecdsa.PrivateKey, error) {
	if isKeyValue(*a.userKey) {
		return nil, errors.New("-user-key takes the path of a 0600 file holding the key, not the key itself: " +
			"a command line is visible to every user of the host, so treat this key as leaked")
	}
	v, from := strings.TrimSpace(os.Getenv(envUserKey)), envUserKey
	if v == "" && *a.userKey != "" {
		s, err := tomlconf.ReadSecret(*a.userKey)
		if err != nil {
			return nil, fmt.Errorf("-user-key %s: %w", *a.userKey, err)
		}
		v, from = s, "-user-key's file"
	}
	if v == "" {
		return nil, nil
	}
	k, err := crypto.HexToECDSA(strings.TrimPrefix(v, "0x"))
	if err != nil {
		return nil, fmt.Errorf("%s holds no hex secp256k1 private key", from)
	}
	return k, nil
}

// isKeyValue says whether v is a private key rather than a path: 64 hex
// digits, 0x or not.
func isKeyValue(v string) bool {
	h := strings.TrimPrefix(strings.TrimSpace(v), "0x")
	_, err := hex.DecodeString(h)
	return len(h) == 64 && err == nil
}

// isAddress says whether v is 0x and 40 hex digits.
func isAddress(v string) bool { return strings.HasPrefix(v, "0x") && common.IsHexAddress(v) }

// readRoots reads the PEM certificates in path.
func readRoots(path string) (*x509.CertPool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-ca: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("-ca %s holds no PEM certificate", path)
	}
	return roots, nil
}
