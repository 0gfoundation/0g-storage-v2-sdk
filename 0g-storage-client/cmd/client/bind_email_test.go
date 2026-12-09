package main

import (
	"bytes"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account/accountfake"
)

// bindEmailWorld is a fake with a wallet's user made, the wallet's key
// file, the user's id and the account service's URL.
func bindEmailWorld(t *testing.T) (f *accountfake.Fake, wallet, user, url string) {
	t.Helper()
	f, url = serveFake(t)
	wallet, k := writeHexKey(t, t.TempDir(), "wallet.key")
	user, _, _ = f.User(crypto.PubkeyToAddress(k.PublicKey).Hex())
	return f, wallet, user, url
}

// bindEmail runs client bind-email with args, at url's account service and
// the fake's console, reading what is typed from stdin: its exit code,
// stdout and stderr.
func bindEmail(url string, stdin io.Reader, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	args = append(append([]string{"bind-email"}, args...), "-account-service", url, "-console", "https://console.example")
	code := run(args, stdin, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// boundLine is bind-email's stdout for ada@example.com bound to user by the
// wallet whose key file is at wallet: the wallet's address names it, so a
// key passed by mistake shows against what register and address print.
func boundLine(wallet, user string) string {
	k, err := readWalletKey(wallet)
	if err != nil {
		panic(err)
	}
	return "client: bind-email: wallet " + crypto.PubkeyToAddress(k.PublicKey).Hex() + " signs in as your user " + user +
		": ada@example.com is bound to it as its email\n"
}

func TestBindEmail(t *testing.T) {
	f, wallet, user, url := bindEmailWorld(t)
	code, stdout, stderr := bindEmail(url, codeReader(f, "ada@example.com"), "-wallet-key", wallet, "-email", "ada@example.com")
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", code, stderr)
	}
	if want := boundLine(wallet, user); stdout != want {
		t.Errorf("stdout %q, want %q", stdout, want)
	}
	if want := "client: bind-email: a code was mailed to ada@example.com; type it and press Enter:\n"; stderr != want {
		t.Errorf("stderr %q, want %q", stderr, want)
	}
	if u, _, _ := f.User("ada@example.com"); u != user {
		t.Errorf("the address signs in to %s, want the wallet's user %s", u, user)
	}
}

func TestBindEmailRefusals(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(f *accountfake.Fake)
		wrong bool
		want  []string
	}{
		{"a wrong code", nil, true, []string{"401 bad_code",
			"client: bind-email: the code is wrong or has expired: run bind-email again for a new one\n"}},
		{"an address another user holds", func(f *accountfake.Fake) { f.User("ada@example.com") }, false, []string{"409 login_taken",
			"client: bind-email: another user holds that address: if you bound it with another wallet by mistake, " +
				"run unbind-email with that wallet first; if a user was made by an email sign-in with it, or it is not yours, bind another address\n"}},
		{"email links turned off", func(f *accountfake.Fake) {
			f.Fail("POST /v1/me/logins/email/start", http.StatusForbidden, "login_disabled", 1)
		}, false, []string{"403 login_disabled",
			"client: bind-email: the account service does not offer this way of signing in or linking\n"}},
		{"wallet sign-ins turned off", func(f *accountfake.Fake) {
			f.Fail("POST /v1/auth/wallet/nonce", http.StatusForbidden, "login_disabled", 1)
		}, false, []string{"403 login_disabled",
			"client: bind-email: the account service does not offer this way of signing in or linking\n"}},
		{"an address the account service does not take", func(f *accountfake.Fake) {
			f.Fail("POST /v1/me/logins/email/start", http.StatusBadRequest, "bad_login", 1)
		}, false, []string{"400 bad_login", "client: bind-email: the account service takes no such email address\n"}},
		{"too many codes asked for", func(f *accountfake.Fake) {
			f.Fail("POST /v1/me/logins/email/start", http.StatusTooManyRequests, "rate_limited", 1)
		}, false, []string{"429 rate_limited", "client: bind-email: too many codes asked for: try again later\n"}},
		{"too many wrong codes", func(f *accountfake.Fake) {
			f.Fail("POST /v1/me/logins", http.StatusTooManyRequests, "locked_out", 1)
		}, false, []string{"429 locked_out", "client: bind-email: too many wrong codes: try again later\n"}},
	} {
		f, wallet, _, url := bindEmailWorld(t)
		if c.setup != nil {
			c.setup(f)
		}
		stdin := codeReader(f, "ada@example.com")
		if c.wrong {
			stdin = wrongCodeReader(f, "ada@example.com")
		}
		code, stdout, stderr := bindEmail(url, stdin, "-wallet-key", wallet, "-email", "ada@example.com")
		if code != 1 || stdout != "" {
			t.Errorf("%s: exit %d, stdout %q; want 1 and nothing", c.name, code, stdout)
		}
		for _, want := range c.want {
			if !strings.Contains(stderr, want) {
				t.Errorf("%s: stderr %q, want it to hold %q", c.name, stderr, want)
			}
		}
	}
}

// The code's prompt and the bound line name the address as the account
// service stores it, trimmed and lower-cased, not as -email typed it.
func TestBindEmailPrintsTheAddressAsStored(t *testing.T) {
	f, wallet, user, url := bindEmailWorld(t)
	code, stdout, stderr := bindEmail(url, codeReader(f, "ada@example.com"), "-wallet-key", wallet, "-email", " Ada@Example.COM ")
	if want := boundLine(wallet, user); code != 0 || stdout != want {
		t.Errorf("exit %d, stdout %q; want 0 and %q; stderr:\n%s", code, stdout, want, stderr)
	}
	if want := "client: bind-email: a code was mailed to ada@example.com; type it and press Enter:\n"; stderr != want {
		t.Errorf("stderr %q, want %q", stderr, want)
	}
	if u, _, _ := f.User("ada@example.com"); u != user {
		t.Errorf("the address signs in to %s, want the wallet's user %s", u, user)
	}
}

// An address the user holds already is bound again, as the account service
// answers it: exit 0 and the bound line, as the README promises.
func TestBindEmailAnAddressHeldAlready(t *testing.T) {
	f, wallet, user, url := bindEmailWorld(t)
	for i := range 2 {
		code, stdout, stderr := bindEmail(url, codeReader(f, "ada@example.com"), "-wallet-key", wallet, "-email", "ada@example.com")
		if want := boundLine(wallet, user); code != 0 || stdout != want {
			t.Errorf("bind %d: exit %d, stdout %q; want 0 and %q; stderr:\n%s", i+1, code, stdout, want, stderr)
		}
	}
	if u, _, _ := f.User("ada@example.com"); u != user {
		t.Errorf("the address signs in to %s, want the wallet's user %s", u, user)
	}
}

// A key file that never signed in, the storage key passed by mistake among
// them, binds the address to the new user its sign-in made: the bound line
// names that user, and a note on stderr says it is new and how to move the
// address to the wallet meant.
func TestBindEmailToANewUser(t *testing.T) {
	f, _, _, url := bindEmailWorld(t)
	stray, k := writeHexKey(t, t.TempDir(), "user.key")
	code, stdout, stderr := bindEmail(url, codeReader(f, "ada@example.com"), "-wallet-key", stray, "-email", "ada@example.com")
	user, _, _ := f.User(crypto.PubkeyToAddress(k.PublicKey).Hex())
	if want := boundLine(stray, user); code != 0 || stdout != want {
		t.Errorf("exit %d, stdout %q; want 0 and %q", code, stdout, want)
	}
	if want := "client: bind-email: " + user + " is a new user: this wallet had not signed in before; if you meant another wallet, " +
		"run unbind-email with this one, then bind-email with that one\n"; !strings.HasSuffix(stderr, want) {
		t.Errorf("stderr %q, want it to end %q", stderr, want)
	}
	if u, _, _ := f.User("ada@example.com"); u != user {
		t.Errorf("the address signs in to %s, want the new user %s", u, user)
	}
}

// A key that never signed in, passed by mistake, whose first run failed
// after its sign-in made its user: the rerun binds to that user, no longer
// new, and the bound line names the key's address, not the wallet's.
func TestBindEmailRerunNamesTheWallet(t *testing.T) {
	f, wallet, _, url := bindEmailWorld(t)
	stray, k := writeHexKey(t, t.TempDir(), "user.key")
	if code, _, stderr := bindEmail(url, wrongCodeReader(f, "ada@example.com"), "-wallet-key", stray, "-email", "ada@example.com"); code != 1 {
		t.Fatalf("the first run: exit %d, want 1; stderr:\n%s", code, stderr)
	}
	code, stdout, stderr := bindEmail(url, codeReader(f, "ada@example.com"), "-wallet-key", stray, "-email", "ada@example.com")
	user, _, _ := f.User(crypto.PubkeyToAddress(k.PublicKey).Hex())
	if want := boundLine(stray, user); code != 0 || stdout != want || stdout == boundLine(wallet, user) {
		t.Errorf("the rerun: exit %d, stdout %q; want 0 and %q; stderr:\n%s", code, stdout, want, stderr)
	}
}

func TestBindEmailUsageErrors(t *testing.T) {
	f, wallet, _, url := bindEmailWorld(t)
	dir := t.TempDir()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	inline := hex.EncodeToString(crypto.FromECDSA(k))
	for _, c := range []struct {
		name    string
		args    []string
		wantMsg string
	}{
		{"no -wallet-key", []string{"-email", "ada@example.com"}, "client: bind-email: -wallet-key <path> is required"},
		{"no -email", []string{"-wallet-key", wallet}, "client: bind-email: -email <address> is required"},
		{"an -email of spaces", []string{"-wallet-key", wallet, "-email", "  "}, "client: bind-email: -email <address> is required"},
		{"an -email with no @", []string{"-wallet-key", wallet, "-email", "ada.example.com"},
			`client: bind-email: -email "ada.example.com" is not an email address`},
		{"an -email with two @", []string{"-wallet-key", wallet, "-email", "ada@b@example.com"},
			`client: bind-email: -email "ada@b@example.com" is not an email address`},
		{"an -email with no name", []string{"-wallet-key", wallet, "-email", "@example.com"},
			`client: bind-email: -email "@example.com" is not an email address`},
		{"an -email with no domain", []string{"-wallet-key", wallet, "-email", "ada@ "},
			`client: bind-email: -email "ada@ " is not an email address`},
		{"an argument", []string{"-wallet-key", wallet, "-email", "ada@example.com", "extra"}, `client: bind-email: unexpected argument "extra"`},
		{"an unknown flag", []string{"-wallet-key", wallet, "-email", "ada@example.com", "-nope"}, "flag provided but not defined: -nope"},
		{"a wallet file holding no key", []string{"-wallet-key", writeFile(t, dir, "junk.key", "0xnothex\n"), "-email", "ada@example.com"},
			"client: bind-email: -wallet-key "},
		{"a group-readable wallet file", []string{"-wallet-key", writeMode(t, wallet, 0o640), "-email", "ada@example.com"},
			"client: bind-email: -wallet-key "},
		{"an inline wallet key", []string{"-wallet-key", inline, "-email", "ada@example.com"},
			"client: bind-email: -wallet-key takes the path of a 0600 file"},
	} {
		name := c.name
		code, stdout, stderr := bindEmail(url, strings.NewReader(""), c.args...)
		first, _, _ := strings.Cut(stderr, "\n")
		if code != 2 || !strings.HasPrefix(first, c.wantMsg) {
			t.Errorf("%s: exit %d, stderr's first line %q; want 2 and %q", name, code, first, c.wantMsg)
		}
		if !strings.Contains(stderr, bindEmailUsage) || stdout != "" {
			t.Errorf("%s: stderr %q, stdout %q; want the usage on stderr alone", name, stderr, stdout)
		}
		for _, secret := range []string{"nothex", inline[:16]} {
			if strings.Contains(stderr, secret) {
				t.Errorf("%s: stderr %q echoes the file or the key", name, stderr)
			}
		}
	}
	if n := f.Calls("POST /v1/auth/wallet/nonce"); n != 0 {
		t.Errorf("usage errors called the account service %d times, want none", n)
	}
	if code, _, _ := bindEmail(url, strings.NewReader(""), "-h"); code != 0 {
		t.Errorf("-h: exit %d, want 0", code)
	}
}
