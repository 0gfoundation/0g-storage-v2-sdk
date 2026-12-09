package accountfake

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// newKey is a fresh key.
func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// addr is key's address.
func addr(key *ecdsa.PrivateKey) common.Address { return crypto.PubkeyToAddress(key.PublicKey) }

// signed is a call of method on uri with body, signed by key at at as the
// client signs it.
func signed(t *testing.T, key *ecdsa.PrivateKey, method, uri, body string, at time.Time) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, uri, strings.NewReader(body))
	if err := account.SignRequest(r, key, []byte(body), at); err != nil {
		t.Fatal(err)
	}
	return r
}

// errCode is the code of rec's error answer; "" for an answer that is not
// the service's error.
func errCode(rec *httptest.ResponseRecorder) string {
	var answer struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &answer) != nil {
		return ""
	}
	return answer.Error.Code
}

// fakeWithLayoutKey is a fake of DefaultConfig whose one key is the
// layout's, holding lookup, and that key.
func fakeWithLayoutKey(t *testing.T) (*Fake, *ecdsa.PrivateKey) {
	t.Helper()
	layout := newKey(t)
	cfg := DefaultConfig()
	cfg.Keys = []ProductKey{{Name: "layout", Address: addr(layout), Scopes: []string{account.ScopeLookup}}}
	return New(cfg), layout
}

// A call is allowed by the scopes of the key that signed it, as the
// service's TestProductAuth and TestProductAuthByKey have it: the layout's
// key (lookup) may not report usage, though billing's (lookup, usage) may,
// and it reads the feed (lookup or sessions); a key holding usage alone
// looks up no key, principal or account. A stranger, a timestamp more than
// 300 s off the fake's clock either way, or no signature is 401. A call is
// not recorded as used, so the same signed call passes twice. A call let
// through reaches its route, answered neither 401, 403 nor 404.
func TestFakeAuthenticatesProductKeys(t *testing.T) {
	layout, billing, meter, stranger := newKey(t), newKey(t), newKey(t), newKey(t)
	cfg := DefaultConfig()
	cfg.Keys = []ProductKey{
		{Name: "layout", Address: addr(layout), Scopes: []string{account.ScopeLookup}},
		{Name: "billing", Address: addr(billing), Scopes: []string{account.ScopeLookup, account.ScopeUsage}},
		{Name: "meter", Address: addr(meter), Scopes: []string{account.ScopeUsage}},
	}
	cfg.Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	f := New(cfg)
	now, skew := f.now(), 300*time.Second
	const usage, verdicts = `{"items":[]}`, `{"entries":[]}`
	verdictsBy := func(key *ecdsa.PrivateKey, at time.Time) *http.Request {
		return signed(t, key, http.MethodPost, "/v1/verdicts", verdicts, at)
	}
	unsigned := httptest.NewRequest(http.MethodPost, "/v1/verdicts", strings.NewReader(verdicts))
	for _, tc := range []struct {
		name   string
		r      *http.Request
		status int // 0: let through
		code   string
	}{
		{"usage by the layout's key", signed(t, layout, http.MethodPost, "/v1/usage", usage, now), http.StatusForbidden, "missing_scope"},
		{"usage by billing's key", signed(t, billing, http.MethodPost, "/v1/usage", usage, now), 0, ""},
		{"the same usage call again", signed(t, billing, http.MethodPost, "/v1/usage", usage, now), 0, ""},
		{"the feed by the layout's key", signed(t, layout, http.MethodGet, "/v1/feed?after=0&wait_ms=0", "", now), 0, ""},
		{"verdicts by a stranger", verdictsBy(stranger, now), http.StatusUnauthorized, "invalid_credential"},
		{"verdicts signed 301 s before the clock", verdictsBy(layout, now.Add(-skew-time.Second)), http.StatusUnauthorized, "invalid_credential"},
		{"verdicts signed 301 s after the clock", verdictsBy(layout, now.Add(skew+time.Second)), http.StatusUnauthorized, "invalid_credential"},
		{"verdicts signed 300 s before the clock", verdictsBy(layout, now.Add(-skew)), 0, ""},
		{"verdicts signed 300 s after the clock", verdictsBy(layout, now.Add(skew)), 0, ""},
		{"verdicts unsigned", unsigned, http.StatusUnauthorized, "unauthenticated"},
		{"a key lookup by a usage-only key", signed(t, meter, http.MethodGet, "/v1/keys/"+strings.ToLower(addr(layout).Hex()), "", now),
			http.StatusForbidden, "missing_scope"},
		{"a principal lookup by a usage-only key", signed(t, meter, http.MethodPost, "/v1/principals:lookup", `{"ids":[]}`, now),
			http.StatusForbidden, "missing_scope"},
		{"an account lookup by a usage-only key", signed(t, meter, http.MethodPost, "/v1/accounts:lookup", `{"ids":[]}`, now),
			http.StatusForbidden, "missing_scope"},
	} {
		rec := httptest.NewRecorder()
		f.ServeHTTP(rec, tc.r)
		switch {
		case tc.status == 0 && (rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden || rec.Code == http.StatusNotFound):
			t.Errorf("%s: %d %s, want it let through", tc.name, rec.Code, rec.Body)
		case tc.status != 0 && (rec.Code != tc.status || errCode(rec) != tc.code):
			t.Errorf("%s: %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
}

// Bodies are decoded as the service's httpapi.DecodeJSON decodes them: a
// field the route's body lacks, or a second value after it, is 400
// invalid_json; a body past body_limit_bytes (1 MiB) is 413 body_too_large,
// though it is one value. A path the service does not route is 404, whoever
// asks.
func TestFakeDecodesStrictly(t *testing.T) {
	f, layout := fakeWithLayoutKey(t)
	verdicts := func(body string) *http.Request {
		return signed(t, layout, http.MethodPost, "/v1/verdicts", body, f.now())
	}
	for _, tc := range []struct {
		name   string
		r      *http.Request
		status int
		code   string
	}{
		{"an extra field", verdicts(`{"entries":[],"extra":1}`), http.StatusBadRequest, "invalid_json"},
		{"a second value", verdicts(`{"entries":[]} {}`), http.StatusBadRequest, "invalid_json"},
		{"1 MiB of spaces inside", verdicts(`{"entries":[` + strings.Repeat(" ", 1<<20) + `]}`), http.StatusRequestEntityTooLarge, "body_too_large"},
		{"an unknown route", httptest.NewRequest(http.MethodGet, "/v1/nope", nil), http.StatusNotFound, "not_found"},
	} {
		rec := httptest.NewRecorder()
		f.ServeHTTP(rec, tc.r)
		if rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("%s: %d %.200s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
}

// A route reached without authenticate, which hands it the key that signed
// the call, is a wiring mistake: signer panics, rather than answer a key of
// no scope that would make the feed leave events out without a word.
func TestFakeSignerPanicsWithoutAuthenticate(t *testing.T) {
	if !panics(func() { signer(httptest.NewRequest(http.MethodGet, "/v1/feed", nil)) }) {
		t.Error("signer of a call authenticate never saw: no panic")
	}
}
