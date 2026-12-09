package register

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account/accountfake"
)

// route is a call as the account service routes it: "POST /v1/keys/nonce".
type route string

// answer is what a scripted service answers a route with.
type answer struct {
	status int
	body   string
}

const (
	nonceRoute    route = "POST /v1/keys/nonce"
	exampleKeyID        = "0193a8f0-6c1e-7a00-8000-00000000000b"
	exampleAcct         = "01938a8e-0000-7000-8000-000000000001"
	examplePrinc        = "01938a8e-0000-7000-8000-000000000002"
	exampleAddr         = "0x2c7536E3605D9C16a7a3D7b1898e529396a65c23"
	exampleNonce        = "7f3a9c1e5b2d4f6a8c0e2b4d6f8a0c2e"
	exampleCreate route = "POST /v1/accounts/" + exampleAcct + "/keys"
)

// scripted is a service answering each route as script says, handing
// observe (when not nil) each call and its body; an unscripted call fails
// the test.
func scripted(t *testing.T, script map[route]answer, observe func(r *http.Request, body []byte)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if observe != nil {
			observe(r, body)
		}
		a, ok := script[route(r.Method+" "+r.URL.Path)]
		if !ok {
			t.Errorf("unscripted call %s %s", r.Method, r.URL.Path)
			a = answer{http.StatusNotFound, `{"error":{"code":"not_found","message":"unscripted"}}`}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		io.WriteString(w, a.body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// nonceAnswer answers a key nonce.
func nonceAnswer(nonce string) answer { return answer{http.StatusOK, `{"nonce":"` + nonce + `"}`} }

// keyBody is a 201 registering address as principal's storage key in
// account, with key id exampleKeyID.
func keyBody(account, principal, address string) answer {
	b, _ := json.Marshal(map[string]any{"id": exampleKeyID, "type": "signed", "address": strings.ToLower(address),
		"account_id": account, "principal_id": principal, "kind": "key", "purpose": "product", "name": "ci",
		"products": []string{"storage"}, "scopes": []string{}, "created_at": 1800000000, "expires_at": 0, "last_used_at": 0})
	return answer{http.StatusCreated, string(b)}
}

// serveFake is a default accountfake behind an HTTP server, and its URL.
func serveFake(t *testing.T) (*accountfake.Fake, string) {
	t.Helper()
	f := accountfake.New(accountfake.DefaultConfig())
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// exampleKey is the well-known example key, whose address is exampleAddr.
func exampleKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := crypto.HexToECDSA("4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// newKey is a fresh key.
func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// isCode says whether err is the account service's status and code.
func isCode(err error, status int, code string) bool {
	var e *account.Error
	return errors.As(err, &e) && e.Status == status && e.Code == code
}

// exampleMgmtKey is a management key token of the service's form.
var exampleMgmtKey = "mk-" + strings.Repeat("A", 43)

func TestKeySendsTheServicesBody(t *testing.T) {
	var create *http.Request
	var createBody []byte
	var bearers []string
	url := scripted(t, map[route]answer{
		nonceRoute:    nonceAnswer(exampleNonce),
		exampleCreate: keyBody(exampleAcct, examplePrinc, "0x2c7536e3605d9c16a7a3d7b1898e529396a65c23"),
	}, func(r *http.Request, body []byte) {
		bearers = append(bearers, r.Header.Get("Authorization"))
		if route(r.Method+" "+r.URL.Path) == exampleCreate {
			create, createBody = r, body
		}
	})
	got, err := Key(context.Background(), Config{AccountService: url, Account: exampleAcct, Principal: examplePrinc, Name: "ci"},
		SignIn{MgmtKey: exampleMgmtKey}, exampleKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if got.KeyID != exampleKeyID || got.Address != exampleAddr {
		t.Errorf("registered %+v, want key %s at %s", got, exampleKeyID, exampleAddr)
	}
	if create == nil {
		t.Fatal("no creation was sent")
	}
	var sent, want map[string]any
	if err := json.Unmarshal(createBody, &sent); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal([]byte(`{"type":"signed","principal_id":"`+examplePrinc+`","purpose":"product","name":"ci",`+
		`"products":["storage"],"expires_at":0,"address":"`+exampleAddr+`","nonce":"`+exampleNonce+`",`+
		`"signature":"0x8f0640341879a5f50cd95940a60e42c342691c6d352f0b1e4a4edd7f63ee96c43601e8a0a849b929c19eaa97f900c34a5768abf7c4348f88cb53fdce1f9b174c1b"}`), &want)
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("creation body %s, want %v", createBody, want)
	}
	for i, b := range bearers {
		if b != "Bearer "+exampleMgmtKey {
			t.Errorf("call %d: Authorization is not the management key", i)
		}
	}
	if k := create.Header.Get("Idempotency-Key"); !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(k) {
		t.Errorf("Idempotency-Key %q, want 32 lowercase hex", k)
	}
	if ct := create.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q, want application/json", ct)
	}
}

func TestKeyWithAManagementKey(t *testing.T) {
	f, url := serveFake(t)
	_, acct, pp := f.User("ada@example.com")
	key := newKey(t)
	cfg := Config{AccountService: url, Account: acct, Principal: pp}
	got, err := Key(context.Background(), cfg, SignIn{MgmtKey: f.MgmtKey(pp, "keys:create")}, key)
	if err != nil {
		t.Fatal(err)
	}
	want := crypto.PubkeyToAddress(key.PublicKey).Hex()
	if got.AccountID != acct || got.PrincipalID != pp || got.Address != want || len(got.KeyID) != 36 {
		t.Errorf("registered %+v, want %s's key at %s in %s with a 36-character id", got, pp, want, acct)
	}
	_, err = Key(context.Background(), cfg, SignIn{MgmtKey: f.MgmtKey(pp, "keys:read")}, newKey(t))
	if !isCode(err, http.StatusForbidden, "missing_scope") {
		t.Errorf("a key without keys:create: %v, want 403 missing_scope", err)
	}
}

func TestKeyWithAManagementKeyNeedsItsAccountAndPrincipal(t *testing.T) {
	f, url := serveFake(t)
	_, acct, pp := f.User("ada@example.com")
	in := SignIn{MgmtKey: f.MgmtKey(pp, "keys:create")}
	for _, cfg := range []Config{
		{AccountService: url},
		{AccountService: url, Account: acct},
		{AccountService: url, Principal: pp},
	} {
		if _, err := Key(context.Background(), cfg, in, newKey(t)); !errors.Is(err, ErrNeedAccount) {
			t.Errorf("account %q, principal %q: %v, want ErrNeedAccount", cfg.Account, cfg.Principal, err)
		}
	}
	if n := f.Calls(string(nonceRoute)); n != 0 {
		t.Errorf("%d nonces asked for, want none", n)
	}
}

// refuseAll is a transport failing the test on any request: input Key
// refuses must never reach the network.
type refuseAll struct{ t *testing.T }

func (r refuseAll) RoundTrip(req *http.Request) (*http.Response, error) {
	r.t.Errorf("a request went out: %s %s", req.Method, req.URL.Path)
	return nil, errors.New("refuseAll: no request may go out")
}

func TestKeyRefusesBadInput(t *testing.T) {
	code := func(context.Context) (string, error) { return "123456", nil }
	cfg := Config{AccountService: "https://accounts.example", Account: exampleAcct, Principal: examplePrinc,
		HTTP: &http.Client{Transport: refuseAll{t}}}
	at := func(service string) Config { c := cfg; c.AccountService = service; return c }
	for _, c := range []struct {
		name string
		cfg  Config
		in   SignIn
		key  *ecdsa.PrivateKey
	}{
		{"no form", cfg, SignIn{}, newKey(t)},
		{"an email and a management key", cfg, SignIn{Email: "AAAA@example.com", Code: code, MgmtKey: exampleMgmtKey}, newKey(t)},
		{"a token of another kind", cfg, SignIn{MgmtKey: "sk-" + strings.Repeat("A", 43)}, newKey(t)},
		{"an email without a code", cfg, SignIn{Email: "AAAA@example.com"}, newKey(t)},
		{"plain HTTP to another host", at("http://accounts.example"), SignIn{MgmtKey: exampleMgmtKey}, newKey(t)},
		{"a path", at("https://accounts.example/v1"), SignIn{MgmtKey: exampleMgmtKey}, newKey(t)},
		{"a wallet without a console", cfg, SignIn{Wallet: newKey(t)}, newKey(t)},
		{"no key", cfg, SignIn{MgmtKey: exampleMgmtKey}, nil},
	} {
		_, err := Key(context.Background(), c.cfg, c.in, c.key)
		if err == nil {
			t.Errorf("%s: registered", c.name)
		} else if strings.Contains(err.Error(), "AAAA") {
			t.Errorf("%s: %v echoes a value", c.name, err)
		}
	}
}

// withField is a key answer with field set to v.
func withField(t *testing.T, a answer, field string, v any) answer {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(a.body), &m); err != nil {
		t.Fatal(err)
	}
	m[field] = v
	b, _ := json.Marshal(m)
	return answer{a.status, string(b)}
}

func TestKeyChecksTheAnswer(t *testing.T) {
	const other = "01938a8e-0000-7000-8000-000000000009"
	good := keyBody(exampleAcct, examplePrinc, exampleAddr)
	for name, created := range map[string]answer{
		"another address":   keyBody(exampleAcct, examplePrinc, "0x0000000000000000000000000000000000000001"),
		"another account":   keyBody(other, examplePrinc, exampleAddr),
		"another principal": keyBody(exampleAcct, other, exampleAddr),
		"another product":   withField(t, good, "products", []string{"compute"}),
		"no id":             withField(t, good, "id", ""),
		"not JSON":          {http.StatusCreated, "<html>ok</html>"},
	} {
		url := scripted(t, map[route]answer{nonceRoute: nonceAnswer(exampleNonce), exampleCreate: created}, nil)
		cfg := Config{AccountService: url, Account: exampleAcct, Principal: examplePrinc}
		if _, err := Key(context.Background(), cfg, SignIn{MgmtKey: exampleMgmtKey}, exampleKey(t)); !errors.Is(err, ErrMalformedAnswer) {
			t.Errorf("%s: %v, want ErrMalformedAnswer", name, err)
		}
	}
}
