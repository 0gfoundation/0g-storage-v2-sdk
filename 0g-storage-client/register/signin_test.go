package register

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account/accountfake"
)

// codeFrom answers, when asked, the code f last mailed to address.
func codeFrom(f *accountfake.Fake, address string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		code, ok := f.EmailCode(address)
		if !ok {
			return "", errors.New("no code was mailed to " + address)
		}
		return code, nil
	}
}

// serveFakeWith is an accountfake of cfg behind an HTTP server, and its URL.
func serveFakeWith(t *testing.T, cfg accountfake.Config) (*accountfake.Fake, string) {
	t.Helper()
	f := accountfake.New(cfg)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL
}

func TestKeyByEmail(t *testing.T) {
	f, url := serveFake(t)
	_, acct, pp := f.User("ada@example.com")
	asked := 0
	code := func(ctx context.Context) (string, error) {
		asked++
		return codeFrom(f, "ada@example.com")(ctx)
	}
	key := newKey(t)
	got, err := Key(context.Background(), Config{AccountService: url}, SignIn{Email: "ada@example.com", Code: code}, key)
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Errorf("the code was asked for %d times, want once", asked)
	}
	if want := crypto.PubkeyToAddress(key.PublicKey).Hex(); got.AccountID != acct || got.PrincipalID != pp || got.Address != want {
		t.Errorf("registered %+v, want %s's key at %s in %s", got, pp, want, acct)
	}
	wrong := func(ctx context.Context) (string, error) {
		// 000000, unless the fake happened to mail exactly that code.
		if c, _ := codeFrom(f, "ada@example.com")(ctx); c == "000000" {
			return "000001", nil
		}
		return "000000", nil
	}
	_, err = Key(context.Background(), Config{AccountService: url}, SignIn{Email: "ada@example.com", Code: wrong}, newKey(t))
	if !isCode(err, http.StatusUnauthorized, "bad_code") {
		t.Errorf("a wrong code: %v, want 401 bad_code", err)
	}
}

func TestKeyByWallet(t *testing.T) {
	clock := func() time.Time { return time.Date(2027, 1, 15, 8, 0, 0, 0, time.UTC) }
	fc := accountfake.DefaultConfig()
	fc.Now = clock
	f, url := serveFakeWith(t, fc)
	wallet := newKey(t)
	_, acct, pp := f.User(crypto.PubkeyToAddress(wallet.PublicKey).Hex())
	cfg := Config{AccountService: url, Console: "https://console.example", ChainID: 16602, Now: clock}
	key := newKey(t)
	got, err := Key(context.Background(), cfg, SignIn{Wallet: wallet}, key)
	if err != nil {
		t.Fatal(err)
	}
	if want := crypto.PubkeyToAddress(key.PublicKey).Hex(); got.AccountID != acct || got.PrincipalID != pp || got.Address != want {
		t.Errorf("registered %+v, want %s's key at %s in %s, not the wallet's address", got, pp, want, acct)
	}
	cfg.Console = "https://console.example:8443"
	_, err = Key(context.Background(), cfg, SignIn{Wallet: wallet}, newKey(t))
	if !isCode(err, http.StatusUnauthorized, "signin_refused") {
		t.Errorf("another console: %v, want 401 signin_refused", err)
	}
}

func TestKeyPicksTheAccount(t *testing.T) {
	f, url := serveFake(t)
	user, personal, pp := f.User("ada@example.com")
	org := f.Account("org")
	op := f.Member(org, user, "admin")
	svc := f.Principal(org, "service", "")
	books := f.Account("org")
	f.Member(books, user, "billing")
	elsewhere := f.Account("org")
	in := SignIn{Email: "ada@example.com", Code: codeFrom(f, "ada@example.com")}
	for _, c := range []struct {
		name               string
		account, principal string
		wantAcct, wantPrin string
	}{
		{"no account", "", "", personal, pp},
		{"the org", org, "", org, op},
		{"the org as its service", org, svc, org, svc},
	} {
		got, err := Key(context.Background(), Config{AccountService: url, Account: c.account, Principal: c.principal}, in, newKey(t))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
		} else if got.AccountID != c.wantAcct || got.PrincipalID != c.wantPrin {
			t.Errorf("%s: registered in %s as %s, want %s as %s", c.name, got.AccountID, got.PrincipalID, c.wantAcct, c.wantPrin)
		}
	}
	nonces := f.Calls(string(nonceRoute))
	for _, c := range []struct {
		name    string
		account string
		want    error
	}{
		{"an org she is not in", elsewhere, ErrNoSuchAccount},
		{"an org she manages billing of", books, ErrBillingRole},
	} {
		_, err := Key(context.Background(), Config{AccountService: url, Account: c.account}, in, newKey(t))
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		} else if mine := personal + " (personal, owner)"; !strings.Contains(err.Error(), mine) {
			t.Errorf("%s: %v does not name %s", c.name, err, mine)
		}
	}
	if n := f.Calls(string(nonceRoute)) - nonces; n != 0 {
		t.Errorf("%d nonces asked for after a refused pick, want none", n)
	}
}

// Key says when its account has no email login to be warned by: the
// signed-in user's own account, that user holding none. Of an org, whose
// owners may hold one, and of a management key, which signs nobody in, it
// says nothing.
func TestKeySaysWhenItsAccountHasNoEmail(t *testing.T) {
	f, url := serveFake(t)
	wallet := newKey(t)
	user, _, _ := f.User(crypto.PubkeyToAddress(wallet.PublicKey).Hex())
	org := f.Account("org")
	op := f.Member(org, user, "admin")
	cfg := Config{AccountService: url, Console: "https://console.example", ChainID: 16602}
	for _, c := range []struct {
		name               string
		account, principal string
		in                 SignIn
		want               bool
	}{
		{"a wallet, its user's own account", "", "", SignIn{Wallet: wallet}, true},
		{"a wallet, an org", org, "", SignIn{Wallet: wallet}, false},
		{"an email", "", "", SignIn{Email: "ada@example.com", Code: codeFrom(f, "ada@example.com")}, false},
		{"a management key", org, op, SignIn{MgmtKey: f.MgmtKey(op, "keys:create")}, false},
	} {
		cfg.Account, cfg.Principal = c.account, c.principal
		got, err := Key(context.Background(), cfg, c.in, newKey(t))
		if err != nil || got.NoEmail != c.want {
			t.Errorf("%s: %+v, %v; want NoEmail %v", c.name, got, err, c.want)
		}
	}

	cfg.Account, cfg.Principal = "", ""
	if _, err := BindEmail(context.Background(), cfg, wallet, "w@example.com", codeFrom(f, "w@example.com")); err != nil {
		t.Fatal(err)
	}
	if got, err := Key(context.Background(), cfg, SignIn{Wallet: wallet}, newKey(t)); err != nil || got.NoEmail {
		t.Errorf("the wallet once its user bound an email: %+v, %v; want NoEmail false", got, err)
	}
}

func TestKeyRefusesABadWalletSignIn(t *testing.T) {
	cfg := Config{AccountService: "https://accounts.example", Console: "https://console.example", ChainID: 16602,
		HTTP: &http.Client{Transport: refuseAll{t}}}
	for name, change := range map[string]func(*Config){
		"no chain ID":        func(c *Config) { c.ChainID = 0 },
		"a console's host":   func(c *Config) { c.Console = "console.example" },
		"a console's scheme": func(c *Config) { c.Console = "//console.example" },
	} {
		c := cfg
		change(&c)
		if _, err := Key(context.Background(), c, SignIn{Wallet: newKey(t)}, newKey(t)); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
}
