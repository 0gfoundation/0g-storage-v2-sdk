package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account/accountfake"
)

// serveFake is a default accountfake behind an HTTP server, and its URL.
func serveFake(t *testing.T) (*accountfake.Fake, string) {
	t.Helper()
	f := accountfake.New(accountfake.DefaultConfig())
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// mailedCode is stdin answering the code f mailed to address, its last
// digit changed when wrong, and a newline. A read before the code is
// mailed fails: register asks for it only once the service has sent it.
type mailedCode struct {
	f       *accountfake.Fake
	address string
	wrong   bool
	rest    io.Reader
}

func (r *mailedCode) Read(p []byte) (int, error) {
	if r.rest == nil {
		code, ok := r.f.EmailCode(r.address)
		if !ok {
			return 0, errors.New("stdin read before a code was mailed to " + r.address)
		}
		if r.wrong {
			last := code[len(code)-1] - '0'
			code = code[:len(code)-1] + string(rune('0'+(last+1)%10))
		}
		r.rest = strings.NewReader(code + "\n")
	}
	return r.rest.Read(p)
}

// codeReader types the code f mailed to address.
func codeReader(f *accountfake.Fake, address string) io.Reader {
	return &mailedCode{f: f, address: address}
}

// wrongCodeReader types the code f mailed to address with its last digit changed.
func wrongCodeReader(f *accountfake.Fake, address string) io.Reader {
	return &mailedCode{f: f, address: address, wrong: true}
}

// readKey is the key saved at p.
func readKey(t *testing.T, p string) *ecdsa.PrivateKey {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	k, err := crypto.HexToECDSA(strings.TrimPrefix(strings.TrimSpace(string(b)), "0x"))
	if err != nil {
		t.Fatalf("the file at %s holds no key: %v", p, err)
	}
	return k
}

func TestRegisterByEmail(t *testing.T) {
	f, url := serveFake(t)
	_, personal, pp := f.User("ada@example.com")
	p := filepath.Join(t.TempDir(), "storage.key")
	var stdout, stderr bytes.Buffer
	code := run([]string{"register", "-email", "ada@example.com", "-user-key", p, "-account-service", url},
		codeReader(f, "ada@example.com"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", code, stderr.String())
	}
	addr := crypto.PubkeyToAddress(readKey(t, p).PublicKey).Hex()
	prefix := "client: register: key " + addr + " registered as "
	suffix := " in account " + personal + " (principal " + pp + "); saved to " + p + "\n"
	if got := stdout.String(); !strings.HasPrefix(got, prefix) || !strings.HasSuffix(got, suffix) ||
		len(got) <= len(prefix)+len(suffix) {
		t.Errorf("stdout %q, want %q, a key id and %q", got, prefix, suffix)
	}
	if want := "client: register: a code was mailed to ada@example.com; type it and press Enter:\n"; stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("the key file's mode is %#o, want 0600", perm)
	}
}

func TestRegisterUsageErrors(t *testing.T) {
	t.Setenv("CLIENT_MGMT_KEY", "")
	f, url := serveFake(t)
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing.key")
	if err := os.WriteFile(existing, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(dir, "dangling.key")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(dir, "fresh.key")
	for name, args := range map[string][]string{
		"no form":                 {"-user-key", fresh},
		"no -user-key":            {"-email", "ada@example.com"},
		"a -user-key that exists": {"-email", "ada@example.com", "-user-key", existing},
		"a dangling symlink":      {"-email", "ada@example.com", "-user-key", dangling},
		"an unknown flag":         {"-email", "ada@example.com", "-user-key", fresh, "-nope"},
		"an argument":             {"-email", "ada@example.com", "-user-key", fresh, "extra"},
	} {
		var stdout, stderr bytes.Buffer
		args = append(append([]string{"register"}, args...), "-account-service", url)
		if code := run(args, strings.NewReader(""), &stdout, &stderr); code != 2 {
			t.Errorf("%s: exit %d, want 2; stderr:\n%s", name, code, stderr.String())
		}
	}
	if b, _ := os.ReadFile(existing); string(b) != "x" {
		t.Errorf("the existing file holds %q, want %q", b, "x")
	}
	if _, err := os.Lstat(fresh); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a usage error saved a key at %s: %v", fresh, err)
	}
	if n := f.Calls("POST /v1/auth/email/start"); n != 0 {
		t.Errorf("usage errors called the account service %d times, want none", n)
	}
}

func TestRegisterRemovesTheFileOnARefusal(t *testing.T) {
	f, url := serveFake(t)
	p := filepath.Join(t.TempDir(), "storage.key")
	var stdout, stderr bytes.Buffer
	code := run([]string{"register", "-email", "ada@example.com", "-user-key", p, "-account-service", url},
		wrongCodeReader(f, "ada@example.com"), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stderr:\n%s", code, stderr.String())
	}
	for _, want := range []string{"bad_code", "the code is wrong or has expired: run register again for a new one"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr %q, want it to hold %q", stderr.String(), want)
		}
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the key file after a refusal: %v, want it gone", err)
	}
}

func TestRegisterKeepsTheFileWhenTheOutcomeIsUnknown(t *testing.T) {
	f, url := serveFake(t)
	f.Fail("POST /v1/accounts/{id}/keys", http.StatusServiceUnavailable, "unavailable", 3)
	p := filepath.Join(t.TempDir(), "storage.key")
	var stdout, stderr bytes.Buffer
	code := run([]string{"register", "-email", "ada@example.com", "-user-key", p, "-account-service", url},
		codeReader(f, "ada@example.com"), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stderr:\n%s", code, stderr.String())
	}
	if want := "the key at " + p + " is kept"; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr %q, want it to hold %q", stderr.String(), want)
	}
	readKey(t, p)
}

func TestTypedCode(t *testing.T) {
	const prompt = "client: register: a code was mailed to ada@example.com; type it and press Enter:\n"
	for typed, want := range map[string]string{"123456\n": "123456", " 123456 \r\nmore\n": "123456", "123456": "123456"} {
		var stderr bytes.Buffer
		got, err := typedCode("register", "ada@example.com", strings.NewReader(typed), &stderr)(context.Background())
		if err != nil || got != want {
			t.Errorf("typed %q: %q, %v, want %q", typed, got, err, want)
		}
		if stderr.String() != prompt {
			t.Errorf("typed %q: stderr %q, want %q", typed, stderr.String(), prompt)
		}
	}
	for _, typed := range []string{"", "\n", "  \n"} {
		if _, err := typedCode("register", "ada@example.com", strings.NewReader(typed), &bytes.Buffer{})(context.Background()); err == nil {
			t.Errorf("typed %q: no error, want one", typed)
		}
	}
	broken := iotest.ErrReader(errors.New("stdin is gone"))
	if _, err := typedCode("register", "ada@example.com", broken, &bytes.Buffer{})(context.Background()); err == nil || !strings.Contains(err.Error(), "stdin is gone") {
		t.Errorf("a broken stdin: %v, want its error", err)
	}
}

// writeHexKey saves a fresh key in a 0600 file named name in dir: its path
// and the key.
func writeHexKey(t *testing.T, dir, name string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := register.WriteKeyFile(p, k); err != nil {
		t.Fatal(err)
	}
	return p, k
}

func TestRegisterByWallet(t *testing.T) {
	f, url := serveFake(t)
	dir := t.TempDir()
	w, wallet := writeHexKey(t, dir, "wallet.key")
	walletAddr := crypto.PubkeyToAddress(wallet.PublicKey).Hex()
	_, personal, _ := f.User(walletAddr)
	p := filepath.Join(dir, "storage.key")
	var stdout, stderr bytes.Buffer
	code := run([]string{"register", "-wallet-key", w, "-user-key", p, "-account-service", url,
		"-console", "https://console.example", "-chain-id", "16602"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", code, stderr.String())
	}
	addr := crypto.PubkeyToAddress(readKey(t, p).PublicKey).Hex()
	if addr == walletAddr {
		t.Fatal("the saved storage key is the wallet's")
	}
	if want := "client: register: key " + addr + " registered as "; !strings.HasPrefix(stdout.String(), want) {
		t.Errorf("stdout %q, want it to start %q", stdout.String(), want)
	}
	if want := " in account " + personal + " "; !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout %q, want it to hold %q", stdout.String(), want)
	}
	// The wallet is not the key, so nothing warns of that; its user has no
	// email, which register tells once, naming the service, the console and
	// the chain it was given: bind-email would go to the testnet's otherwise.
	if want := "client: register: no email is bound: no warning comes before unpaid files are erased (client balance shows from when); " +
		"bind one with client bind-email -wallet-key " + w + " -email <address> -account-service " + url +
		" -console https://console.example -chain-id 16602\n"; stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}

	fresh := filepath.Join(dir, "fresh.key")
	for name, w := range map[string]string{
		"a wallet file holding no key": writeFile(t, dir, "junk.key", "0xnothex\n"),
		"a group-readable wallet file": writeMode(t, w, 0o640),
		"no wallet file":               filepath.Join(dir, "nowhere.key"),
	} {
		var stdout, stderr bytes.Buffer
		args := []string{"register", "-wallet-key", w, "-user-key", fresh, "-account-service", url}
		if code := run(args, strings.NewReader(""), &stdout, &stderr); code != 2 {
			t.Errorf("%s: exit %d, want 2; stderr:\n%s", name, code, stderr.String())
		}
		if strings.Contains(stderr.String(), "nothex") {
			t.Errorf("%s: stderr %q echoes the file's contents", name, stderr.String())
		}
	}
	if _, err := os.Lstat(fresh); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a usage error saved a key at %s: %v", fresh, err)
	}
}

func TestRegisterWalletAsKey(t *testing.T) {
	f, url := serveFake(t)
	dir := t.TempDir()
	w, wallet := writeHexKey(t, dir, "wallet.key")
	walletAddr := crypto.PubkeyToAddress(wallet.PublicKey).Hex()
	f.User(walletAddr)
	var stdout, stderr bytes.Buffer
	code := run([]string{"register", "-wallet-key", w, "-wallet-as-key", "-account-service", url,
		"-console", "https://console.example"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if want := "client: register: key " + walletAddr + " registered as "; !strings.HasPrefix(stdout.String(), want) {
		t.Errorf("stdout %q, want it to start %q", stdout.String(), want)
	}
	// The warning, then that no email is bound, naming the flags given alone.
	want := "client: register: warning: the wallet you sign in with is now also a storage key of the account: " +
		"anyone holding it can use and spend the account, and removing the wallet from your user revokes the key\n" +
		"client: register: no email is bound: no warning comes before unpaid files are erased (client balance shows from when); " +
		"bind one with client bind-email -wallet-key " + w + " -email <address> -account-service " + url + " -console https://console.example\n"
	if stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "wallet.key" {
		t.Errorf("the directory holds %v (%v), want the wallet's file alone", entries, err)
	}

	p := filepath.Join(dir, "storage.key")
	for name, args := range map[string][]string{
		"-wallet-as-key with -user-key": {"-wallet-key", w, "-wallet-as-key", "-user-key", p},
		"-wallet-as-key with -email":    {"-email", "ada@example.com", "-wallet-as-key"},
		"-wallet-as-key alone":          {"-wallet-as-key"},
		"-email with -wallet-key":       {"-email", "ada@example.com", "-wallet-key", w, "-user-key", p},
		"a wallet file holding no key":  {"-wallet-key", writeFile(t, dir, "junk.key", "0xnothex\n"), "-user-key", p},
		"a group-readable wallet file":  {"-wallet-key", writeMode(t, w, 0o640), "-user-key", p},
	} {
		var stdout, stderr bytes.Buffer
		args = append(append([]string{"register"}, args...), "-account-service", url)
		if code := run(args, strings.NewReader(""), &stdout, &stderr); code != 2 {
			t.Errorf("%s: exit %d, want 2; stderr:\n%s", name, code, stderr.String())
		}
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a usage error saved a key at %s: %v", p, err)
	}
}

// writeFile writes body to a 0600 file named name in dir and is its path.
func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// writeMode is a copy of the file at p with mode perm.
func writeMode(t *testing.T, p string, perm os.FileMode) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	q := p + ".copy"
	if err := os.WriteFile(q, b, perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(q, perm); err != nil {
		t.Fatal(err)
	}
	return q
}

func TestRegisterReadsTheManagementKeyFromAFileOrTheEnvironment(t *testing.T) {
	f, url := serveFake(t)
	_, acct, pp := f.User("ada@example.com")
	token := f.MgmtKey(pp, "keys:create")
	dir := t.TempDir()
	p := filepath.Join(dir, "storage.key")
	register := func(env string, args ...string) (int, string, string) {
		t.Setenv("CLIENT_MGMT_KEY", env)
		var stdout, stderr bytes.Buffer
		args = append(append([]string{"register"}, args...), "-account-service", url)
		code := run(args, strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	open := writeMode(t, writeFile(t, dir, "mgmt.key", token+"\n"), 0o644)
	code, _, stderr := register("", "-mgmt-key", open, "-account", acct, "-principal", pp, "-user-key", p)
	if code != 2 || !strings.Contains(stderr, "chmod 600") || strings.Contains(stderr, token) {
		t.Errorf("a 0644 file: exit %d, stderr %q; want 2, chmod 600 named and no token", code, stderr)
	}
	// Every usage error also prints registerUsage, which names -account and
	// -principal itself, so each row pins stderr's first line: the message.
	const needsBoth = "client: register: a management key names no account or principal: pass -account <id> and -principal <id>"
	for _, row := range []struct {
		name    string
		args    []string
		wantMsg string
	}{
		{"neither -account nor -principal", []string{"-user-key", p}, needsBoth},
		{"no -principal", []string{"-account", acct, "-user-key", p}, needsBoth},
		{"no -account", []string{"-principal", pp, "-user-key", p}, needsBoth},
		{"with -email", []string{"-mgmt-key", writeFile(t, dir, "ok.key", token), "-email", "ada@example.com", "-account", acct, "-principal", pp, "-user-key", p},
			"client: register: sign in by one of -email, -wallet-key or -mgmt-key"},
		{"with -wallet-as-key", []string{"-mgmt-key", filepath.Join(dir, "ok.key"), "-wallet-as-key", "-account", acct, "-principal", pp},
			"client: register: -wallet-as-key registers the wallet you sign in with: pass -wallet-key <path>"},
	} {
		code, _, stderr := register(token, row.args...)
		first, _, _ := strings.Cut(stderr, "\n")
		if code != 2 || !strings.HasPrefix(first, row.wantMsg) {
			t.Errorf("%s: exit %d, stderr's first line %q; want 2 and %q", row.name, code, first, row.wantMsg)
		}
	}
	code, _, stderr = register("sk-nope", "-account", acct, "-principal", pp, "-user-key", p)
	if code != 2 || strings.Contains(stderr, "sk-nope") {
		t.Errorf("CLIENT_MGMT_KEY=sk-nope: exit %d, stderr %q; want 2 and no token", code, stderr)
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a usage error saved a key at %s: %v", p, err)
	}

	code, stdout, stderr := register(token, "-account", acct, "-principal", pp, "-user-key", p)
	if code != 0 {
		t.Fatalf("CLIENT_MGMT_KEY: exit %d, want 0; stderr:\n%s", code, stderr)
	}
	addr := crypto.PubkeyToAddress(readKey(t, p).PublicKey).Hex()
	if want := " in account " + acct + " (principal " + pp + "); saved to " + p + "\n"; !strings.Contains(stdout, addr) ||
		!strings.HasSuffix(stdout, want) {
		t.Errorf("stdout %q, want %s and %q", stdout, addr, want)
	}
}

func TestRegisterNeverEchoesSecrets(t *testing.T) {
	t.Setenv("CLIENT_MGMT_KEY", "")
	f, url := serveFake(t)
	_, acct, pp := f.User("ada@example.com")
	token := f.MgmtKey(pp, "keys:read")
	dir := t.TempDir()
	p := filepath.Join(dir, "storage.key")
	var stdout, stderr bytes.Buffer
	code := run([]string{"register", "-mgmt-key", writeFile(t, dir, "mgmt.key", token+"\n"),
		"-account", acct, "-principal", pp, "-user-key", p, "-account-service", url}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "missing_scope") {
		t.Fatalf("a keys:read token: exit %d, stderr %q; want 1 and missing_scope", code, stderr.String())
	}
	if want := "client: register: the management key does not hold keys:create: make one that does in the console\n"; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr %q, want it to hold %q", stderr.String(), want)
	}
	for _, out := range []string{stdout.String(), stderr.String()} {
		if strings.Contains(out, token) || strings.Contains(out, token[3:13]) {
			t.Errorf("the output %q echoes the token", out)
		}
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the key file after a refusal: %v, want it gone", err)
	}

	// A secret passed as the flag's value instead of a path is refused by
	// the flag's name alone, never echoed.
	wallet, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	walletHex := hex.EncodeToString(crypto.FromECDSA(wallet))
	for name, c := range map[string]struct {
		args   []string
		secret string
		flag   string
	}{
		"an inline 0x wallet key":   {[]string{"-wallet-key", "0x" + walletHex}, walletHex, "-wallet-key"},
		"an inline bare wallet key": {[]string{"-wallet-key", walletHex}, walletHex, "-wallet-key"},
		"an inline management key": {[]string{"-mgmt-key", token, "-account", acct, "-principal", pp},
			token[3:], "-mgmt-key"},
	} {
		var stdout, stderr bytes.Buffer
		args := append([]string{"register"}, c.args...)
		args = append(args, "-user-key", p, "-account-service", url)
		if code := run(args, strings.NewReader(""), &stdout, &stderr); code != 2 {
			t.Errorf("%s: exit %d, want 2; stderr:\n%s", name, code, stderr.String())
		}
		if want := "client: register: " + c.flag + " takes the path of a 0600 file"; !strings.HasPrefix(stderr.String(), want) {
			t.Errorf("%s: stderr %q does not start with the refusal %q", name, stderr.String(), want)
		}
		for _, out := range []string{stdout.String(), stderr.String()} {
			if strings.Contains(out, c.secret[:16]) || strings.Contains(out, c.secret[len(c.secret)-16:]) {
				t.Errorf("%s: the output %q echoes the secret", name, out)
			}
		}
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an inline secret saved a key at %s: %v", p, err)
	}
}
