package accountfake

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// fakeWithLayoutKeyCfg is fakeWithLayoutKey, its config changed by change
// before the fake is made.
func fakeWithLayoutKeyCfg(t *testing.T, change func(*Config)) (*Fake, *ecdsa.PrivateKey) {
	t.Helper()
	layout := newKey(t)
	cfg := DefaultConfig()
	cfg.Keys = []ProductKey{{Name: "layout", Address: addr(layout), Scopes: []string{account.ScopeLookup}}}
	change(&cfg)
	return New(cfg), layout
}

// A login is one user's, made with its personal account, of which it is the
// owner: an email login binds that account, a wallet's does not. A login is
// found again whatever its case and the spaces around it; one that is
// neither an email address nor a wallet's panics.
func TestFakeUserIsALoginsPersonalAccount(t *testing.T) {
	f, layout := fakeWithLayoutKey(t)
	wallet := addr(newKey(t)).Hex()
	for _, tc := range []struct {
		login, again string
		bound        bool
	}{
		{"ada@example.com", " Ada@Example.COM ", true},
		{wallet, strings.ToLower(wallet), false},
	} {
		user, acct, principal := f.User(tc.login)
		if u, a, p := f.User(tc.again); u != user || a != acct || p != principal {
			t.Errorf("User(%q) = %s %s %s, want User(%q)'s %s %s %s", tc.again, u, a, p, tc.login, user, acct, principal)
		}
		var accounts accountsAnswer
		if status := call(t, f, layout, http.MethodPost, "/v1/accounts:lookup", idsBody(acct), &accounts); status != http.StatusOK ||
			len(accounts.Accounts) != 1 {
			t.Fatalf("%s: the account lookup: %d %+v", tc.login, status, accounts)
		}
		if got := accounts.Accounts[0].Account; got.Kind != "personal" || got.Status != "active" || got.EmailBound != tc.bound {
			t.Errorf("%s: the account is %+v, want an active personal one, email_bound %v", tc.login, got, tc.bound)
		}
		var principals principalsAnswer
		if status := call(t, f, layout, http.MethodPost, "/v1/principals:lookup", idsBody(principal), &principals); status != http.StatusOK ||
			len(principals.Principals) != 1 {
			t.Fatalf("%s: the principal lookup: %d %+v", tc.login, status, principals)
		}
		want := account.Principal{ID: principal, Kind: "member", UserID: user, Role: "owner", Status: "active"}
		if got := principals.Principals[0]; got.Principal != want || got.Account.ID != acct {
			t.Errorf("%s: the principal is %+v of %s, want %+v of %s", tc.login, got.Principal, got.Account.ID, want, acct)
		}
	}
	for _, bad := range []string{"not an address", "ada@", "a@b@c", "0x1234"} {
		if !panics(func() { f.User(bad) }) {
			t.Errorf("User(%q): no panic", bad)
		}
	}
}

// A session is 32 random bytes in base64url, of its user, good for
// SessionTTLSecs from the fake's clock.
func TestFakeIssuesSessions(t *testing.T) {
	f, _ := fakeWithLayoutKeyCfg(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(1_800_000_000, 0) } })
	user, _, _ := f.User("ada@example.com")
	f.mu.Lock()
	token, s := f.issueSession(user)
	other, _ := f.issueSession(user)
	kept := f.sessions[token]
	f.mu.Unlock()
	if len(token) != 43 || strings.Trim(token, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" || other == token {
		t.Errorf("tokens %q and %q: want two of 43 base64url characters", token, other)
	}
	if want := (sessionRow{user: user, expiresAt: 1_800_604_800}); s != want || kept != want {
		t.Errorf("session %+v, kept %+v; want %+v", s, kept, want)
	}
}

// post is the fake's answer to an unsigned POST of body to uri.
func post(t *testing.T, f *Fake, uri, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, uri, strings.NewReader(body)))
	return rec
}

// postInto is the status of the fake's answer to an unsigned POST of body to
// uri; a 200's body is decoded into out as the client decodes it, with no
// field out lacks.
func postInto(t *testing.T, f *Fake, uri, body string, out any) int {
	t.Helper()
	rec := post(t, f, uri, body)
	if rec.Code == http.StatusOK {
		dec := json.NewDecoder(rec.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(out); err != nil {
			t.Fatalf("POST %s: decode %s: %v", uri, rec.Body, err)
		}
	}
	return rec.Code
}

// signedIn mirrors a sign-in's answer.
type signedIn struct {
	Session    string `json:"session"`
	ExpiresAt  int64  `json:"expires_at"`
	UserID     string `json:"user_id"`
	Created    bool   `json:"created"`
	EmailBound bool   `json:"email_bound"`
}

// verifyBody is an email verify's body.
func verifyBody(address, code string) string {
	b, _ := json.Marshal(map[string]string{"address": address, "code": code})
	return string(b)
}

// otherCode is code with its last digit changed.
func otherCode(code string) string {
	d := (code[len(code)-1]-'0'+1)%10 + '0'
	return code[:len(code)-1] + string(rune(d))
}

// An email sign-in mails a six-digit code, good once and for CodeTTLSecs:
// a wrong one is refused and the code stays; the right one signs in,
// making the user and its email-bound personal account, with a session
// good for SessionTTLSecs, and is then used up. A code verified 601 s on is
// refused; a later sign-in finds the user made. An address with no "@" is
// 400 bad_login, a field the body may not have 400 invalid_json, a body past
// BodyLimitBytes 413 body_too_large; the routes take no signature, and a
// failure asked of one answers.
func TestFakeEmailSignIn(t *testing.T) {
	clock := new(atomic.Int64)
	clock.Store(1_800_000_000)
	f, layout := fakeWithLayoutKeyCfg(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(clock.Load(), 0) } })
	const start, verify = "/v1/auth/email/start", "/v1/auth/email/verify"
	if rec := post(t, f, start, `{"address":"ada@example.com"}`); rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("start: %d %s, want 202 and no body", rec.Code, rec.Body)
	}
	code, ok := f.EmailCode("ada@example.com")
	if _, err := strconv.Atoi(code); !ok || len(code) != 6 || err != nil {
		t.Fatalf("EmailCode = %q, %v; want six digits", code, ok)
	}
	if rec := post(t, f, verify, verifyBody("ada@example.com", otherCode(code))); rec.Code != http.StatusUnauthorized ||
		errCode(rec) != "bad_code" {
		t.Errorf("verify with another code: %d %s, want 401 bad_code", rec.Code, rec.Body)
	}
	var in signedIn
	if status := postInto(t, f, verify, verifyBody("ada@example.com", code), &in); status != http.StatusOK {
		t.Fatalf("verify: %d", status)
	}
	if in.Session == "" || !in.Created || !in.EmailBound || in.ExpiresAt != 1_800_604_800 {
		t.Errorf("verify: %+v; want a session, created and email_bound, expiring at 1800604800", in)
	}
	if again, ok := f.EmailCode("ada@example.com"); ok {
		t.Errorf("after the sign-in, EmailCode = %q; want none", again)
	}
	user, acct, _ := f.User("ada@example.com")
	if user != in.UserID {
		t.Errorf("User = %s, want the signed-in %s", user, in.UserID)
	}
	var accounts accountsAnswer
	if status := call(t, f, layout, http.MethodPost, "/v1/accounts:lookup", idsBody(acct), &accounts); status != http.StatusOK ||
		len(accounts.Accounts) != 1 || !accounts.Accounts[0].Account.EmailBound {
		t.Errorf("the lookup of the personal account: %d %+v; want it email_bound", status, accounts)
	}
	post(t, f, start, `{"address":"ada@example.com"}`)
	code, _ = f.EmailCode("ada@example.com")
	clock.Add(601)
	if again, ok := f.EmailCode("ada@example.com"); ok {
		t.Errorf("601 s on, EmailCode = %q; want none", again)
	}
	if rec := post(t, f, verify, verifyBody("ada@example.com", code)); rec.Code != http.StatusUnauthorized || errCode(rec) != "bad_code" {
		t.Errorf("verify 601 s on: %d %s, want 401 bad_code", rec.Code, rec.Body)
	}
	post(t, f, start, `{"address":" Ada@Example.com"}`)
	code, _ = f.EmailCode("ada@example.com")
	var again signedIn
	if status := postInto(t, f, verify, verifyBody("ada@example.com", code), &again); status != http.StatusOK ||
		again.Created || again.UserID != user || again.Session == in.Session {
		t.Errorf("a second sign-in: %d %+v; want ada's user, not created, a new session", status, again)
	}
	for _, tc := range []struct {
		name, uri, body string
		status          int
		code            string
	}{
		{"start not an address", start, `{"address":"not an address"}`, http.StatusBadRequest, "bad_login"},
		{"start with an extra field", start, `{"address":"ada@example.com","x":1}`, http.StatusBadRequest, "invalid_json"},
		{"start past the body limit", start, `{"address":"ada@example.com"` + strings.Repeat(" ", 1<<20) + `}`,
			http.StatusRequestEntityTooLarge, "body_too_large"},
	} {
		if rec := post(t, f, tc.uri, tc.body); rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("%s: %d %.200s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	calls := f.Calls("POST " + start)
	f.Fail("POST "+start, http.StatusServiceUnavailable, "send_failed", 1)
	if rec := post(t, f, start, `{"address":"ada@example.com"}`); rec.Code != http.StatusServiceUnavailable || errCode(rec) != "send_failed" {
		t.Errorf("start with a failure asked: %d %s, want 503 send_failed", rec.Code, rec.Body)
	}
	if got := f.Calls("POST " + start); got != calls+1 {
		t.Errorf("Calls = %d, want %d", got, calls+1)
	}
}

// walletBody is a wallet verify's body.
func walletBody(message, signature string) string {
	b, _ := json.Marshal(map[string]string{"message": message, "signature": signature})
	return string(b)
}

// walletNonce is a nonce the fake issues for a sign-in message.
func walletNonce(t *testing.T, f *Fake) string {
	t.Helper()
	var got struct {
		Nonce string `json:"nonce"`
	}
	if status := postInto(t, f, "/v1/auth/wallet/nonce", "", &got); status != http.StatusOK {
		t.Fatalf("wallet nonce: %d", status)
	}
	return got.Nonce
}

// walletWorld is a fake whose clock stands at 2027-01-15T08:00Z, settable,
// and a wallet's key.
func walletWorld(t *testing.T) (*Fake, *atomic.Int64, *ecdsa.PrivateKey) {
	t.Helper()
	clock := new(atomic.Int64)
	clock.Store(time.Date(2027, 1, 15, 8, 0, 0, 0, time.UTC).Unix())
	f, _ := fakeWithLayoutKeyCfg(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(clock.Load(), 0) } })
	return f, clock, newKey(t)
}

// A wallet signs in with a nonce the fake issued, 32 lowercase hex digits,
// and the sign-in message naming SignInDomain, signed: its user is made with
// a personal account its email does not bind. The nonce is used up, so the
// same message and signature again are refused.
func TestFakeWalletSignIn(t *testing.T) {
	f, clock, wallet := walletWorld(t)
	nonce := walletNonce(t, f)
	if len(nonce) != 32 || strings.Trim(nonce, "0123456789abcdef") != "" {
		t.Errorf("nonce %q: want 32 lowercase hex digits", nonce)
	}
	msg := account.SignInMessage("console.example", addr(wallet), "https://console.example", 16602, nonce, time.Unix(clock.Load(), 0))
	sig, err := account.Sign(wallet, msg)
	if err != nil {
		t.Fatal(err)
	}
	var in signedIn
	if status := postInto(t, f, "/v1/auth/wallet/verify", walletBody(msg, sig), &in); status != http.StatusOK {
		t.Fatalf("verify: %d", status)
	}
	if in.Session == "" || !in.Created || in.EmailBound || in.ExpiresAt != clock.Load()+604_800 {
		t.Errorf("verify: %+v; want a session for a week, created, not email_bound", in)
	}
	if user, _, _ := f.User(addr(wallet).Hex()); user != in.UserID {
		t.Errorf("User = %s, want the signed-in %s", user, in.UserID)
	}
	if rec := post(t, f, "/v1/auth/wallet/verify", walletBody(msg, sig)); rec.Code != http.StatusUnauthorized ||
		errCode(rec) != "signin_refused" {
		t.Errorf("the same message again: %d %s, want 401 signin_refused", rec.Code, rec.Body)
	}
}

// The sign-in message is read as strictly as the service reads it
// (internal/auth/wallet's message_test.go and flow_test.go at 49551b2f),
// each case with a fresh nonce: not EIP-4361's exact form is 400
// malformed_message; another domain, an Issued At past the skew, another
// signer, or a nonce never issued or expired is 401 signin_refused.
func TestFakeWalletSignInIsStrict(t *testing.T) {
	f, clock, wallet := walletWorld(t)
	other := newKey(t)
	type sign struct {
		domain, uri string
		ahead       int64 // the Issued At past the fake's clock, in seconds
		nonce       string
		edit        func(string) string
		by          *ecdsa.PrivateKey
		old         int64 // how long ago the nonce was issued, in seconds
	}
	good := sign{domain: "console.example", uri: "https://console.example", edit: func(m string) string { return m }}
	with := func(change func(*sign)) sign { s := good; change(&s); return s }
	for _, tc := range []struct {
		name   string
		s      sign
		status int
		code   string
	}{
		{"the address lowercased", with(func(s *sign) {
			s.edit = func(m string) string {
				return strings.Replace(m, addr(wallet).Hex(), strings.ToLower(addr(wallet).Hex()), 1)
			}
		}), http.StatusBadRequest, "malformed_message"},
		{"a trailing newline", with(func(s *sign) { s.edit = func(m string) string { return m + "\n" } }), http.StatusBadRequest, "malformed_message"},
		{"Version 2", with(func(s *sign) {
			s.edit = func(m string) string { return strings.Replace(m, "Version: 1", "Version: 2", 1) }
		}), http.StatusBadRequest, "malformed_message"},
		{"no blank line before URI", with(func(s *sign) {
			s.edit = func(m string) string { return strings.Replace(m, "\n\nURI: ", "\nURI: ", 1) }
		}), http.StatusBadRequest, "malformed_message"},
		{"a scheme before the domain", with(func(s *sign) { s.edit = func(m string) string { return "https://" + m } }), http.StatusOK, ""},
		{"a port on the domain", with(func(s *sign) { s.domain, s.uri = "console.example:8443", "https://console.example:8443" }),
			http.StatusUnauthorized, "signin_refused"},
		{"another domain", with(func(s *sign) { s.domain, s.uri = "evil.example", "https://evil.example" }),
			http.StatusUnauthorized, "signin_refused"},
		{"issued 60 s ahead", with(func(s *sign) { s.ahead = 60 }), http.StatusOK, ""},
		{"issued 61 s ahead", with(func(s *sign) { s.ahead = 61 }), http.StatusUnauthorized, "signin_refused"},
		{"signed by another key", with(func(s *sign) { s.by = other }), http.StatusUnauthorized, "signin_refused"},
		{"a nonce never issued", with(func(s *sign) { s.nonce = "0123456789abcdef0123456789abcdef" }),
			http.StatusUnauthorized, "signin_refused"},
		{"a nonce 301 s old", with(func(s *sign) { s.old = 301 }), http.StatusUnauthorized, "signin_refused"},
	} {
		nonce := walletNonce(t, f)
		clock.Add(tc.s.old)
		if tc.s.nonce != "" {
			nonce = tc.s.nonce
		}
		msg := tc.s.edit(account.SignInMessage(tc.s.domain, addr(wallet), tc.s.uri, 16602, nonce,
			time.Unix(clock.Load()+tc.s.ahead, 0)))
		by := wallet
		if tc.s.by != nil {
			by = tc.s.by
		}
		sig, err := account.Sign(by, msg)
		if err != nil {
			t.Fatal(err)
		}
		if rec := post(t, f, "/v1/auth/wallet/verify", walletBody(msg, sig)); rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("%s: %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
}
