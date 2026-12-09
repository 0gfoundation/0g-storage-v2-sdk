package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account/accountfake"
)

// unbindEmail runs client unbind-email with args, at url's account service
// and the fake's console: its exit code, stdout and stderr.
func unbindEmail(url string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	args = append(append([]string{"unbind-email"}, args...), "-account-service", url, "-console", "https://console.example")
	code := run(args, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// An address bound with the wrong wallet moves to the right one: unbound
// with the wallet that bound it, which names it as stored and says every
// session of the user ended, then bound with the right wallet.
func TestUnbindEmailMovesAnAddressToAnotherWallet(t *testing.T) {
	f, wallet, user, url := bindEmailWorld(t)
	wrong, _ := writeHexKey(t, t.TempDir(), "user.key")
	if code, _, stderr := bindEmail(url, codeReader(f, "ada@example.com"), "-wallet-key", wrong, "-email", "ada@example.com"); code != 0 {
		t.Fatalf("bind with the wrong wallet: exit %d; stderr:\n%s", code, stderr)
	}
	code, stdout, stderr := unbindEmail(url, "-wallet-key", wrong, "-email", " Ada@Example.COM ")
	if want := "client: unbind-email: ada@example.com is unbound from your user\n"; code != 0 || stdout != want {
		t.Fatalf("unbind: exit %d, stdout %q; want 0 and %q; stderr:\n%s", code, stdout, want, stderr)
	}
	if want := "client: unbind-email: every session of your user was ended: sign in again where you need one\n"; stderr != want {
		t.Errorf("stderr %q, want %q", stderr, want)
	}
	if code, _, stderr := bindEmail(url, codeReader(f, "ada@example.com"), "-wallet-key", wallet, "-email", "ada@example.com"); code != 0 {
		t.Fatalf("bind with the right wallet: exit %d; stderr:\n%s", code, stderr)
	}
	if u, _, _ := f.User("ada@example.com"); u != user {
		t.Errorf("the address signs in to %s, want the right wallet's user %s", u, user)
	}
}

// unbind-email run again after it unbound the address: the service answers
// no_such_login, and the hint says it may be unbound already.
func TestUnbindEmailAgain(t *testing.T) {
	f, wallet, _, url := bindEmailWorld(t)
	if code, _, stderr := bindEmail(url, codeReader(f, "ada@example.com"), "-wallet-key", wallet, "-email", "ada@example.com"); code != 0 {
		t.Fatalf("bind: exit %d; stderr:\n%s", code, stderr)
	}
	if code, _, stderr := unbindEmail(url, "-wallet-key", wallet, "-email", "ada@example.com"); code != 0 {
		t.Fatalf("unbind: exit %d; stderr:\n%s", code, stderr)
	}
	code, _, stderr := unbindEmail(url, "-wallet-key", wallet, "-email", "ada@example.com")
	if want := "client: unbind-email: your user does not hold that address: it is unbound already"; code != 1 || !strings.Contains(stderr, want) {
		t.Errorf("unbind again: exit %d, stderr %q; want 1 and %q", code, stderr, want)
	}
}

func TestUnbindEmailRefusals(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(f *accountfake.Fake)
		email string
		want  []string
	}{
		{"an address the user does not hold", nil, "ada@example.com", []string{"404 no_such_login",
			"client: unbind-email: your user does not hold that address: it is unbound already, " +
				"or bound with another wallet: pass -wallet-key that wallet\n"}},
		{"an address the account service does not take", func(f *accountfake.Fake) {
			f.Fail("DELETE /v1/me/logins/{kind}/{subject}", http.StatusBadRequest, "bad_login", 1)
		}, "ada@example.com", []string{"400 bad_login", "client: unbind-email: the account service takes no such email address\n"}},
		{"the user's last login", func(f *accountfake.Fake) {
			f.Fail("DELETE /v1/me/logins/{kind}/{subject}", http.StatusConflict, "last_login", 1)
		}, "ada@example.com", []string{"409 last_login",
			"client: unbind-email: it is your user's last login that signs in, so it stays\n"}},
		{"a session that ended", func(f *accountfake.Fake) {
			f.Fail("DELETE /v1/me/logins/{kind}/{subject}", http.StatusUnauthorized, "invalid_session", 1)
		}, "ada@example.com", []string{"401 invalid_session", "client: unbind-email: the session ended: run unbind-email again\n"}},
		{"wallet sign-ins turned off", func(f *accountfake.Fake) {
			f.Fail("POST /v1/auth/wallet/nonce", http.StatusForbidden, "login_disabled", 1)
		}, "ada@example.com", []string{"403 login_disabled",
			"client: unbind-email: the account service does not offer this way of signing in or linking\n"}},
	} {
		f, wallet, _, url := bindEmailWorld(t)
		if c.setup != nil {
			c.setup(f)
		}
		code, stdout, stderr := unbindEmail(url, "-wallet-key", wallet, "-email", c.email)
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

func TestUnbindEmailUsageErrors(t *testing.T) {
	f, wallet, _, url := bindEmailWorld(t)
	dir := t.TempDir()
	for _, c := range []struct {
		name    string
		args    []string
		wantMsg string
	}{
		{"no -wallet-key", []string{"-email", "ada@example.com"}, "client: unbind-email: -wallet-key <path> is required"},
		{"no -email", []string{"-wallet-key", wallet}, "client: unbind-email: -email <address> is required"},
		{"an -email of spaces", []string{"-wallet-key", wallet, "-email", "  "}, "client: unbind-email: -email <address> is required"},
		{"an -email with no @", []string{"-wallet-key", wallet, "-email", "nope"}, `client: unbind-email: -email "nope" is not an email address`},
		{"an argument", []string{"-wallet-key", wallet, "-email", "ada@example.com", "extra"}, `client: unbind-email: unexpected argument "extra"`},
		{"an unknown flag", []string{"-wallet-key", wallet, "-email", "ada@example.com", "-nope"}, "flag provided but not defined: -nope"},
		{"a wallet file holding no key", []string{"-wallet-key", writeFile(t, dir, "junk.key", "0xnothex\n"), "-email", "ada@example.com"},
			"client: unbind-email: -wallet-key "},
	} {
		code, stdout, stderr := unbindEmail(url, c.args...)
		first, _, _ := strings.Cut(stderr, "\n")
		if code != 2 || !strings.HasPrefix(first, c.wantMsg) {
			t.Errorf("%s: exit %d, stderr's first line %q; want 2 and %q", c.name, code, first, c.wantMsg)
		}
		if !strings.Contains(stderr, unbindEmailUsage) || stdout != "" {
			t.Errorf("%s: stderr %q, stdout %q; want the usage on stderr alone", c.name, stderr, stdout)
		}
	}
	if n := f.Calls("POST /v1/auth/wallet/nonce"); n != 0 {
		t.Errorf("usage errors called the account service %d times, want none", n)
	}
	if code, _, _ := unbindEmail(url, "-h"); code != 0 {
		t.Errorf("-h: exit %d, want 0", code)
	}
}

// The usage lists unbind-email beside bind-email, and the Account block
// marks -account-service and -chain-id its too.
func TestHelpListsUnbindEmail(t *testing.T) {
	var stdout, stderr bytes.Buffer
	run([]string{"-h"}, strings.NewReader(""), &stdout, &stderr)
	help := stderr.String()
	for _, want := range []string{
		"client bind-email  -wallet-key <path> -email <address>\n  client unbind-email -wallet-key <path> -email <address>\n",
		"Account (register, bind-email, unbind-email, balance):\n",
		"http:// for a loopback host (register, bind-email,\n                            unbind-email; default: the testnet's)\n",
		"(register,\n                            bind-email, unbind-email; default: the testnet's)\n",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("client -h lacks %q:\n%s", want, help)
		}
	}
}
