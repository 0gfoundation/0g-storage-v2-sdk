package register

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account/accountfake"
)

// Routes BindEmail calls, as the fake counts them.
const (
	linkStartRoute = "POST /v1/me/logins/email/start"
	linkRoute      = "POST /v1/me/logins"
)

// bindWorld is a fake whose clock stands at 2027-01-15T08:00Z, settable, a
// wallet with its user made, that user's id, and a Config for a wallet
// sign-in at the fake on the same clock.
type bindWorld struct {
	f      *accountfake.Fake
	clock  *atomic.Int64
	wallet *ecdsa.PrivateKey
	user   string
	cfg    Config
}

func newBindWorld(t *testing.T) bindWorld {
	t.Helper()
	clock := new(atomic.Int64)
	clock.Store(time.Date(2027, 1, 15, 8, 0, 0, 0, time.UTC).Unix())
	now := func() time.Time { return time.Unix(clock.Load(), 0) }
	fc := accountfake.DefaultConfig()
	fc.Now = now
	f, url := serveFakeWith(t, fc)
	wallet := newKey(t)
	user, _, _ := f.User(crypto.PubkeyToAddress(wallet.PublicKey).Hex())
	return bindWorld{f: f, clock: clock, wallet: wallet, user: user,
		cfg: Config{AccountService: url, Console: "https://console.example", ChainID: 16602, Now: now}}
}

// bind is BindEmail of address in w, the code answered by code, and its
// error alone.
func (w bindWorld) bind(address string, code func(context.Context) (string, error)) error {
	_, err := BindEmail(context.Background(), w.cfg, w.wallet, address, code)
	return err
}

func TestBindEmail(t *testing.T) {
	w := newBindWorld(t)
	asked := 0
	code := func(ctx context.Context) (string, error) {
		asked++
		return codeFrom(w.f, "ada@example.com")(ctx)
	}
	bound, err := BindEmail(context.Background(), w.cfg, w.wallet, " Ada@Example.COM ", code)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Bound{Address: "ada@example.com", User: w.user}); bound != want {
		t.Errorf("bound %+v, want %+v: the address as the service stores it, the wallet's user, not new", bound, want)
	}
	if asked != 1 {
		t.Errorf("the code was asked for %d times, want once", asked)
	}
	if u, _, _ := w.f.User("ada@example.com"); u != w.user {
		t.Errorf("the address signs in to %s, want the wallet's user %s", u, w.user)
	}
	// The user holds it already: bound again, as the service answers it.
	if err := w.bind("ada@example.com", codeFrom(w.f, "ada@example.com")); err != nil {
		t.Errorf("the address again: %v, want it bound", err)
	}
	for route, want := range map[string]int{"POST /v1/auth/wallet/verify": 2, linkStartRoute: 2, linkRoute: 2} {
		if n := w.f.Calls(route); n != want {
			t.Errorf("%s called %d times, want %d", route, n, want)
		}
	}
}

func TestBindEmailRefusals(t *testing.T) {
	wrong := func(f *accountfake.Fake, address string) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			c, err := codeFrom(f, address)(ctx)
			if err != nil {
				return "", err
			}
			d := (c[len(c)-1]-'0'+1)%10 + '0'
			return c[:len(c)-1] + string(rune(d)), nil
		}
	}
	// after is code, once the clock has moved secs on.
	after := func(w bindWorld, secs int64, address string) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			c, err := codeFrom(w.f, address)(ctx)
			w.clock.Add(secs)
			return c, err
		}
	}
	for _, c := range []struct {
		name         string
		setup        func(w bindWorld) func(context.Context) (string, error)
		status       int
		code         string
		starts, link int // the calls each route takes
	}{
		{"a wrong code", func(w bindWorld) func(context.Context) (string, error) { return wrong(w.f, "ada@example.com") },
			http.StatusUnauthorized, "bad_code", 1, 1},
		{"an expired code", func(w bindWorld) func(context.Context) (string, error) { return after(w, 601, "ada@example.com") },
			http.StatusUnauthorized, "bad_code", 1, 1},
		{"an address another user holds", func(w bindWorld) func(context.Context) (string, error) {
			w.f.User("ada@example.com")
			return codeFrom(w.f, "ada@example.com")
		}, http.StatusConflict, "login_taken", 1, 1},
		{"too many codes to the address", func(w bindWorld) func(context.Context) (string, error) {
			w.f.Fail(linkStartRoute, http.StatusTooManyRequests, "rate_limited", 1)
			return codeFrom(w.f, "ada@example.com")
		}, http.StatusTooManyRequests, "rate_limited", 1, 0},
		{"the code could not be sent", func(w bindWorld) func(context.Context) (string, error) {
			w.f.Fail(linkStartRoute, http.StatusServiceUnavailable, "send_failed", 1)
			return codeFrom(w.f, "ada@example.com")
		}, http.StatusServiceUnavailable, "send_failed", 1, 0},
		{"too many wrong codes", func(w bindWorld) func(context.Context) (string, error) {
			w.f.Fail(linkRoute, http.StatusTooManyRequests, "locked_out", 1)
			return codeFrom(w.f, "ada@example.com")
		}, http.StatusTooManyRequests, "locked_out", 1, 1},
		{"the session ended while the code was typed", func(w bindWorld) func(context.Context) (string, error) {
			return after(w, accountfake.DefaultConfig().SessionTTLSecs, "ada@example.com")
		}, http.StatusUnauthorized, "invalid_session", 1, 0},
	} {
		w := newBindWorld(t)
		err := w.bind("ada@example.com", c.setup(w))
		if !isCode(err, c.status, c.code) {
			t.Errorf("%s: %v, want %d %s", c.name, err, c.status, c.code)
		}
		if n := w.f.Calls(linkStartRoute); n != c.starts {
			t.Errorf("%s: the code was asked to be mailed %d times, want %d", c.name, n, c.starts)
		}
		if n := w.f.Calls(linkRoute); n != c.link {
			t.Errorf("%s: the link was called %d times, want %d", c.name, n, c.link)
		}
		if c.code != "login_taken" {
			if u, _, _ := w.f.User("ada@example.com"); u == w.user {
				t.Errorf("%s: the address is bound to the wallet's user", c.name)
			}
		}
	}
}

// A key that never signed in is made a user of its own by the sign-in, a
// storage key passed for the wallet among them: BindEmail binds the address
// to that user all the same and says it is new, so the caller can tell the
// user to unbind it and bind it with the wallet meant.
func TestBindEmailBindsToTheUserAWalletMakes(t *testing.T) {
	w := newBindWorld(t)
	w.wallet = newKey(t)
	bound, err := BindEmail(context.Background(), w.cfg, w.wallet, "ada@example.com", codeFrom(w.f, "ada@example.com"))
	stray, _, _ := w.f.User(crypto.PubkeyToAddress(w.wallet.PublicKey).Hex())
	if err != nil || bound != (Bound{Address: "ada@example.com", User: stray, NewUser: true}) {
		t.Errorf("a wallet that never signed in: %+v, %v; want the address bound to its new user %s, said to be new", bound, err, stray)
	}
	if u, _, _ := w.f.User("ada@example.com"); u != stray || u == w.user {
		t.Errorf("the address signs in to %s, want the new user %s", u, stray)
	}
}

func TestBindEmailWithoutACode(t *testing.T) {
	w := newBindWorld(t)
	gone := errors.New("stdin is gone")
	err := w.bind("ada@example.com", func(context.Context) (string, error) { return "", gone })
	if !errors.Is(err, gone) || !strings.Contains(err.Error(), "the mailed code") {
		t.Errorf("a code that cannot be read: %v, want it, as the mailed code's", err)
	}
	if n := w.f.Calls(linkRoute); n != 0 {
		t.Errorf("the link was called %d times without a code, want none", n)
	}
}

func TestBindEmailRefusesWhatItCannotActOn(t *testing.T) {
	cfg := Config{AccountService: "https://accounts.example", Console: "https://console.example", ChainID: 16602,
		HTTP: &http.Client{Transport: refuseAll{t}}}
	code := func(context.Context) (string, error) { return "123456", nil }
	wallet := newKey(t)
	for name, c := range map[string]struct {
		change  func(*Config)
		wallet  *ecdsa.PrivateKey
		address string
		code    func(context.Context) (string, error)
	}{
		"no wallet":               {nil, nil, "ada@example.com", code},
		"no address":              {nil, wallet, "", code},
		"a blank address":         {nil, wallet, "  ", code},
		"no way to ask the code":  {nil, wallet, "ada@example.com", nil},
		"no chain ID":             {func(c *Config) { c.ChainID = 0 }, wallet, "ada@example.com", code},
		"no console":              {func(c *Config) { c.Console = "" }, wallet, "ada@example.com", code},
		"a console's host alone":  {func(c *Config) { c.Console = "console.example" }, wallet, "ada@example.com", code},
		"a plain-HTTP service":    {func(c *Config) { c.AccountService = "http://accounts.example" }, wallet, "ada@example.com", code},
		"a service with its path": {func(c *Config) { c.AccountService = "https://accounts.example/v1" }, wallet, "ada@example.com", code},
	} {
		cc := cfg
		if c.change != nil {
			c.change(&cc)
		}
		if _, err := BindEmail(context.Background(), cc, c.wallet, c.address, c.code); err == nil {
			t.Errorf("%s: bound", name)
		}
	}
}
