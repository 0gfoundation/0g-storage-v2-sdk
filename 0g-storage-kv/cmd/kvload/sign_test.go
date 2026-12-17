package main

import (
	"crypto/ecdsa"
	"crypto/tls"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakegate"
)

var someStream = strings.Repeat("ab", 16)

// keyFile writes key's hex to a file of mode perm and returns its path.
func keyFile(t *testing.T, key *ecdsa.PrivateKey, perm os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "kv.key")
	if err := os.WriteFile(p, []byte(hex.EncodeToString(crypto.FromECDSA(key))+"\n"), perm); err != nil {
		t.Fatal(err)
	}
	return p
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// gateFor starts a guarded fake gate admitting key, in plaintext unless
// opts give credentials.
func gateFor(t *testing.T, key *ecdsa.PrivateKey, opts ...grpc.ServerOption) (*fakegate.Gate, string) {
	t.Helper()
	g := &fakegate.Gate{Caller: crypto.PubkeyToAddress(key.PublicKey)}
	return g, fakegate.Start(t, g, opts...)
}

// §10.2: -user-key names a 0600 file holding the key, which signs every
// call for -operator under the testnet's domain by default; every call the
// gate sees is signed and admitted.
func TestKvloadSignsEveryCallWithTheUserKey(t *testing.T) {
	key := newKey(t)
	g, addr := gateFor(t, key)
	mustKvload(t, "put", "-instance", addr, "-insecure", "-user-key", keyFile(t, key, 0o600),
		"-operator", g.Operator.Hex(), "-stream", someStream, "-key", "k", "-value", "v")
	if out := mustKvload(t, "get", "-instance", addr, "-insecure", "-user-key", keyFile(t, key, 0o600),
		"-operator", g.Operator.Hex(), "-stream", someStream, "-key", "k"); strings.TrimSpace(out) != "v" {
		t.Fatalf("get printed %q", out)
	}
	if got := strings.Join(g.Methods(), ","); got != "Begin,Commit,Get" {
		t.Fatalf("the gate saw %s", got)
	}
	for _, c := range g.Seen() {
		if !c.Signed || c.Code != codes.OK {
			t.Fatalf("the gate saw %+v; want every call signed and admitted", c)
		}
	}
}

// §10.2: KVLOAD_USER_KEY holds the key itself and wins over -user-key.
func TestKvloadUserKeyFromTheEnvironmentWins(t *testing.T) {
	key := newKey(t)
	g, addr := gateFor(t, key)
	t.Setenv("KVLOAD_USER_KEY", "0x"+hex.EncodeToString(crypto.FromECDSA(key)))
	mustKvload(t, "get", "-instance", addr, "-insecure", "-user-key", keyFile(t, newKey(t), 0o600),
		"-operator", g.Operator.Hex(), "-stream", someStream, "-key", "k")
}

// §10.2: the key is never a flag's value: -user-key given a key is refused
// as leaked without echoing it, KVLOAD_USER_KEY set or not, and a key file
// that group or others can read is refused.
func TestKvloadTakesTheUserKeyByPathAlone(t *testing.T) {
	key := newKey(t)
	secret := hex.EncodeToString(crypto.FromECDSA(key))
	for _, v := range []string{secret, "0x" + secret} {
		code, out, errOut := kvload(t, "get", "-insecure", "-user-key", v, "-operator", fakegate.DefaultOperator.Hex(), "-stream", someStream, "-key", "k")
		if code != exitUsage || !strings.Contains(errOut, "leaked") || strings.Contains(out+errOut, secret) {
			t.Fatalf("-user-key <the key itself>: exit %d, %q", code, errOut)
		}
	}
	t.Run("with KVLOAD_USER_KEY set", func(t *testing.T) {
		t.Setenv("KVLOAD_USER_KEY", hex.EncodeToString(crypto.FromECDSA(newKey(t))))
		code, out, errOut := kvload(t, "get", "-insecure", "-user-key", secret, "-operator", fakegate.DefaultOperator.Hex(), "-stream", someStream, "-key", "k")
		if code != exitUsage || !strings.Contains(errOut, "leaked") || strings.Contains(out+errOut, secret) {
			t.Fatalf("-user-key <the key itself> beside the variable: exit %d, %q", code, errOut)
		}
	})
	code, _, errOut := kvload(t, "get", "-insecure", "-user-key", keyFile(t, key, 0o644), "-operator", fakegate.DefaultOperator.Hex(), "-stream", someStream, "-key", "k")
	if code != exitUsage || !strings.Contains(errOut, "-user-key") || !strings.Contains(errOut, "0600") {
		t.Fatalf("a key file others can read: exit %d, %q", code, errOut)
	}
}

// §10.2: a key needs each instance's operator, as many -operators as
// -instances; an operator without a key is refused.
func TestKvloadNeedsEachInstancesOperatorWithAKey(t *testing.T) {
	t.Setenv("KVLOAD_USER_KEY", hex.EncodeToString(crypto.FromECDSA(newKey(t))))
	op := fakegate.DefaultOperator.Hex()
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"get", "-insecure", "-stream", someStream, "-key", "k"}, "-operator"},
		{[]string{"get", "-insecure", "-operator", "0x12", "-stream", someStream, "-key", "k"}, "-operator"},
		{[]string{"counter", "-insecure", "-instances", "127.0.0.1:1,127.0.0.1:2", "-operators", op, "-stream", someStream, "-key", "k"}, "-operators"},
		{[]string{"get", "-insecure", "-operator", op, "-chain-id", "0", "-stream", someStream, "-key", "k"}, "-chain-id"},
		{[]string{"get", "-insecure", "-operator", op, "-payouts", "nope", "-stream", someStream, "-key", "k"}, "-payouts"},
	} {
		if code, _, errOut := kvload(t, c.args...); code != exitUsage || !strings.Contains(errOut, c.says) {
			t.Errorf("kvload %s: exit %d, %q; want a usage error naming %s", strings.Join(c.args, " "), code, errOut, c.says)
		}
	}
	t.Setenv("KVLOAD_USER_KEY", "")
	if code, _, errOut := kvload(t, "get", "-insecure", "-operator", op, "-stream", someStream, "-key", "k"); code != exitUsage || !strings.Contains(errOut, "-operator") {
		t.Errorf("-operator without a key: exit %d, %q", code, errOut)
	}
}

// §10: kvload signs under -chain-id and -payouts; an instance verifying
// under another domain fails the call naming both.
func TestKvloadNamesBothDomainsOnAnotherDomain(t *testing.T) {
	key := newKey(t)
	g, addr := gateFor(t, key)
	code, _, errOut := kvload(t, "get", "-instance", addr, "-insecure", "-user-key", keyFile(t, key, 0o600),
		"-operator", g.Operator.Hex(), "-chain-id", "1", "-stream", someStream, "-key", "k")
	if code != exitFailed || !strings.Contains(errOut, "16602:") || !strings.Contains(errOut, "1:") {
		t.Fatalf("exit %d, %q; want a failure naming both domains", code, errOut)
	}
}

// §10.2: TLS is the default; -ca names the roots that verify the instance,
// and goes with no -insecure.
func TestKvloadVerifiesTheInstanceWithCA(t *testing.T) {
	cert, _, pemCert := fakegate.Cert(t)
	key := newKey(t)
	g, addr := gateFor(t, key, grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}})))
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pemCert, 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"get", "-instance", addr, "-user-key", keyFile(t, key, 0o600), "-operator", g.Operator.Hex(), "-stream", someStream, "-key", "k"}
	mustKvload(t, append(args, "-ca", ca)...)
	if code, _, errOut := kvload(t, args...); code != exitFailed || !strings.Contains(errOut, "x509") || strings.Contains(errOut, "-insecure") {
		t.Fatalf("against the system roots: exit %d, %q; want a verification failure, which no -insecure fixes", code, errOut)
	}
	if code, _, errOut := kvload(t, append(args, "-ca", ca, "-insecure")...); code != exitUsage || !strings.Contains(errOut, "-ca") {
		t.Fatalf("-ca with -insecure: exit %d, %q", code, errOut)
	}
	if code, _, errOut := kvload(t, append(args, "-ca", filepath.Join(t.TempDir(), "none.pem"))...); code != exitUsage || !strings.Contains(errOut, "-ca") {
		t.Fatalf("-ca naming no file: exit %d, %q", code, errOut)
	}
}

// §10.2: a TLS failure against a loopback address names -insecure, the
// likely fix for an open local instance.
func TestKvloadNamesInsecureOnATLSFailureAtLoopback(t *testing.T) {
	addr := fakegate.Start(t, &fakegate.Gate{Open: true})
	code, _, errOut := kvload(t, "get", "-instance", addr, "-stream", someStream, "-key", "k")
	if code != exitFailed || !strings.Contains(errOut, "-insecure") {
		t.Fatalf("exit %d, %q; want a failure naming -insecure", code, errOut)
	}
}
