package account

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// ctx is the context of the tests' calls.
var ctx = context.Background()

// clientOf is a client of srv, signing with a fresh key.
func clientOf(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	c, err := New(Config{URL: srv.URL, Key: mustKey(t)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// writeJSON answers status and the JSON body as the service writes its
// answers, with their Content-Type.
func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

// scriptedJSON is a server answering every request with status and the JSON
// body.
func scriptedJSON(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, status, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fixtureServer is a server answering every request with status and the
// golden answer testdata/contract/<fixture>; seen is the last request's
// method and RequestURI, both "" before any.
func fixtureServer(t *testing.T, status int, fixture string) (srv *httptest.Server, seen func() (method, uri string)) {
	t.Helper()
	answer := readFixtureString(t, fixture)
	var mu sync.Mutex
	var method, uri string
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		method, uri = r.Method, r.URL.RequestURI()
		mu.Unlock()
		writeJSON(w, status, answer)
	}))
	t.Cleanup(srv.Close)
	return srv, func() (string, string) {
		mu.Lock()
		defer mu.Unlock()
		return method, uri
	}
}

// reply is what a postServer answers on a path: a status and a JSON body.
type reply struct {
	status int
	body   string
}

// postServer is a server answering a POST to each path of replies with its
// reply, routed as the service routes it (another method on the path is 405,
// another path 404); bodies are the bodies posted to each path, in order.
func postServer(t *testing.T, replies map[string]reply) (srv *httptest.Server, bodies func() map[string][]string) {
	t.Helper()
	var mu sync.Mutex
	posted := map[string][]string{}
	mux := http.NewServeMux()
	for path, rp := range replies {
		mux.HandleFunc(http.MethodPost+" "+path, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			posted[path] = append(posted[path], string(body))
			mu.Unlock()
			writeJSON(w, rp.status, rp.body)
		})
	}
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, func() map[string][]string {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string][]string, len(posted))
		for path, list := range posted {
			out[path] = slices.Clone(list)
		}
		return out
	}
}

// fixtureServerBodies is a postServer answering each path of fixtures with
// 200 and that golden answer, testdata/contract/<fixture>.
func fixtureServerBodies(t *testing.T, fixtures map[string]string) (srv *httptest.Server, bodies func() map[string][]string) {
	t.Helper()
	replies := make(map[string]reply, len(fixtures))
	for path, fixture := range fixtures {
		replies[path] = reply{http.StatusOK, readFixtureString(t, fixture)}
	}
	return postServer(t, replies)
}

// exampleAddress is the well-known example key's address, as a wallet
// checksums it.
var exampleAddress = common.HexToAddress("0x2c7536E3605D9C16a7a3D7b1898e529396a65c23")

// A key is looked up by its address in lowercase, and answers its bundle
// with the cursor read before it.
func TestKeyLooksUpTheAddress(t *testing.T) {
	srv, seen := fixtureServer(t, http.StatusOK, "key.json")
	b, cursor, err := clientOf(t, srv).Key(ctx, exampleAddress)
	if err != nil {
		t.Fatal(err)
	}
	const uri = "/v1/keys/0x2c7536e3605d9c16a7a3d7b1898e529396a65c23"
	if method, got := seen(); method != http.MethodGet || got != uri {
		t.Errorf("asked %s %s, want GET %s", method, got, uri)
	}
	if cursor != 4711 {
		t.Errorf("cursor %d, want 4711", cursor)
	}
	if b.Key == nil || b.Key.ID != "0193a8f0-6c1e-7a00-8000-00000000000b" {
		t.Errorf("key %+v, want 0193a8f0-6c1e-7a00-8000-00000000000b", b.Key)
	}
	if !b.Flags["upload"] {
		t.Errorf("flags %v, want upload on", b.Flags)
	}
	if got := b.Limits["hot_tickets_per_minute"].Key; got != 60 {
		t.Errorf("hot_tickets_per_minute at the key %d, want 60", got)
	}
	if b.Suspension == nil || b.Suspension.ReclaimAt != 1_802_592_000 {
		t.Errorf("suspension %+v, want reclaimable at 1802592000", b.Suspension)
	}
}

// The service's 404 not_found is a key it does not know for this product:
// ErrUnknownKey, keeping the service's answer as an *Error. Any other error
// answer, any other 404 included, is the *Error alone.
func TestKeyUnknownIsErrUnknownKey(t *testing.T) {
	srv := scriptedJSON(t, http.StatusNotFound, `{"error":{"code":"not_found","message":"no such key for this product"}}`)
	_, cursor, err := clientOf(t, srv).Key(ctx, exampleAddress)
	var e *Error
	if !errors.Is(err, ErrUnknownKey) || !errors.As(err, &e) || e.Status != http.StatusNotFound || e.Code != "not_found" {
		t.Fatalf("a 404: %v; want ErrUnknownKey and an *Error of 404 not_found", err)
	}
	if cursor != 0 {
		t.Errorf("a 404: cursor %d, want 0", cursor)
	}

	srv = scriptedJSON(t, http.StatusServiceUnavailable, `{"error":{"code":"unavailable","message":"try again"}}`)
	_, _, err = clientOf(t, srv).Key(ctx, exampleAddress)
	if !errors.As(err, &e) || e.Status != http.StatusServiceUnavailable || errors.Is(err, ErrUnknownKey) {
		t.Errorf("a 503: %v; want its *Error, not ErrUnknownKey", err)
	}

	// Only the service's not_found names an unknown key: a proxy's 404, with
	// no code or another, is its *Error alone.
	for _, body := range []string{"404 page not found", `{"error":{"code":"no_route","message":"no such route"}}`} {
		_, _, err = clientOf(t, scripted(t, http.StatusNotFound, body)).Key(ctx, exampleAddress)
		if !errors.As(err, &e) || e.Status != http.StatusNotFound || errors.Is(err, ErrUnknownKey) {
			t.Errorf("a proxy's 404 %q: %v; want its *Error, not ErrUnknownKey", body, err)
		}
	}
}

// A 200 without the key, {} or null among them, is ErrMalformedAnswer, with
// no bundle: the service always answers the key it found. Taken, it would be
// a bundle of no key, which no key lookup answers.
func TestKeyRefusesAnAnswerWithoutTheKey(t *testing.T) {
	for _, answer := range []string{`{}`, `null`, `{"cursor":4711}`} {
		b, cursor, err := clientOf(t, scriptedJSON(t, http.StatusOK, answer)).Key(ctx, exampleAddress)
		if !errors.Is(err, ErrMalformedAnswer) || errors.Is(err, ErrUnknownKey) || !reflect.DeepEqual(b, Bundle{}) ||
			cursor != 0 {
			t.Errorf("200 %s: Key = %+v, %d, %v; want no bundle, 0, ErrMalformedAnswer", answer, b, cursor, err)
		}
	}
}

// Principal and account lookups post their ids, and answer the bundles or
// entries with the cursor read before them; no ids make no call.
func TestPrincipalsAndAccountsSendTheIDs(t *testing.T) {
	srv, bodies := fixtureServerBodies(t, map[string]string{
		"/v1/principals:lookup": "principals.json",
		"/v1/accounts:lookup":   "accounts.json",
	})
	c := clientOf(t, srv)

	ps, cursor, err := c.Principals(ctx, []string{"p1", "p2"})
	if err != nil {
		t.Fatal(err)
	}
	if cursor != 4711 || len(ps) != 1 || ps[0].Key != nil || ps[0].Principal.Kind != "service" {
		t.Errorf("principals: cursor %d, %+v; want cursor 4711 and one service principal's bundle, of no key", cursor, ps)
	}

	es, cursor, err := c.Accounts(ctx, []string{"a1"})
	if err != nil {
		t.Fatal(err)
	}
	if cursor != 4712 || len(es) != 1 || es[0].Account.Status != "closing" ||
		es[0].Limits["stored_bytes"] != 1_099_511_627_776 || es[0].Verdict.Reason != ReasonClosed {
		t.Errorf("accounts: cursor %d, %+v; want cursor 4712 and one closing account of 1 TiB stored_bytes, stopped as closed",
			cursor, es)
	}

	if ps, cursor, err := c.Principals(ctx, nil); ps != nil || cursor != 0 || err != nil {
		t.Errorf("Principals(nil) = %v, %d, %v; want nil, 0, nil", ps, cursor, err)
	}
	if es, cursor, err := c.Accounts(ctx, []string{}); es != nil || cursor != 0 || err != nil {
		t.Errorf("Accounts([]) = %v, %d, %v; want nil, 0, nil", es, cursor, err)
	}

	want := map[string][]string{
		"/v1/principals:lookup": {`{"ids":["p1","p2"]}`},
		"/v1/accounts:lookup":   {`{"ids":["a1"]}`},
	}
	if got := bodies(); !reflect.DeepEqual(got, want) {
		t.Errorf("posted %q, want %q", got, want)
	}
}

// A 200 without the lookup's list, {} or null among them, is
// ErrMalformedAnswer, with nothing taken: the service always answers the
// list, [] when it knows none of the ids, and that is taken. Taken, an
// answer without it would read as no id known.
func TestPrincipalsAndAccountsRefuseAnAnswerWithoutTheList(t *testing.T) {
	for _, answer := range []string{`{}`, `null`, `{"cursor":4711}`} {
		c := clientOf(t, scriptedJSON(t, http.StatusOK, answer))
		if ps, cursor, err := c.Principals(ctx, []string{"p1"}); !errors.Is(err, ErrMalformedAnswer) || ps != nil ||
			cursor != 0 {
			t.Errorf("200 %s: Principals = %v, %d, %v; want nil, 0, ErrMalformedAnswer", answer, ps, cursor, err)
		}
		if es, cursor, err := c.Accounts(ctx, []string{"a1"}); !errors.Is(err, ErrMalformedAnswer) || es != nil ||
			cursor != 0 {
			t.Errorf("200 %s: Accounts = %v, %d, %v; want nil, 0, ErrMalformedAnswer", answer, es, cursor, err)
		}
	}

	c := clientOf(t, scriptedJSON(t, http.StatusOK, `{"principals":[],"accounts":[],"cursor":4711}`))
	if ps, cursor, err := c.Principals(ctx, []string{"p1"}); len(ps) != 0 || cursor != 4711 || err != nil {
		t.Errorf("200 of []: Principals = %v, %d, %v; want none, 4711, nil", ps, cursor, err)
	}
	if es, cursor, err := c.Accounts(ctx, []string{"a1"}); len(es) != 0 || cursor != 4711 || err != nil {
		t.Errorf("200 of []: Accounts = %v, %d, %v; want none, 4711, nil", es, cursor, err)
	}
}

// unknownAccount is the account verdicts.json answers as unknown.
const unknownAccount = "0193a8f0-6c1e-7a00-8000-0000000000ff"

// fixtureEntry is the entry of verdicts.json's first verdict: the fixtures'
// account A, principal P and key K.
var fixtureEntry = VerdictEntry{AccountID: "0193a8f0-6c1e-7a00-8000-00000000000a",
	PrincipalID: "0193a8f0-6c1e-7a00-8000-00000000000c", KeyID: "0193a8f0-6c1e-7a00-8000-00000000000b"}

// Verdicts posts each entry with its three ids, "" for none, and answers the
// verdicts in order, an unknown account's naming it, not found, with the
// cursor read before them; no entries make no call.
func TestVerdictsInOrderWithNotFound(t *testing.T) {
	srv, bodies := fixtureServerBodies(t, map[string]string{"/v1/verdicts": "verdicts.json"})
	c := clientOf(t, srv)

	vs, cursor, err := c.Verdicts(ctx, []VerdictEntry{fixtureEntry, {AccountID: unknownAccount}})
	if err != nil {
		t.Fatal(err)
	}
	if cursor != 4713 || len(vs) != 2 {
		t.Fatalf("cursor %d, %d verdicts; want cursor 4713 and 2 verdicts", cursor, len(vs))
	}
	if !vs[0].Found() || !vs[0].Stop() || vs[0].Reason != ReasonKeyBudget {
		t.Errorf("first verdict %+v, want a key_budget stop", vs[0])
	}
	if vs[1].Found() || vs[1].AccountID != unknownAccount {
		t.Errorf("second verdict %+v, want account %s not found", vs[1], unknownAccount)
	}

	if vs, cursor, err := c.Verdicts(ctx, nil); vs != nil || cursor != 0 || err != nil {
		t.Errorf("Verdicts(nil) = %v, %d, %v; want nil, 0, nil", vs, cursor, err)
	}
	if vs, cursor, err := c.Verdicts(ctx, []VerdictEntry{}); vs != nil || cursor != 0 || err != nil {
		t.Errorf("Verdicts([]) = %v, %d, %v; want nil, 0, nil", vs, cursor, err)
	}

	want := map[string][]string{"/v1/verdicts": {`{"entries":[{"account_id":"` + fixtureEntry.AccountID +
		`","principal_id":"` + fixtureEntry.PrincipalID + `","key_id":"` + fixtureEntry.KeyID + `"},` +
		`{"account_id":"` + unknownAccount + `","principal_id":"","key_id":""}]}`}}
	if got := bodies(); !reflect.DeepEqual(got, want) {
		t.Errorf("posted %q, want %q", got, want)
	}
}

// An answer of a verdict per entry that does not name each entry as sent, in
// its place, is ErrMalformedAnswer, with no verdicts: by position, a verdict
// for another entry would be taken for this one's.
func TestVerdictsRefusesAnAnswerForOtherEntries(t *testing.T) {
	const other = "0193a8f0-6c1e-7a00-8000-00000000000d"
	a, p, k := fixtureEntry.AccountID, fixtureEntry.PrincipalID, fixtureEntry.KeyID
	x := VerdictEntry{AccountID: unknownAccount}
	for _, tc := range []struct {
		name    string
		entries []VerdictEntry // verdicts.json answers fixtureEntry's verdict, then x's
	}{
		{"the entries swapped", []VerdictEntry{x, fixtureEntry}},
		{"another account", []VerdictEntry{{other, p, k}, x}},
		{"no principal", []VerdictEntry{{a, "", k}, x}},
		{"another key", []VerdictEntry{{a, p, other}, x}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := fixtureServer(t, http.StatusOK, "verdicts.json")
			vs, cursor, err := clientOf(t, srv).Verdicts(ctx, tc.entries)
			if !errors.Is(err, ErrMalformedAnswer) || vs != nil || cursor != 0 {
				t.Errorf("Verdicts = %d verdicts, %d, %v; want nil, 0, ErrMalformedAnswer", len(vs), cursor, err)
			}
		})
	}
}

// An answer of another number of verdicts than the entries asked, fewer,
// more or none, is ErrMalformedAnswer, with no verdicts: by position, each
// verdict is its entry's.
func TestVerdictsRefusesACountMismatch(t *testing.T) {
	notFound := `{"account_id":"` + unknownAccount + `","principal_id":"","key_id":"","error":"not_found"}`
	for _, tc := range []struct {
		name    string
		entries int
		answer  string
	}{
		{"one verdict for two entries", 2, `{"verdicts":[` + notFound + `],"cursor":4713}`},
		{"two verdicts for one entry", 1, `{"verdicts":[` + notFound + `,` + notFound + `],"cursor":4713}`},
		{"no verdicts for two entries", 2, `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := scriptedJSON(t, http.StatusOK, tc.answer)
			es := slices.Repeat([]VerdictEntry{{AccountID: unknownAccount}}, tc.entries)
			vs, cursor, err := clientOf(t, srv).Verdicts(ctx, es)
			if !errors.Is(err, ErrMalformedAnswer) || vs != nil || cursor != 0 {
				t.Errorf("Verdicts = %v, %d, %v; want nil, 0, ErrMalformedAnswer", vs, cursor, err)
			}
		})
	}
}
