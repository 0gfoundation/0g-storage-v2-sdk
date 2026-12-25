package main

import (
	"crypto/ecdsa"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
)

// keyHex is k as a key file holds it: 0x and 64 hex digits.
func keyHex(k *ecdsa.PrivateKey) string { return "0x" + hex.EncodeToString(crypto.FromECDSA(k)) }

// keyFile writes k to a file of mode perm and returns its path.
func keyFile(t *testing.T, k *ecdsa.PrivateKey, perm os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "signer.key")
	if err := os.WriteFile(path, []byte(keyHex(k)+"\n"), perm); err != nil {
		t.Fatal(err)
	}
	return path
}

// signedBy is the flags that sign with k under d.
func signedBy(t *testing.T, k *ecdsa.PrivateKey, d kvauth.Domain) []string {
	t.Helper()
	return []string{"-key", keyFile(t, k, 0o600), "-chain-id", strconv.FormatUint(d.ChainID, 10),
		"-payouts", d.VerifyingContract.Hex()}
}

// keyFlags is the flags that sign with key 10 under the testnet's domain,
// for a fake node, which checks no signature.
func keyFlags(t *testing.T) []string {
	t.Helper()
	return []string{"-key", keyFile(t, kvexample.Key(10), 0o600)}
}

// GO-38: the signer is -key's file, which no group or other may read, or
// KVLOAD_KEY; -key never takes the key itself, and no error shows it.
// -payouts is a nonzero address and -chain-id nonzero. Each problem is a
// usage error, before any call.
func TestTheSignerIsAPrivateKeyFileOrKVLOAD_KEY(t *testing.T) {
	t.Setenv(keyEnv, "")
	k := kvexample.Key(10)
	junk := filepath.Join(t.TempDir(), "junk.key")
	if err := os.WriteFile(junk, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"status", "-insecure", "-owner", owner10}
	for _, c := range []struct {
		flags []string
		says  string
	}{
		{nil, "-key"},
		{[]string{"-key", keyFile(t, k, 0o644)}, "chmod 600"},
		{[]string{"-key", keyHex(k)}, "not the key itself"},
		{[]string{"-key", filepath.Join(t.TempDir(), "none.key")}, "-key"},
		{[]string{"-key", junk}, "not a hex secp256k1 private key"},
		{[]string{"-key", keyFile(t, k, 0o600), "-payouts", "nope"}, "-payouts"},
		{[]string{"-key", keyFile(t, k, 0o600), "-payouts", "0x0000000000000000000000000000000000000000"}, "-payouts"},
		{[]string{"-key", keyFile(t, k, 0o600), "-chain-id", "0"}, "-chain-id"},
	} {
		code, _, errOut := kvload(t, append(base, c.flags...)...)
		if code != exitUsage || !strings.Contains(errOut, c.says) || strings.Contains(errOut, keyHex(k)[2:]) {
			t.Errorf("status %v: exit %d, %q; want %d naming %q, never the key", c.flags, code, errOut, exitUsage, c.says)
		}
	}
	t.Setenv(keyEnv, "nope")
	if code, _, errOut := kvload(t, base...); code != exitUsage || !strings.Contains(errOut, keyEnv) {
		t.Errorf("a junk %s: exit %d, %q; want %d naming it", keyEnv, code, errOut, exitUsage)
	}
}
