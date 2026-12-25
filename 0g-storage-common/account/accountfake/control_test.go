package accountfake

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// postJSON posts body to url and fails the test unless the answer's status
// is status; the answer's body is decoded into out, unless out is nil, with
// no field out lacks.
func postJSON(t *testing.T, url, body string, status int, out any) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	decodeAnswer(t, "POST "+url+" "+body, resp, status, out)
}

// getJSON gets url and fails the test unless the answer is 200; its body is
// decoded into out as postJSON decodes it.
func getJSON(t *testing.T, url string, out any) {
	t.Helper()
	getJSONStatus(t, url, http.StatusOK, out)
}

// getJSONStatus is getJSON of an answer whose status is status.
func getJSONStatus(t *testing.T, url string, status int, out any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	decodeAnswer(t, "GET "+url, resp, status, out)
}

// decodeAnswer fails the test unless resp, what's answer, has status, and
// decodes its body into out, unless out is nil, with no field out lacks.
func decodeAnswer(t *testing.T, what string, resp *http.Response, status int, out any) {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	switch {
	case err != nil:
		t.Fatalf("%s: %v", what, err)
	case resp.StatusCode != status:
		t.Fatalf("%s: %d %s, want %d", what, resp.StatusCode, body, status)
	case out == nil:
		return
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		t.Fatalf("%s: decode %s: %v", what, body, err)
	}
}

// controlled is a world (newWorld) and the URL of ControlHandler serving its
// fake on loopback, until the test ends.
func controlled(t *testing.T) (world, string) {
	t.Helper()
	w := newWorld(t)
	srv := httptest.NewServer(ControlHandler(w.f))
	t.Cleanup(srv.Close)
	return w, srv.URL
}

// obj is the JSON object of the keys and values kv alternates.
func obj(kv ...any) string {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return js(m)
}

// keyAt is the bundle the layout's key lookup of address answers.
func (w world) keyAt(t *testing.T, address string) account.Bundle {
	t.Helper()
	var got keyAnswer
	if status := call(t, w.f, w.layout, http.MethodGet, "/v1/keys/"+address, "", &got); status != http.StatusOK {
		t.Fatalf("the key lookup of %s: %d", address, status)
	}
	return got.Bundle
}

// The control endpoint drives the fake, as the TS e2e and the dev cluster
// drive it: an org, its owner and the owner's storage key, made over HTTP,
// each answering its id, a UUID, are the fake's, as the key lookup finds
// them; a balance set answers 204 and is the key's live balance; a snapshot
// answers its id, a UUID too, and its restore 204, taking back what changed
// since (the key revoked); an unknown key is 404 not_found, a body that does
// not decode 400 invalid_json; GET /control/head answers Head() as it moves.
func TestControlHandlerDrivesTheFake(t *testing.T) {
	w, url := controlled(t)
	const address = "0x2c7536E3605D9C16a7a3D7b1898e529396a65c23"
	var a, p, k, snap idAnswer
	postJSON(t, url+"/control/account", `{"kind":"org"}`, http.StatusOK, &a)
	postJSON(t, url+"/control/principal", obj("account", a.ID, "kind", "member", "role", "owner"), http.StatusOK, &p)
	postJSON(t, url+"/control/key", obj("principal", p.ID, "address", address, "products", []string{"storage"}), http.StatusOK, &k)
	postJSON(t, url+"/control/balance", obj("payer", a.ID, "micros", 5_000_000), http.StatusNoContent, nil)
	if b := w.keyAt(t, address); b.Account.ID != a.ID || b.Account.Kind != "org" || b.Principal.ID != p.ID ||
		b.Principal.Kind != "member" || b.Principal.Role != "owner" || b.Key == nil || b.Key.ID != k.ID ||
		!reflect.DeepEqual(b.Key.Products, []string{"storage"}) || b.Key.Revoked || b.Verdict.LiveMicros != 5_000_000 {
		t.Fatalf("the key lookup: %s; want org %s, its owner %s and the key %s", js(b), a.ID, p.ID, k.ID)
	}
	postJSON(t, url+"/control/snapshot", `{}`, http.StatusOK, &snap)
	for _, id := range []string{a.ID, p.ID, k.ID, snap.ID} {
		if !uuidV4.MatchString(id) {
			t.Errorf("id %q: not a UUID", id)
		}
	}
	var e errorBody
	if postJSON(t, url+"/control/revoke-key", `{"key":"nope"}`, http.StatusNotFound, &e); e.Error.Code != "not_found" {
		t.Errorf("an unknown key revoked: %q, want not_found", e.Error.Code)
	}
	if postJSON(t, url+"/control/balance", `{"payer":1}`, http.StatusBadRequest, &e); e.Error.Code != "invalid_json" {
		t.Errorf("a payer that is a number: %q, want invalid_json", e.Error.Code)
	}
	postJSON(t, url+"/control/revoke-key", obj("key", k.ID), http.StatusNoContent, nil)
	var head struct {
		Head account.Cursor `json:"head"`
	}
	if getJSON(t, url+"/control/head", &head); head.Head == 0 || head.Head != w.f.Head() {
		t.Errorf("the head, the key revoked: %d; want Head(), %d, past 0", head.Head, w.f.Head())
	}
	postJSON(t, url+"/control/restore", obj("id", snap.ID), http.StatusNoContent, nil)
	if w.keyAt(t, address).Key.Revoked {
		t.Error("the key is revoked still, the snapshot taken before restored")
	}
	if getJSON(t, url+"/control/head", &head); head.Head != w.f.Head() {
		t.Errorf("the head, the snapshot restored: %d; want Head(), %d", head.Head, w.f.Head())
	}
}

// The identity controls over HTTP change the fake as their Go controls do,
// each answering 204: an account closing and its email bound, as the
// account lookup answers them; a member's role set, a service principal
// removed and a key revoked, as the key and principals lookups answer them;
// and limits set at the account and at the key, as the key's flags and
// bounds.
func TestControlHandlerChangesIdentities(t *testing.T) {
	w, url := controlled(t)
	for _, c := range []struct{ path, body string }{
		{"/control/account-status", obj("account", w.sponsor, "status", "closing")},
		{"/control/email-bound", obj("account", w.sponsor, "bound", true)},
		{"/control/role", obj("principal", w.p, "role", "member")},
		{"/control/remove-principal", obj("principal", w.svc)},
		{"/control/revoke-key", obj("key", w.k)},
		{"/control/limit", obj("level", "account", "id", w.a, "name", "hot", "value", 0)},
		{"/control/limit", obj("level", "key", "id", w.k, "name", "hot_tickets_per_minute", "value", 60)},
	} {
		postJSON(t, url+c.path, c.body, http.StatusNoContent, nil)
	}
	if e := w.lookUp(t, w.sponsor); e.Account.Status != "closing" || !e.Account.EmailBound {
		t.Errorf("the sponsor's account: %s; want closing, its email bound", js(e.Account))
	}
	if b := w.keyBundle(t); b.Principal.Role != "member" || !b.Key.Revoked || b.Flags["hot"] || b.Limits["hot_tickets_per_minute"].Key != 60 {
		t.Errorf("k's bundle: role %q, revoked %t, hot %t, hot_tickets_per_minute %+v; want member, revoked, hot off, 60 at the key",
			b.Principal.Role, b.Key.Revoked, b.Flags["hot"], b.Limits["hot_tickets_per_minute"])
	}
	var got principalsAnswer
	if status := call(t, w.f, w.layout, http.MethodPost, "/v1/principals:lookup", idsBody(w.svc), &got); status != http.StatusOK ||
		len(got.Principals) != 1 || got.Principals[0].Principal.Status != "removed" {
		t.Errorf("the principals lookup of svc: %d %s; want it removed", status, js(got))
	}
}

// The money controls over HTTP set what their Go controls set, each
// answering 204: a payer's balance and recurring cost and a budget at the
// key, as the key's verdict carries them; a budget spent at the principal,
// a stop lifting at its resets_at; the payer in Pay conflict, a stop before
// it; and a payer's first-read delay, which its first lookup waits.
func TestControlHandlerSetsMoney(t *testing.T) {
	w, url := controlled(t)
	post := func(path, body string) {
		t.Helper()
		postJSON(t, url+path, body, http.StatusNoContent, nil)
	}
	post("/control/balance", obj("payer", w.a, "micros", 7_000_000))
	post("/control/recurring", obj("payer", w.a, "micros", 1234))
	post("/control/budget", obj("level", "key", "id", w.k, "limit_micros", 300, "resets_at", 0))
	if v := w.keyBundle(t).Verdict; v.Stop() || v.LiveMicros != 7_000_000 || v.RecurringMicros != 1234 || v.AllowanceMicros != 300 {
		t.Errorf("k's verdict: %s; want to serve, live 7000000, recurring 1234, allowing the key's 300", js(v))
	}
	post("/control/budget", obj("level", "principal", "id", w.p, "limit_micros", 0, "resets_at", 1_900_000_000))
	if v := w.keyBundle(t).Verdict; v.Reason != account.ReasonPrincipalBudget || v.ResetsAt != 1_900_000_000 {
		t.Errorf("k's verdict: %s; want a stop for its principal's budget until 1900000000", js(v))
	}
	post("/control/pay-conflict", obj("payer", w.a, "on", true))
	if v := w.keyBundle(t).Verdict; v.Reason != account.ReasonPayConflict {
		t.Errorf("k's verdict: %s; want a stop for its payer's Pay conflict", js(v))
	}
	x := w.f.Account("personal")
	post("/control/read-delay", obj("payer", x, "delay_ms", 50))
	start := time.Now()
	w.lookUp(t, x)
	if took := time.Since(start); took < 50*time.Millisecond || took >= time.Second {
		t.Errorf("the first lookup of %s took %v; want 50 ms to 1 s", x, took)
	}
}

// The sponsorship controls over HTTP: a sponsorship made answers its id, its
// sponsor then the beneficiary's payer, up to its cap; handed back, the
// beneficiary's verdicts stop with sponsor_ending; ended, the beneficiary
// pays for itself again. Each but the first answers 204.
func TestControlHandlerSponsors(t *testing.T) {
	w, url := controlled(t)
	var sp idAnswer
	postJSON(t, url+"/control/sponsor", obj("sponsor", w.sponsor, "beneficiary", w.a, "cap_micros", 1_000_000), http.StatusOK, &sp)
	if v := w.keyBundle(t).Verdict; v.Stop() || v.PayerID != w.sponsor || v.Scopes.Sponsorship == nil ||
		v.Scopes.Sponsorship.ID != sp.ID || v.Scopes.Sponsorship.LeftMicros == nil || *v.Scopes.Sponsorship.LeftMicros != 1_000_000 {
		t.Errorf("k's verdict: %s; want to serve, paid by the sponsor under %s with 1000000 left", js(v), sp.ID)
	}
	postJSON(t, url+"/control/hand-back", obj("sponsorship", sp.ID), http.StatusNoContent, nil)
	if v := w.keyBundle(t).Verdict; v.Reason != account.ReasonSponsorEnding {
		t.Errorf("k's verdict: %s; want a stop for its sponsor ending", js(v))
	}
	postJSON(t, url+"/control/end-sponsorship", obj("sponsorship", sp.ID), http.StatusNoContent, nil)
	if v := w.keyBundle(t).Verdict; v.Stop() || v.PayerID != w.a || v.Scopes.Sponsorship != nil {
		t.Errorf("k's verdict: %s; want to serve, paid by its own account", js(v))
	}
}

// The reclaim controls over HTTP, each answering 204: a suspension sets an
// account's reclaim clock, as its lookup carries it; a reclaim answer is
// what its reclaim checks answer, whatever the clock says, and "" gives
// them back to the clock.
func TestControlHandlerSetsReclaimClocks(t *testing.T) {
	w, url := controlled(t)
	clock := account.Suspension{UnpaidSince: 1_797_000_000, ReclaimAt: 1_800_000_000}
	postJSON(t, url+"/control/suspension", obj("account", w.a, "unpaid_since", clock.UnpaidSince, "reclaim_at", clock.ReclaimAt),
		http.StatusNoContent, nil)
	if s := w.lookUp(t, w.a).Suspension; s == nil || *s != clock {
		t.Errorf("a's suspension: %+v; want %+v", s, clock)
	}
	postJSON(t, url+"/control/reclaim", obj("account", w.a, "answer", "no"), http.StatusNoContent, nil)
	if got := w.reclaim(t, w.a); got != account.ReclaimNo {
		t.Errorf("a's reclaim check: %q; want no, as set, though its clock is past reclaim_at", got)
	}
	postJSON(t, url+"/control/reclaim", obj("account", w.a, "answer", ""), http.StatusNoContent, nil)
	if got := w.reclaim(t, w.a); got != account.ReclaimYes {
		t.Errorf("a's reclaim check: %q; want yes, its clock past reclaim_at", got)
	}
}

// The usage controls over HTTP, each answering 204: an item held is
// reported held and, released, applied, so a resend is a duplicate; an item
// rejected is reported rejected with the reason given; once the charges are
// frozen, a void of an applied item answers frozen. GET /control/items
// answers the items kept, as Items does.
func TestControlHandlerDrivesUsage(t *testing.T) {
	w, url := controlled(t)
	held, rejected := w.item(day, day+3600, 1_000_000, 25_000), w.item(day, day+3600, 1_000_000, 25_000)
	postJSON(t, url+"/control/hold", obj("event_id", held.EventID), http.StatusNoContent, nil)
	postJSON(t, url+"/control/reject", obj("event_id", rejected.EventID, "reason", account.ReasonTooOld), http.StatusNoContent, nil)
	if got := kinds(w.report(t, held, rejected).Outcomes); !reflect.DeepEqual(got, []string{"held", "rejected too_old"}) {
		t.Errorf("the report: %q; want held, rejected too_old", got)
	}
	postJSON(t, url+"/control/release", obj("event_id", held.EventID), http.StatusNoContent, nil)
	if got := kinds(w.report(t, held).Outcomes); !reflect.DeepEqual(got, []string{"duplicate"}) {
		t.Errorf("the released item resent: %q; want duplicate", got)
	}
	postJSON(t, url+"/control/freeze-charges", `{}`, http.StatusNoContent, nil)
	if got := kinds(w.void(t, held.EventID)); !reflect.DeepEqual(got, []string{"frozen"}) {
		t.Errorf("the applied item voided once frozen: %q; want frozen", got)
	}
	var items struct {
		Items []account.Item `json:"items"`
	}
	if getJSON(t, url+"/control/items", &items); !reflect.DeepEqual(items.Items, []account.Item{held}) ||
		!reflect.DeepEqual(items.Items, w.f.Items()) {
		t.Errorf("the items: %s; want the held item alone, as Items: %s", js(items.Items), js(w.f.Items()))
	}
}

// POST /control/prune deletes the events up to through, answering 204: a
// read of the feed after a cursor before the events kept is then 410
// cursor_gone with the head, and one after through reads on.
func TestControlHandlerPrunesTheFeed(t *testing.T) {
	w, url := controlled(t)
	w.churn(3)
	postJSON(t, url+"/control/prune", obj("through", 2), http.StatusNoContent, nil)
	if rec := w.feed(t, w.layout, 0); rec.Code != http.StatusGone || headOf(rec) != 3 {
		t.Errorf("a read after 0: %d, head %d; want 410 with the head, 3", rec.Code, headOf(rec))
	}
	if events, cursor := w.feedCursor(t, w.layout, 2); len(events) != 1 || events[0].Seq != 3 || cursor != 3 {
		t.Errorf("a read after 2: %s up to %d; want event 3 alone", js(events), cursor)
	}
}

// The fault controls over HTTP, each answering 204, ask faults of a route
// named as Fail names it: a failure answers its next call unhandled, with
// the status and code asked; a lost answer has its next call handled, then
// answered 500 internal; a delay holds each call.
func TestControlHandlerAsksFaults(t *testing.T) {
	w, url := controlled(t)
	postJSON(t, url+"/control/fail", obj("route", "POST /v1/verdicts", "status", 503, "code", "unavailable", "times", 1),
		http.StatusNoContent, nil)
	rec := raw(t, w.f, w.layout, http.MethodPost, "/v1/verdicts", entriesBody(ownEntry(w.a)))
	if rec.Code != http.StatusServiceUnavailable || errCode(rec) != "unavailable" {
		t.Errorf("the verdicts failed on demand: %d %q; want 503 unavailable", rec.Code, errCode(rec))
	}
	w.verdicts(t, ownEntry(w.a)) // the next call is answered: the failure was asked once
	postJSON(t, url+"/control/lose-answers", obj("route", "POST /v1/usage", "times", 1), http.StatusNoContent, nil)
	it := w.item(day, day+3600, 1_000_000, 25_000)
	if rec := raw(t, w.f, w.billing, http.MethodPost, "/v1/usage", itemsBody(it)); rec.Code != http.StatusInternalServerError ||
		errCode(rec) != "internal" {
		t.Errorf("the report whose answer is lost: %d %q; want 500 internal", rec.Code, errCode(rec))
	}
	if items := w.f.Items(); len(items) != 1 || items[0].EventID != it.EventID {
		t.Errorf("the items: %s; want the item whose answer was lost, kept", js(items))
	}
	postJSON(t, url+"/control/delay", obj("route", "GET /v1/keys/{address}", "delay_ms", 40), http.StatusNoContent, nil)
	start := time.Now()
	w.keyBundle(t)
	if took := time.Since(start); took < 40*time.Millisecond || took >= time.Second {
		t.Errorf("the key lookup took %v; want 40 ms to 1 s", took)
	}
}

// What the control endpoint cannot take it answers, never dropping the
// connection, and it changes nothing: a body that does not decode (a wrong
// type, a field the control lacks, trailing data, none, an address that is
// not one) is 400 invalid_json; an id the fake does not hold, of the kind
// the body names, a snapshot not taken, a route the fake does not serve,
// and a path or a method the endpoint does not route, 404 not_found;
// anything else a Go control panics on as a test's mistake, 400
// bad_request.
func TestControlHandlerAnswersMistakes(t *testing.T) {
	w, url := controlled(t)
	x, y := w.f.Account("org"), w.f.Account("org")
	handing, ended := w.f.Sponsor(w.sponsor, x, 1), w.f.Sponsor(w.sponsor, y, 1)
	w.f.HandBack(handing)
	w.f.EndSponsorship(ended)
	applied := w.item(day, day+3600, 1_000_000, 25_000)
	w.report(t, applied)
	w.f.SetReadDelay(x, time.Millisecond)
	w.f.SetReclaim(x, account.ReclaimNo)
	w.f.Delay("GET /v1/feed", time.Millisecond)
	ada, _, _ := w.f.User("ada@example.com")
	// rest is what no Snapshot holds: the read delays, the reclaim answers,
	// and each route's faults and calls (no product call runs below).
	rest := func() []any {
		w.f.mu.Lock()
		defer w.f.mu.Unlock()
		return []any{maps.Clone(w.f.delays), maps.Clone(w.f.reclaims), maps.Clone(w.f.routes)}
	}
	before, beforeRest := w.f.Snapshot(), rest()
	member := func(account, kind, role string) string { return obj("account", account, "kind", kind, "role", role) }
	key := func(principal, address string, products ...string) string {
		return obj("principal", principal, "address", address, "products", products)
	}
	fresh := addr(newKey(t)).Hex()
	for _, c := range []struct {
		path, body string
		status     int
		code       string
	}{
		{"/control/nope", `{}`, http.StatusNotFound, "not_found"},
		{"/control/account", `{"kind":1}`, http.StatusBadRequest, "invalid_json"},
		{"/control/account", `{"kind":"org","name":"x"}`, http.StatusBadRequest, "invalid_json"},
		{"/control/account", `{"kind":"org"} {}`, http.StatusBadRequest, "invalid_json"},
		{"/control/account", ``, http.StatusBadRequest, "invalid_json"},
		{"/control/account", `{"kind":"team"}`, http.StatusBadRequest, "bad_request"},
		{"/control/principal", member(unknownAccount, "member", "owner"), http.StatusNotFound, "not_found"},
		{"/control/principal", member(w.p, "member", "owner"), http.StatusNotFound, "not_found"},
		{"/control/principal", member(w.a, "member", ""), http.StatusBadRequest, "bad_request"},
		{"/control/principal", member(w.a, "service", "admin"), http.StatusBadRequest, "bad_request"},
		{"/control/key", key("nope", fresh, "storage"), http.StatusNotFound, "not_found"},
		{"/control/key", key(w.a, fresh, "storage"), http.StatusNotFound, "not_found"},
		{"/control/key", key(w.p, w.keyAddr.Hex(), "storage"), http.StatusBadRequest, "bad_request"},
		{"/control/key", key(w.p, fresh), http.StatusBadRequest, "bad_request"},
		{"/control/key", key(w.p, "0x2c7536", "storage"), http.StatusBadRequest, "invalid_json"},
		{"/control/account-status", obj("account", unknownAccount, "status", "closing"), http.StatusNotFound, "not_found"},
		{"/control/account-status", obj("account", w.a, "status", "deleted"), http.StatusBadRequest, "bad_request"},
		{"/control/email-bound", obj("account", w.p, "bound", true), http.StatusNotFound, "not_found"},
		{"/control/role", obj("principal", w.a, "role", "member"), http.StatusNotFound, "not_found"},
		{"/control/role", obj("principal", w.p, "role", "boss"), http.StatusBadRequest, "bad_request"},
		{"/control/role", obj("principal", w.svc, "role", "admin"), http.StatusBadRequest, "bad_request"},
		{"/control/remove-principal", obj("principal", w.k), http.StatusNotFound, "not_found"},
		{"/control/revoke-key", obj("key", w.p), http.StatusNotFound, "not_found"},
		{"/control/limit", obj("level", "account", "id", w.p, "name", "hot", "value", 0), http.StatusNotFound, "not_found"},
		{"/control/limit", obj("level", "principal", "id", w.k, "name", "hot", "value", 0), http.StatusNotFound, "not_found"},
		{"/control/limit", obj("level", "key", "id", w.a, "name", "hot", "value", 0), http.StatusNotFound, "not_found"},
		{"/control/limit", obj("level", "org", "id", w.a, "name", "hot", "value", 0), http.StatusBadRequest, "bad_request"},
		{"/control/limit", obj("level", "key", "id", w.k, "name", "egress", "value", 0), http.StatusBadRequest, "bad_request"},
		{"/control/limit", obj("level", "key", "id", w.k, "name", "hot", "value", 2), http.StatusBadRequest, "bad_request"},
		{"/control/balance", obj("payer", unknownAccount, "micros", 1), http.StatusNotFound, "not_found"},
		{"/control/balance", obj("payer", w.p, "micros", 1), http.StatusNotFound, "not_found"},
		{"/control/recurring", obj("payer", unknownAccount, "micros", 1), http.StatusNotFound, "not_found"},
		{"/control/recurring", obj("payer", w.a, "micros", -1), http.StatusBadRequest, "bad_request"},
		{"/control/budget", obj("level", "principal", "id", w.k, "limit_micros", 1), http.StatusNotFound, "not_found"},
		{"/control/budget", obj("level", "org", "id", w.a, "limit_micros", 1), http.StatusBadRequest, "bad_request"},
		{"/control/budget", obj("level", "key", "id", w.k, "limit_micros", -1), http.StatusBadRequest, "bad_request"},
		{"/control/budget", obj("level", "key", "id", w.k, "resets_at", -1), http.StatusBadRequest, "bad_request"},
		{"/control/pay-conflict", obj("payer", w.k, "on", true), http.StatusNotFound, "not_found"},
		{"/control/read-delay", obj("payer", unknownAccount, "delay_ms", 1), http.StatusNotFound, "not_found"},
		{"/control/read-delay", obj("payer", w.a, "delay_ms", -1), http.StatusBadRequest, "bad_request"},
		{"/control/sponsor", obj("sponsor", unknownAccount, "beneficiary", w.a, "cap_micros", 1), http.StatusNotFound, "not_found"},
		{"/control/sponsor", obj("sponsor", w.sponsor, "beneficiary", w.p, "cap_micros", 1), http.StatusNotFound, "not_found"},
		{"/control/sponsor", obj("sponsor", w.a, "beneficiary", w.a, "cap_micros", 1), http.StatusBadRequest, "bad_request"},
		{"/control/sponsor", obj("sponsor", w.sponsor, "beneficiary", w.a, "cap_micros", -1), http.StatusBadRequest, "bad_request"},
		{"/control/sponsor", obj("sponsor", w.a, "beneficiary", x, "cap_micros", 1), http.StatusBadRequest, "bad_request"},
		{"/control/hand-back", obj("sponsorship", w.a), http.StatusNotFound, "not_found"},
		{"/control/hand-back", obj("sponsorship", handing), http.StatusBadRequest, "bad_request"},
		{"/control/end-sponsorship", obj("sponsorship", "nope"), http.StatusNotFound, "not_found"},
		{"/control/end-sponsorship", obj("sponsorship", ended), http.StatusBadRequest, "bad_request"},
		{"/control/suspension", obj("account", unknownAccount, "unpaid_since", 1, "reclaim_at", 2), http.StatusNotFound, "not_found"},
		{"/control/suspension", obj("account", w.a, "unpaid_since", 1, "reclaim_at", 0), http.StatusBadRequest, "bad_request"},
		{"/control/suspension", obj("account", w.a, "unpaid_since", -1, "reclaim_at", 2), http.StatusBadRequest, "bad_request"},
		{"/control/reclaim", obj("account", w.p, "answer", "yes"), http.StatusNotFound, "not_found"},
		{"/control/reclaim", obj("account", w.a, "answer", "maybe"), http.StatusBadRequest, "bad_request"},
		{"/control/hold", obj("event_id", applied.EventID), http.StatusBadRequest, "bad_request"},
		{"/control/release", obj("event_id", applied.EventID), http.StatusBadRequest, "bad_request"},
		{"/control/release", obj("event_id", "e-unheld"), http.StatusBadRequest, "bad_request"},
		{"/control/reject", obj("event_id", "e-1", "reason", "nope"), http.StatusBadRequest, "bad_request"},
		{"/control/freeze-charges", `{"window":1}`, http.StatusBadRequest, "invalid_json"},
		{"/control/head", `{}`, http.StatusNotFound, "not_found"},
		{"/control/prune", `{"through":"2"}`, http.StatusBadRequest, "invalid_json"},
		{"/control/snapshot", `{"id":"s"}`, http.StatusBadRequest, "invalid_json"},
		{"/control/restore", obj("id", "nope"), http.StatusNotFound, "not_found"},
		{"/control/fail", obj("route", "POST /v1/nope", "status", 503, "code", "x", "times", 1), http.StatusNotFound, "not_found"},
		{"/control/fail", obj("route", "POST /v1/usage", "status", 503, "code", "x", "times", -1), http.StatusBadRequest, "bad_request"},
		{"/control/fail", obj("route", "POST /v1/usage", "status", 200, "code", "x", "times", 1), http.StatusBadRequest, "bad_request"},
		{"/control/fail", obj("route", "POST /v1/usage", "status", 503, "code", "", "times", 1), http.StatusBadRequest, "bad_request"},
		{"/control/lose-answers", obj("route", "GET /v1/keys/0x2c7536", "times", 1), http.StatusNotFound, "not_found"},
		{"/control/lose-answers", obj("route", "POST /v1/usage", "times", -1), http.StatusBadRequest, "bad_request"},
		{"/control/delay", obj("route", "/v1/feed", "delay_ms", 1), http.StatusNotFound, "not_found"},
		{"/control/delay", obj("route", "GET /v1/feed", "delay_ms", -1), http.StatusBadRequest, "bad_request"},
		{"/control/user", `{"login":"ada"}`, http.StatusBadRequest, "bad_request"},
		{"/control/member", obj("account", w.a, "user", w.p, "role", "admin"), http.StatusNotFound, "not_found"},
		{"/control/member", obj("account", w.a, "user", ada, "role", "boss"), http.StatusBadRequest, "bad_request"},
		{"/control/mgmt-key", obj("principal", w.a, "scopes", []string{"keys:create"}), http.StatusNotFound, "not_found"},
	} {
		var e errorBody
		postJSON(t, url+c.path, c.body, c.status, &e)
		if e.Error.Code != c.code {
			t.Errorf("POST %s %s: %q, want %q", c.path, c.body, e.Error.Code, c.code)
		}
	}
	if after := w.f.Snapshot(); !reflect.DeepEqual(after.state, before.state) || !reflect.DeepEqual(rest(), beforeRest) {
		t.Error("the control endpoint changed the fake answering mistakes")
	}
}

// The control endpoint makes what the sign-in controls make, for the TS e2e
// (D16): a user of a login, with its personal account and owner principal;
// a member of an org; a management key, its token "mk-" and 43 base64url
// characters; and the code mailed to an address, 404 while none is pending.
// A member of an account the fake does not hold is 404 not_found.
func TestControlSignInRoutes(t *testing.T) {
	w, base := controlled(t)
	var u struct{ User, Account, Principal string }
	postJSON(t, base+"/control/user", `{"login":"ada@example.com"}`, http.StatusOK, &u)
	if wu, wa, wp := w.f.User("ada@example.com"); u.User != wu || u.Account != wa || u.Principal != wp {
		t.Fatalf("/control/user: %+v, want user %s, account %s, principal %s", u, wu, wa, wp)
	}
	var org idAnswer
	postJSON(t, base+"/control/account", `{"kind":"org"}`, http.StatusOK, &org)
	var m struct{ Principal string }
	postJSON(t, base+"/control/member", obj("account", org.ID, "user", u.User, "role", "admin"), http.StatusOK, &m)
	w.f.mu.Lock()
	p, ok := w.f.principals[m.Principal]
	w.f.mu.Unlock()
	if !ok || p.account != org.ID || p.userID != u.User || p.role != "admin" || p.kind != "member" {
		t.Fatalf("/control/member: principal %q is %+v, want the user's admin of %s", m.Principal, p, org.ID)
	}
	var k struct{ Token string }
	postJSON(t, base+"/control/mgmt-key", obj("principal", m.Principal, "scopes", []string{"keys:create"}), http.StatusOK, &k)
	if !regexp.MustCompile(`^mk-[A-Za-z0-9_-]{43}$`).MatchString(k.Token) {
		t.Fatalf("/control/mgmt-key: token %q", k.Token)
	}
	codeURL := base + "/control/email-code?address=" + url.QueryEscape("ada@example.com")
	var e errorBody
	if getJSONStatus(t, codeURL, http.StatusNotFound, &e); e.Error.Code != "not_found" {
		t.Errorf("a code before a start: %q, want not_found", e.Error.Code)
	}
	if rec := post(t, w.f, "/v1/auth/email/start", `{"address":"ada@example.com"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	var c struct{ Code string }
	getJSONStatus(t, codeURL, http.StatusOK, &c)
	if want, _ := w.f.EmailCode("ada@example.com"); c.Code != want || want == "" {
		t.Errorf("/control/email-code: %q, want %q", c.Code, want)
	}
	if postJSON(t, base+"/control/member", obj("account", unknownAccount, "user", u.User, "role", "admin"), http.StatusNotFound, &e); e.Error.Code != "not_found" {
		t.Errorf("a member of an unknown account: %q, want not_found", e.Error.Code)
	}
}
