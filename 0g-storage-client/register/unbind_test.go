package register

import (
	"context"
	"crypto/ecdsa"
	"net/http"
	"testing"
)

// The route UnbindEmail calls, as the fake counts it.
const unlinkRoute = "DELETE /v1/me/logins/{kind}/{subject}"

// unbind is UnbindEmail of address in w.
func (w bindWorld) unbind(address string) (string, error) {
	return UnbindEmail(context.Background(), w.cfg, w.wallet, address)
}

// An address bound to the wallet's user is unbound, named as the account
// service stores it, in one call, so it can be bound again and signs in to
// that user no more.
func TestUnbindEmail(t *testing.T) {
	w := newBindWorld(t)
	if err := w.bind("ada@example.com", codeFrom(w.f, "ada@example.com")); err != nil {
		t.Fatal(err)
	}
	removed, err := w.unbind(" Ada@Example.COM ")
	if err != nil || removed != "ada@example.com" {
		t.Fatalf("unbind: %q, %v; want ada@example.com, the address as the service stores it", removed, err)
	}
	if n := w.f.Calls(unlinkRoute); n != 1 {
		t.Errorf("the unlink was called %d times, want once", n)
	}
	// Bound again by a wallet after the unbind, as a user who bound it with
	// the wrong wallet does with the right one, and unbound again: then it
	// signs in to the wallet's user no more (User would make it a user).
	if err := w.bind("ada@example.com", codeFrom(w.f, "ada@example.com")); err != nil {
		t.Fatalf("bound again after the unbind: %v", err)
	}
	if _, err := w.unbind("ada@example.com"); err != nil {
		t.Fatalf("unbound again: %v", err)
	}
	if u, _, _ := w.f.User("ada@example.com"); u == w.user {
		t.Error("the address still signs in to the wallet's user")
	}
}

func TestUnbindEmailRefusals(t *testing.T) {
	for _, c := range []struct {
		name   string
		setup  func(w bindWorld)
		addr   string
		status int
		code   string
		unlink int // the calls the unlink takes
	}{
		{"an address the user does not hold", nil, "ada@example.com", http.StatusNotFound, "no_such_login", 1},
		{"another user's address", func(w bindWorld) { w.f.User("ada@example.com") }, "ada@example.com",
			http.StatusNotFound, "no_such_login", 1},
		{"not an address", nil, "nope", http.StatusBadRequest, "bad_login", 1},
		{"the user's last login", func(w bindWorld) { w.f.Fail(unlinkRoute, http.StatusConflict, "last_login", 1) },
			"ada@example.com", http.StatusConflict, "last_login", 1},
		{"a session that ended", func(w bindWorld) { w.f.Fail(unlinkRoute, http.StatusUnauthorized, "invalid_session", 1) },
			"ada@example.com", http.StatusUnauthorized, "invalid_session", 1},
		{"wallet sign-ins turned off", func(w bindWorld) {
			w.f.Fail("POST /v1/auth/wallet/nonce", http.StatusForbidden, "login_disabled", 1)
		}, "ada@example.com", http.StatusForbidden, "login_disabled", 0},
	} {
		w := newBindWorld(t)
		if c.setup != nil {
			c.setup(w)
		}
		if removed, err := w.unbind(c.addr); removed != "" || !isCode(err, c.status, c.code) {
			t.Errorf("%s: %q, %v; want nothing removed, %d %s", c.name, removed, err, c.status, c.code)
		}
		if n := w.f.Calls(unlinkRoute); n != c.unlink {
			t.Errorf("%s: the unlink was called %d times, want %d", c.name, n, c.unlink)
		}
	}
}

func TestUnbindEmailRefusesWhatItCannotActOn(t *testing.T) {
	cfg := Config{AccountService: "https://accounts.example", Console: "https://console.example", ChainID: 16602,
		HTTP: &http.Client{Transport: refuseAll{t}}}
	wallet := newKey(t)
	for name, c := range map[string]struct {
		change  func(*Config)
		wallet  *ecdsa.PrivateKey
		address string
	}{
		"no wallet":              {nil, nil, "ada@example.com"},
		"no address":             {nil, wallet, ""},
		"a blank address":        {nil, wallet, "  "},
		"no chain ID":            {func(c *Config) { c.ChainID = 0 }, wallet, "ada@example.com"},
		"no console":             {func(c *Config) { c.Console = "" }, wallet, "ada@example.com"},
		"a plain-HTTP service":   {func(c *Config) { c.AccountService = "http://accounts.example" }, wallet, "ada@example.com"},
		"a console's host alone": {func(c *Config) { c.Console = "console.example" }, wallet, "ada@example.com"},
	} {
		cc := cfg
		if c.change != nil {
			c.change(&cc)
		}
		if removed, err := UnbindEmail(context.Background(), cc, c.wallet, c.address); err == nil || removed != "" {
			t.Errorf("%s: %q, %v; want refused", name, removed, err)
		}
	}
}
