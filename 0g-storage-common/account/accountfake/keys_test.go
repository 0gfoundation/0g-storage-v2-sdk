package accountfake

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// A user joins an account as an active member principal of it, of the role
// given; an unknown account or user, or no role, panics.
func TestFakeMemberJoins(t *testing.T) {
	f, layout := fakeWithLayoutKey(t)
	ada, _, _ := f.User("ada@example.com")
	org := f.Account("org")
	op := f.Member(org, ada, "billing")
	var principals principalsAnswer
	if status := call(t, f, layout, http.MethodPost, "/v1/principals:lookup", idsBody(op), &principals); status != http.StatusOK ||
		len(principals.Principals) != 1 {
		t.Fatalf("the principal lookup: %d %+v", status, principals)
	}
	want := account.Principal{ID: op, Kind: "member", UserID: ada, Role: "billing", Status: "active"}
	if got := principals.Principals[0]; got.Principal != want || got.Account.ID != org {
		t.Errorf("the principal is %+v of %s, want %+v of %s", got.Principal, got.Account.ID, want, org)
	}
	for name, mistake := range map[string]func(){
		"of no account": func() { f.Member("no-such-account", ada, "member") },
		"of no user":    func() { f.Member(org, "no-such-user", "member") },
		"as no role":    func() { f.Member(org, ada, "boss") },
	} {
		if !panics(mistake) {
			t.Errorf("Member %s: no panic", name)
		}
	}
}

// signInByEmail is a new session of the user holding address, signed in by
// the code mailed to it.
func signInByEmail(t *testing.T, f *Fake, address string) string {
	t.Helper()
	post(t, f, "/v1/auth/email/start", `{"address":"`+address+`"}`)
	code, _ := f.EmailCode(address)
	var in signedIn
	if status := postInto(t, f, "/v1/auth/email/verify", verifyBody(address, code), &in); status != http.StatusOK {
		t.Fatalf("sign-in by %s: %d", address, status)
	}
	return in.Session
}

// whoami answers its actor, as %+v prints it.
func whoami(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, "%+v", actorFrom(r)) }

// A call bearing Authorization: Bearer with a live session, the scheme in
// any case, reaches the route as its user; a management key's token
// ("mk-" and 43 base64url characters) as the key, with its principal's
// user. No credential, another scheme or an empty token is 401
// unauthenticated; an unknown token, or a session expired, 401
// invalid_credential. A route reached without bearer panics.
func TestFakeBearerCredentials(t *testing.T) {
	clock := new(atomic.Int64)
	clock.Store(1_800_000_000)
	f, _ := fakeWithLayoutKeyCfg(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(clock.Load(), 0) } })
	ada, _, pp := f.User("ada@example.com")
	session := signInByEmail(t, f, "ada@example.com")
	h := f.bearer(http.HandlerFunc(whoami))
	answer := func(authorization string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	type row struct {
		name, authorization string
		status              int
		code, body          string
	}
	asAda := fmt.Sprintf("%+v", actor{user: ada})
	rows := []row{
		{"no credential", "", http.StatusUnauthorized, "unauthenticated", ""},
		{"another scheme", "Basic " + session, http.StatusUnauthorized, "unauthenticated", ""},
		{"an empty token", "Bearer ", http.StatusUnauthorized, "unauthenticated", ""},
		{"not a session", "Bearer not-a-session", http.StatusUnauthorized, "invalid_credential", ""},
		{"a session", "Bearer " + session, http.StatusOK, "", asAda},
		{"a session, the scheme in lower case", "bearer " + session, http.StatusOK, "", asAda},
	}
	key := f.MgmtKey(pp, "keys:create")
	if len(key) != 46 || !strings.HasPrefix(key, "mk-") ||
		strings.Trim(key[3:], "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		t.Errorf("MgmtKey = %q, want mk- and 43 base64url characters", key)
	}
	f.mu.Lock()
	kept := f.mgmtKeys[key]
	f.mu.Unlock()
	if want := (mgmtKeyRow{id: kept.id, principal: pp, account: kept.account, scopes: []string{"keys:create"}}); len(kept.id) != 36 ||
		!reflect.DeepEqual(kept, want) {
		t.Errorf("the key is kept as %+v, want %+v with an id", kept, want)
	}
	rows = append(rows, row{"a management key", "Bearer " + key, http.StatusOK, "", fmt.Sprintf("%+v", actor{user: ada, key: kept})},
		row{"not a key", "Bearer mk-not-a-key", http.StatusUnauthorized, "invalid_credential", ""})
	for _, tc := range rows {
		rec := answer(tc.authorization)
		if rec.Code != tc.status || tc.code != "" && errCode(rec) != tc.code || tc.body != "" && rec.Body.String() != tc.body {
			t.Errorf("%s: %d %s, want %d %s%s", tc.name, rec.Code, rec.Body, tc.status, tc.code, tc.body)
		}
	}
	clock.Add(604_800)
	if rec := answer("Bearer " + session); rec.Code != http.StatusUnauthorized || errCode(rec) != "invalid_credential" {
		t.Errorf("the session expired: %d %s, want 401 invalid_credential", rec.Code, rec.Body)
	}
	if !panics(func() { whoami(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil)) }) {
		t.Error("a route reached without bearer: no panic")
	}
	if !panics(func() { f.MgmtKey("no-such-principal", "keys:create") }) {
		t.Error("MgmtKey of no principal: no panic")
	}
}

// listedAccount mirrors a row of GET /v1/accounts.
type listedAccount struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Role        string `json:"role"`
	PrincipalID string `json:"principal_id"`
}

// callBearer is the fake's answer to method uri with body, token its
// credential as Authorization: Bearer, none when token is empty.
func callBearer(t *testing.T, f *Fake, method, uri, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, uri, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, req)
	return rec
}

// get is the fake's answer to GET uri with token as bearer.
func get(t *testing.T, f *Fake, uri, token string) *httptest.ResponseRecorder {
	t.Helper()
	return callBearer(t, f, http.MethodGet, uri, token, "")
}

// listAccounts is GET /v1/accounts with token: its answer, and a 200's rows,
// decoded with no field a row lacks.
func listAccounts(t *testing.T, f *Fake, token string) (*httptest.ResponseRecorder, []listedAccount) {
	t.Helper()
	rec := get(t, f, "/v1/accounts", token)
	var out struct {
		Accounts []listedAccount `json:"accounts"`
	}
	if rec.Code == http.StatusOK {
		dec := json.NewDecoder(strings.NewReader(rec.Body.String()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&out); err != nil || out.Accounts == nil {
			t.Fatalf("GET /v1/accounts: decode %s: %v", rec.Body, err)
		}
	}
	return rec, out.Accounts
}

// A session lists its user's accounts, those it holds an active membership
// in, in the order it joined them, each with its status now and the role
// and principal of that membership, and no name. No credential is 401
// unauthenticated, an unknown one 401 invalid_credential. A failure asked of
// the route answers only a call authenticated.
func TestFakeAccountsList(t *testing.T) {
	f, _ := fakeWithLayoutKey(t)
	ada, personal, pp := f.User("ada@example.com")
	org := f.Account("org")
	op := f.Member(org, ada, "billing")
	session := signInByEmail(t, f, "ada@example.com")
	want := []listedAccount{{personal, "personal", "", "active", "owner", pp}, {org, "org", "", "active", "billing", op}}
	if rec, got := listAccounts(t, f, session); rec.Code != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("list: %d %+v, want %+v", rec.Code, got, want)
	}
	for _, tc := range []struct {
		name, token string
		status      int
		code        string
	}{
		{"a management key", f.MgmtKey(pp, "keys:create"), http.StatusForbidden, "session_required"},
		{"no credential", "", http.StatusUnauthorized, "unauthenticated"},
		{"not a session", "not-a-session", http.StatusUnauthorized, "invalid_credential"},
	} {
		if rec, _ := listAccounts(t, f, tc.token); rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("list with %s: %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	f.SetAccountStatus(org, "closing")
	if _, got := listAccounts(t, f, session); len(got) != 2 || got[1].Status != "closing" {
		t.Errorf("with the org closing: %+v, want its row closing", got)
	}
	f.RemovePrincipal(op)
	if _, got := listAccounts(t, f, session); !reflect.DeepEqual(got, want[:1]) {
		t.Errorf("with the org principal removed: %+v, want %+v", got, want[:1])
	}
	calls := f.Calls("GET /v1/accounts")
	f.Fail("GET /v1/accounts", http.StatusServiceUnavailable, "unavailable", 1)
	if rec, _ := listAccounts(t, f, ""); rec.Code != http.StatusUnauthorized || f.Calls("GET /v1/accounts") != calls {
		t.Errorf("with a failure asked, no credential: %d, %d calls; want 401 and %d calls", rec.Code, f.Calls("GET /v1/accounts"), calls)
	}
	if rec, _ := listAccounts(t, f, session); rec.Code != http.StatusServiceUnavailable || errCode(rec) != "unavailable" {
		t.Errorf("with a failure asked: %d %s, want 503 unavailable", rec.Code, rec.Body)
	}
}

// keyNonce is POST /v1/keys/nonce with token: its answer, and a 200's nonce.
func keyNonce(t *testing.T, f *Fake, token string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	rec := callBearer(t, f, http.MethodPost, "/v1/keys/nonce", token, "")
	var out struct {
		Nonce string `json:"nonce"`
	}
	if rec.Code == http.StatusOK {
		dec := json.NewDecoder(strings.NewReader(rec.Body.String()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&out); err != nil {
			t.Fatalf("POST /v1/keys/nonce: decode %s: %v", rec.Body, err)
		}
	}
	return rec, out.Nonce
}

// A session, or a management key holding keys:create, is handed a
// registration nonce, 16 random bytes in lowercase hex, kept for
// NonceTTLSecs with the actor that asked: the user, or the key. A key
// without keys:create is 403 missing_scope; no credential 401
// unauthenticated. A failure asked of the route answers only a call let
// through.
func TestFakeKeyNonces(t *testing.T) {
	f, _ := fakeWithLayoutKeyCfg(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(1_800_000_000, 0) } })
	ada, _, pp := f.User("ada@example.com")
	session := signInByEmail(t, f, "ada@example.com")
	rec, byUser := keyNonce(t, f, session)
	if rec.Code != http.StatusOK || len(byUser) != 32 || strings.Trim(byUser, "0123456789abcdef") != "" {
		t.Fatalf("a nonce for a session: %d %q, want 32 lowercase hex digits", rec.Code, byUser)
	}
	reader := f.MgmtKey(pp, "keys:read")
	if rec, _ := keyNonce(t, f, reader); rec.Code != http.StatusForbidden || errCode(rec) != "missing_scope" {
		t.Errorf("a nonce for a key holding keys:read: %d %s, want 403 missing_scope", rec.Code, rec.Body)
	}
	if rec, _ := keyNonce(t, f, ""); rec.Code != http.StatusUnauthorized || errCode(rec) != "unauthenticated" {
		t.Errorf("a nonce for no credential: %d %s, want 401 unauthenticated", rec.Code, rec.Body)
	}
	key := f.MgmtKey(pp, "keys:read", "keys:create")
	rec, byKey := keyNonce(t, f, key)
	if rec.Code != http.StatusOK || len(byKey) != 32 || byKey == byUser {
		t.Fatalf("a nonce for a key holding keys:create: %d %q, want a new one", rec.Code, byKey)
	}
	f.mu.Lock()
	gotUser, gotKey, keyID := f.keyNonces[byUser], f.keyNonces[byKey], f.mgmtKeys[key].id
	f.mu.Unlock()
	if want := (keyNonceRow{actor: ada, expiresAt: 1_800_000_300}); gotUser != want {
		t.Errorf("the session's nonce is kept as %+v, want %+v", gotUser, want)
	}
	if want := (keyNonceRow{actor: keyID, expiresAt: 1_800_000_300}); gotKey != want {
		t.Errorf("the key's nonce is kept as %+v, want %+v", gotKey, want)
	}
	calls := f.Calls("POST /v1/keys/nonce")
	f.Fail("POST /v1/keys/nonce", http.StatusServiceUnavailable, "unavailable", 1)
	if rec, _ := keyNonce(t, f, reader); rec.Code != http.StatusForbidden || f.Calls("POST /v1/keys/nonce") != calls {
		t.Errorf("with a failure asked, a key holding keys:read: %d, %d calls; want 403 and %d calls", rec.Code,
			f.Calls("POST /v1/keys/nonce"), calls)
	}
	if rec, _ := keyNonce(t, f, key); rec.Code != http.StatusServiceUnavailable || errCode(rec) != "unavailable" {
		t.Errorf("with a failure asked: %d %s, want 503 unavailable", rec.Code, rec.Body)
	}
}

// regBody is a body of POST /v1/accounts/{id}/keys.
type regBody struct {
	Type        string   `json:"type"`
	PrincipalID string   `json:"principal_id"`
	Purpose     string   `json:"purpose"`
	Name        string   `json:"name"`
	Products    []string `json:"products"`
	Scopes      []string `json:"scopes,omitempty"`
	ExpiresAt   int64    `json:"expires_at"`
	Address     string   `json:"address"`
	Nonce       string   `json:"nonce"`
	Signature   string   `json:"signature"`
}

// String is b as JSON.
func (b regBody) String() string {
	out, _ := json.Marshal(b)
	return string(out)
}

// registration is a body registering key as principal's storage key in
// account, named name, with nonce: key's signature over
// account.RegistrationMessage.
func registration(t *testing.T, key *ecdsa.PrivateKey, acct, principal, nonce, name string) regBody {
	t.Helper()
	b := regBody{Type: "signed", PrincipalID: principal, Purpose: "product", Name: name, Products: []string{"storage"},
		Address: addr(key).Hex(), Nonce: nonce}
	b.Signature = signRegistration(t, key, acct, b)
	return b
}

// signRegistration is key's signature over the registration message of b in
// account.
func signRegistration(t *testing.T, key *ecdsa.PrivateKey, acct string, b regBody) string {
	t.Helper()
	sig, err := account.Sign(key, account.RegistrationMessage(acct, b.PrincipalID, b.Nonce))
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// registeredKey mirrors the 201 answer of POST /v1/accounts/{id}/keys.
type registeredKey struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Address     string   `json:"address"`
	AccountID   string   `json:"account_id"`
	PrincipalID string   `json:"principal_id"`
	Kind        string   `json:"kind"`
	Purpose     string   `json:"purpose"`
	Name        string   `json:"name"`
	Products    []string `json:"products"`
	Scopes      []string `json:"scopes"`
	CreatedAt   int64    `json:"created_at"`
	ExpiresAt   int64    `json:"expires_at"`
	LastUsedAt  int64    `json:"last_used_at"`
}

// postIdem is the fake's answer to POST uri with body and token as bearer,
// under Idempotency-Key idem, none when idem is empty.
func postIdem(t *testing.T, f *Fake, uri, token, idem, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, uri, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, req)
	return rec
}

// decodeKey is rec's 201 answer, decoded with no field a key lacks.
func decodeKey(t *testing.T, rec *httptest.ResponseRecorder) registeredKey {
	t.Helper()
	var k registeredKey
	dec := json.NewDecoder(strings.NewReader(rec.Body.String()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&k); err != nil {
		t.Fatalf("decode the key %s: %v", rec.Body, err)
	}
	return k
}

// A session registers a fresh key as its user's principal in her personal
// account, the key's signature over the registration message its proof,
// under an Idempotency-Key: 201 with the key as the service answers it, its
// address in lower case, a product key of storage, which the layout then
// finds by its address in that account and principal. The same body under
// the same Idempotency-Key is the same answer, replayed; another body 409
// idempotency_conflict. The nonce is used: the body without the
// Idempotency-Key is 400 bad_nonce.
func TestFakeRegistersASignedKey(t *testing.T) {
	f, layout := fakeWithLayoutKey(t)
	_, personal, pp := f.User("ada@example.com")
	session := signInByEmail(t, f, "ada@example.com")
	key := newKey(t)
	_, nonce := keyNonce(t, f, session)
	uri, body := "/v1/accounts/"+personal+"/keys", registration(t, key, personal, pp, nonce, "laptop").String()
	rec := postIdem(t, f, uri, session, "idem-1", body)
	if rec.Code != http.StatusCreated || rec.Header().Get("Idempotent-Replayed") != "" {
		t.Fatalf("register: %d %v %s, want 201, not replayed", rec.Code, rec.Header(), rec.Body)
	}
	got := decodeKey(t, rec)
	want := registeredKey{ID: got.ID, Type: "signed", Address: strings.ToLower(addr(key).Hex()), AccountID: personal, PrincipalID: pp,
		Kind: "key", Purpose: "product", Name: "laptop", Products: []string{"storage"}, Scopes: []string{},
		CreatedAt: got.CreatedAt, ExpiresAt: 0}
	if len(got.ID) != 36 || got.CreatedAt == 0 || !reflect.DeepEqual(got, want) {
		t.Errorf("the key is %+v, want %+v with an id and a creation time", got, want)
	}
	var found keyAnswer
	if status := call(t, f, layout, http.MethodGet, "/v1/keys/"+got.Address, "", &found); status != http.StatusOK ||
		found.Key == nil || found.Key.ID != got.ID || found.Account.ID != personal || found.Principal.ID != pp {
		t.Errorf("the layout's lookup: %d %+v, want key %s of %s in %s", status, found, got.ID, pp, personal)
	}
	again := postIdem(t, f, uri, session, "idem-1", body)
	if again.Code != http.StatusCreated || again.Body.String() != rec.Body.String() || again.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("the body again under idem-1: %d %v %s, want 201 %s replayed", again.Code, again.Header(), again.Body, rec.Body)
	}
	other := registration(t, key, personal, pp, nonce, "other").String()
	if rec := postIdem(t, f, uri, session, "idem-1", other); rec.Code != http.StatusConflict || errCode(rec) != "idempotency_conflict" {
		t.Errorf("another body under idem-1: %d %s, want 409 idempotency_conflict", rec.Code, rec.Body)
	}
	if rec := postIdem(t, f, uri, session, "", body); rec.Code != http.StatusBadRequest || errCode(rec) != "bad_nonce" {
		t.Errorf("the body without a key: %d %s, want 400 bad_nonce", rec.Code, rec.Body)
	}
}

// regWorld is a fake whose clock stands at 1 800 000 000: ada's session, her
// personal account and principal, an org she is admin of and her principal
// in it, another user's account, principal and session, and a call
// registering a fresh key as ada's personal principal with a nonce her
// session asked for, signed by the key. Each mutator changes the call and
// re-signs its body.
type regWorld struct {
	f                     *Fake
	session, other        string // ada's and the other user's sessions
	personal, pp, org, op string
	otherAcct, otherP     string
	key, signer           *ecdsa.PrivateKey // the key registered and the one signing the body
	token, acct           string            // the call's credential and the account in its path
	body                  regBody
}

// newRegWorld is a fresh regWorld.
func newRegWorld(t *testing.T) *regWorld {
	t.Helper()
	f, _ := fakeWithLayoutKeyCfg(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(1_800_000_000, 0) } })
	ada, personal, pp := f.User("ada@example.com")
	_, otherAcct, otherP := f.User("bob@example.com")
	org := f.Account("org")
	w := &regWorld{f: f, session: signInByEmail(t, f, "ada@example.com"), other: signInByEmail(t, f, "bob@example.com"),
		personal: personal, pp: pp, org: org, op: f.Member(org, ada, "admin"), otherAcct: otherAcct, otherP: otherP, key: newKey(t)}
	w.signer, w.token, w.acct = w.key, w.session, personal
	_, nonce := keyNonce(t, f, w.session)
	w.body = registration(t, w.key, personal, pp, nonce, "laptop")
	return w
}

// with changes the body by change and re-signs it.
func (w *regWorld) with(t *testing.T, change func(*regBody)) {
	t.Helper()
	change(&w.body)
	w.body.Signature = signRegistration(t, w.signer, w.acct, w.body)
}

// in registers as principal in acct.
func (w *regWorld) in(t *testing.T, acct, principal string) {
	t.Helper()
	w.acct = acct
	w.with(t, func(b *regBody) { b.PrincipalID = principal })
}

// asMgmtKey sends with token, a management key, and a nonce it asked for.
func (w *regWorld) asMgmtKey(t *testing.T, token string) {
	t.Helper()
	w.token = token
	_, nonce := keyNonce(t, w.f, token)
	w.with(t, func(b *regBody) { b.Nonce = nonce })
}

// send is the fake's answer to the call.
func (w *regWorld) send(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return postIdem(t, w.f, "/v1/accounts/"+w.acct+"/keys", w.token, "", w.body.String())
}

// Each refusal of a registration, in the order the service checks: what the
// key is to be, the proof, the nonce, who asks, the cap and the address. A
// refusal leaves the nonce unused.
func TestFakeRefusesRegistrationsAsTheService(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *regWorld)
		status int
		code   string
	}{
		{"a type neither signed nor bearer", func(t *testing.T, w *regWorld) { w.with(t, func(b *regBody) { b.Type = "x" }) },
			http.StatusBadRequest, "bad_type"},
		{"purpose mgmt", func(t *testing.T, w *regWorld) { w.with(t, func(b *regBody) { b.Purpose = "mgmt" }) },
			http.StatusBadRequest, "bad_purpose"},
		{"another product", func(t *testing.T, w *regWorld) { w.with(t, func(b *regBody) { b.Products = []string{"compute"} }) },
			http.StatusBadRequest, "unknown_product"},
		{"an expiry now", func(t *testing.T, w *regWorld) { w.with(t, func(b *regBody) { b.ExpiresAt = 1_800_000_000 }) },
			http.StatusBadRequest, "bad_expiry"},
		{"a name of 101 characters", func(t *testing.T, w *regWorld) { w.with(t, func(b *regBody) { b.Name = strings.Repeat("n", 101) }) },
			http.StatusBadRequest, "bad_name"},
		{"the address without 0x", func(t *testing.T, w *regWorld) {
			w.with(t, func(b *regBody) { b.Address = strings.TrimPrefix(b.Address, "0x") })
		}, http.StatusBadRequest, "bad_address"},
		{"signed by another key", func(t *testing.T, w *regWorld) { w.signer = newKey(t); w.with(t, func(*regBody) {}) },
			http.StatusBadRequest, "bad_proof"},
		{"a nonce the other user's session asked for", func(t *testing.T, w *regWorld) {
			_, nonce := keyNonce(t, w.f, w.other)
			w.with(t, func(b *regBody) { b.Nonce = nonce })
		}, http.StatusBadRequest, "bad_nonce"},
		{"the other user's account and principal", func(t *testing.T, w *regWorld) { w.in(t, w.otherAcct, w.otherP) },
			http.StatusNotFound, "not_found"},
		{"the account closing", func(t *testing.T, w *regWorld) { w.f.SetAccountStatus(w.personal, "closing") },
			http.StatusConflict, "account_closing"},
		{"no such principal", func(t *testing.T, w *regWorld) { w.in(t, w.personal, "0193a8f0-6c1e-7a00-8000-0000000000ff") },
			http.StatusNotFound, "no_such_principal"},
		{"another member's principal in the org", func(t *testing.T, w *regWorld) {
			other, _, _ := w.f.User("bob@example.com")
			w.in(t, w.org, w.f.Member(w.org, other, "member"))
		}, http.StatusForbidden, "forbidden"},
		{"her org principal made billing", func(t *testing.T, w *regWorld) { w.f.SetRole(w.op, "billing"); w.in(t, w.org, w.op) },
			http.StatusForbidden, "forbidden"},
		{"a service principal of the org, her role member", func(t *testing.T, w *regWorld) {
			w.f.SetRole(w.op, "member")
			w.in(t, w.org, w.f.Principal(w.org, "service", ""))
		}, http.StatusForbidden, "forbidden"},
		{"a management key of the other user's principal", func(t *testing.T, w *regWorld) {
			w.asMgmtKey(t, w.f.MgmtKey(w.otherP, "keys:create"))
		}, http.StatusNotFound, "not_found"},
		{"50 live keys of the principal", func(t *testing.T, w *regWorld) {
			for range 50 {
				w.f.Key(w.pp, addr(newKey(t)), "storage")
			}
		}, http.StatusConflict, "too_many_keys"},
		{"the address registered to another principal", func(t *testing.T, w *regWorld) { w.f.Key(w.otherP, addr(w.key), "storage") },
			http.StatusConflict, "key_taken"},
	} {
		w := newRegWorld(t)
		tc.change(t, w)
		if rec := w.send(t); rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("%s: %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
		if !w.f.hasNonce(w.body.Nonce) {
			t.Errorf("%s: the nonce was taken", tc.name)
		}
	}
}

// An admin of an org registers a key for a service principal of it, taking
// the nonce.
func TestFakeRegistersForAServicePrincipalByAnAdmin(t *testing.T) {
	w := newRegWorld(t)
	service := w.f.Principal(w.org, "service", "")
	w.in(t, w.org, service)
	if rec := w.send(t); rec.Code != http.StatusCreated || decodeKey(t, rec).PrincipalID != service {
		t.Fatalf("register for the service: %d %s, want 201 of %s", rec.Code, rec.Body, service)
	}
	if w.f.hasNonce(w.body.Nonce) {
		t.Error("the nonce was not taken")
	}
}

// A registration whose answer is lost is done, and kept: under the same
// Idempotency-Key it is answered again, replayed. One a failure answers is
// not done, nor kept: under the same Idempotency-Key it runs.
func TestFakeKeepsALostRegistrationsAnswer(t *testing.T) {
	const route = "POST /v1/accounts/{id}/keys"
	for _, tc := range []struct {
		name, idem string
		fault      func(*Fake)
		status     int
		replayed   string
	}{
		{"an answer lost", "idem-2", func(f *Fake) { f.LoseAnswers(route, 1) }, http.StatusInternalServerError, "true"},
		{"a failure", "idem-3", func(f *Fake) { f.Fail(route, http.StatusServiceUnavailable, "unavailable", 1) },
			http.StatusServiceUnavailable, ""},
	} {
		w := newRegWorld(t)
		tc.fault(w.f)
		uri, body := "/v1/accounts/"+w.acct+"/keys", w.body.String()
		if rec := postIdem(t, w.f, uri, w.token, tc.idem, body); rec.Code != tc.status {
			t.Errorf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.status)
		}
		rec := postIdem(t, w.f, uri, w.token, tc.idem, body)
		if rec.Code != http.StatusCreated || rec.Header().Get("Idempotent-Replayed") != tc.replayed {
			t.Errorf("%s, then again: %d %v %s, want 201 with Idempotent-Replayed %q", tc.name, rec.Code, rec.Header(), rec.Body,
				tc.replayed)
		}
	}
}

// idemCall is the answer of h to POST uri with body under Idempotency-Key
// idem, called by a.
func idemCall(h http.Handler, a actor, uri, idem, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, uri, strings.NewReader(body))
	req.Header.Set("Idempotency-Key", idem)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), actorKey{}, a)))
	return rec
}

// The Idempotency-Key records a call by its actor, method, path and query:
// a repeat while the first runs is 409 idempotency_in_progress; the same
// key from another actor, or on another path, runs anew; a 5xx answer is
// not kept, so the repeat runs. A key over 255 bytes is 400 bad_request,
// and a body past BodyLimitBytes 413 body_too_large.
func TestFakeIdempotencyRecordsEachActorsCall(t *testing.T) {
	f, _ := fakeWithLayoutKey(t)
	ada, bob := actor{user: "ada"}, actor{user: "bob"}
	started, release := make(chan struct{}), make(chan struct{})
	runs := new(atomic.Int64)
	h := f.idempotent(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch first := runs.Add(1) == 1; {
		case first:
			close(started)
			<-release
		case r.URL.Path == "/fails":
			writeError(w, http.StatusInternalServerError, "internal", "a failure")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"path": r.URL.Path})
	}))
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- idemCall(h, ada, "/slow", "k", "{}") }() // the first run waits for release
	<-started
	if rec := idemCall(h, ada, "/slow", "k", "{}"); rec.Code != http.StatusConflict || errCode(rec) != "idempotency_in_progress" {
		t.Errorf("a repeat while the first runs: %d %s, want 409 idempotency_in_progress", rec.Code, rec.Body)
	}
	close(release)
	if rec := <-done; rec.Code != http.StatusCreated {
		t.Fatalf("the first call: %d %s, want 201", rec.Code, rec.Body)
	}
	for _, tc := range []struct {
		name, uri string
		by        actor
		status    int
	}{
		{"another actor", "/slow", bob, http.StatusCreated},
		{"another path", "/other", ada, http.StatusCreated},
		{"a failure", "/fails", ada, http.StatusInternalServerError},
		{"the failure again", "/fails", ada, http.StatusInternalServerError},
	} {
		if rec := idemCall(h, tc.by, tc.uri, "k", "{}"); rec.Code != tc.status || rec.Header().Get("Idempotent-Replayed") != "" {
			t.Errorf("%s: %d %v, want %d, not replayed", tc.name, rec.Code, rec.Header(), tc.status)
		}
	}
	if n := runs.Load(); n != 5 {
		t.Errorf("%d runs, want 5: the first, the other actor's, the other path's and each failure", n)
	}
	if rec := idemCall(h, ada, "/slow", strings.Repeat("k", 256), "{}"); rec.Code != http.StatusBadRequest ||
		errCode(rec) != "bad_request" {
		t.Errorf("a key of 256 bytes: %d %s, want 400 bad_request", rec.Code, rec.Body)
	}
	_, personal, _ := f.User("ada@example.com")
	session := signInByEmail(t, f, "ada@example.com")
	big := `{"name":"` + strings.Repeat("n", int(f.cfg.BodyLimitBytes)) + `"}`
	if rec := postIdem(t, f, "/v1/accounts/"+personal+"/keys", session, "idem-4", big); rec.Code != http.StatusRequestEntityTooLarge ||
		errCode(rec) != "body_too_large" {
		t.Errorf("a body past the limit: %d %s, want 413 body_too_large", rec.Code, rec.Body)
	}
}
