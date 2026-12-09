package accountfake

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// Faults on demand, asked of a route by its method and pattern, as later
// plans' tests ask them: a failure answers its status and code unhandled,
// so the report keeps no item; a lost answer is 500 internal, though the
// report was handled and its item kept, so the item reported again is a
// duplicate; a delay holds a key lookup at least that long; each call is
// counted, failed, lost or answered alike; and a later Fail replaces the
// count, times 0 clearing it, so the next report is handled.
func TestFakeFaults(t *testing.T) {
	w := newWorld(t)
	it := w.item(day, day+3600, 1_000_000, 25_000)
	report := func() *httptest.ResponseRecorder {
		return raw(t, w.f, w.billing, http.MethodPost, "/v1/usage", itemsBody(it))
	}
	w.f.Fail("POST /v1/usage", http.StatusServiceUnavailable, "unavailable", 1)
	if rec := report(); rec.Code != http.StatusServiceUnavailable || errCode(rec) != "unavailable" {
		t.Fatalf("a report failed on demand: %d %s; want 503 unavailable", rec.Code, rec.Body)
	}
	if kept := w.f.Items(); len(kept) != 0 {
		t.Fatalf("a failed report kept %+v; want nothing", kept)
	}
	w.f.LoseAnswers("POST /v1/usage", 1)
	if rec := report(); rec.Code != http.StatusInternalServerError || errCode(rec) != "internal" {
		t.Fatalf("a report whose answer is lost: %d %s; want 500 internal", rec.Code, rec.Body)
	}
	if kept := w.f.Items(); len(kept) != 1 || kept[0].EventID != it.EventID {
		t.Fatalf("a report whose answer is lost kept %+v; want its item", kept)
	}
	if got := kinds(w.report(t, it).Outcomes); !slices.Equal(got, []string{account.OutcomeDuplicate}) {
		t.Fatalf("the item reported again: %v; want duplicate", got)
	}
	w.f.Delay("GET /v1/keys/{address}", 80*time.Millisecond)
	start := time.Now()
	w.keyBundle(t)
	if took := time.Since(start); took < 80*time.Millisecond {
		t.Fatalf("a key lookup delayed 80 ms took %v", took)
	}
	if n := w.f.Calls("POST /v1/usage"); n != 3 {
		t.Fatalf("Calls(POST /v1/usage) = %d; want 3: failed, lost and answered", n)
	}
	w.f.Fail("POST /v1/usage", http.StatusServiceUnavailable, "unavailable", 1<<20)
	w.f.Fail("POST /v1/usage", 0, "", 0)
	if got := kinds(w.report(t, w.items(1)...).Outcomes); !slices.Equal(got, []string{account.OutcomeApplied}) {
		t.Fatalf("a report once the failures are cleared: %v; want applied", got)
	}
}

// timed is raw's answer, its request ending after limit, and how long it
// took.
func timed(t *testing.T, f *Fake, key *ecdsa.PrivateKey, method, uri, body string,
	limit time.Duration) (*httptest.ResponseRecorder, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	rec, start := httptest.NewRecorder(), time.Now()
	f.ServeHTTP(rec, signed(t, key, method, uri, body, f.now()).WithContext(ctx))
	return rec, time.Since(start)
}

// A failure or a lost answer is met by exactly the next times calls, each
// taking one, and a later call of the same control replaces it: a later
// Fail its count, status and code, times 0 clearing it whatever status it
// names; a later LoseAnswers its count, 0 clearing it; a later Delay its
// delay, 0 clearing it.
func TestFakeLaterFaultsReplaceEarlier(t *testing.T) {
	w := newWorld(t)
	report := func() *httptest.ResponseRecorder {
		return raw(t, w.f, w.billing, http.MethodPost, "/v1/usage", itemsBody(w.items(1)...))
	}
	w.f.Fail("POST /v1/usage", http.StatusServiceUnavailable, "unavailable", 3)
	w.f.Fail("POST /v1/usage", http.StatusBadGateway, "bad_gateway", 2)
	for i, want := range []string{"502 bad_gateway", "502 bad_gateway", "200 "} {
		if rec := report(); fmt.Sprintf("%d %s", rec.Code, errCode(rec)) != want {
			t.Errorf("report %d after Fail 3 times, then 2: %d %.200s; want %s", i+1, rec.Code, rec.Body, want)
		}
	}
	w.f.Fail("POST /v1/usage", http.StatusServiceUnavailable, "unavailable", 1<<20)
	w.f.Fail("POST /v1/usage", http.StatusServiceUnavailable, "unavailable", 0)
	if rec := report(); rec.Code != http.StatusOK {
		t.Errorf("a report after Fail 0 times: %d %.200s; want 200", rec.Code, rec.Body)
	}
	w.f.LoseAnswers("POST /v1/usage", 3)
	w.f.LoseAnswers("POST /v1/usage", 1)
	for i, want := range []string{"500 internal", "200 "} {
		if rec := report(); fmt.Sprintf("%d %s", rec.Code, errCode(rec)) != want {
			t.Errorf("report %d after LoseAnswers 3 times, then 1: %d %.200s; want %s", i+1, rec.Code, rec.Body, want)
		}
	}
	w.f.LoseAnswers("POST /v1/usage", 1<<20)
	w.f.LoseAnswers("POST /v1/usage", 0)
	if rec := report(); rec.Code != http.StatusOK {
		t.Errorf("a report after LoseAnswers 0 times: %d %.200s; want 200", rec.Code, rec.Body)
	}
	w.f.Delay("POST /v1/usage", time.Hour)
	w.f.Delay("POST /v1/usage", 0)
	rec, took := timed(t, w.f, w.billing, http.MethodPost, "/v1/usage", itemsBody(w.items(1)...), 5*time.Second)
	if rec.Code != http.StatusOK || took >= 2*time.Second {
		t.Errorf("a report after Delay 0: %d in %v; want 200 at once", rec.Code, took)
	}
}

// Calls counts the calls of each route that authentication lets through,
// however they are answered, an invalid body's 400 included: a call refused
// there, unsigned, past the body limit, a stranger's or by a key without
// the route's scope, is none of its route's, and a call to one route is
// none of another's.
func TestFakeCountsCallsAfterAuthentication(t *testing.T) {
	w := newWorld(t)
	unsigned := httptest.NewRecorder()
	w.f.ServeHTTP(unsigned, httptest.NewRequest(http.MethodPost, "/v1/usage", strings.NewReader(itemsBody())))
	report := func(key *ecdsa.PrivateKey, body string) *httptest.ResponseRecorder {
		return raw(t, w.f, key, http.MethodPost, "/v1/usage", body)
	}
	for _, tc := range []struct {
		name   string
		rec    *httptest.ResponseRecorder
		status int
	}{
		{"a report unsigned", unsigned, http.StatusUnauthorized},
		{"a report past the body limit", report(w.billing, strings.Repeat(" ", 1<<20+1)), http.StatusRequestEntityTooLarge},
		{"a report by a stranger", report(newKey(t), itemsBody()), http.StatusUnauthorized},
		{"a report by the layout's key", report(w.layout, itemsBody()), http.StatusForbidden},
		{"a report with an extra field", report(w.billing, `{"items":[],"extra":1}`), http.StatusBadRequest},
		{"a report of an item", report(w.billing, itemsBody(w.items(1)...)), http.StatusOK},
		{"a key lookup", raw(t, w.f, w.layout, http.MethodGet, "/v1/keys/"+w.keyAddr.Hex(), ""), http.StatusOK},
	} {
		if tc.rec.Code != tc.status {
			t.Errorf("%s: %d %.200s; want %d", tc.name, tc.rec.Code, tc.rec.Body, tc.status)
		}
	}
	for route, want := range map[string]int{"POST /v1/usage": 2, "GET /v1/keys/{address}": 1, "POST /v1/usage:void": 0} {
		if n := w.f.Calls(route); n != want {
			t.Errorf("Calls(%q) = %d; want %d", route, n, want)
		}
	}
}

// A call meets its route's faults in order: authentication first, so a
// call refused there neither answers nor takes a pending failure or lost
// answer; then a pending failure, answered unhandled, which takes no lost
// answer; then the handler, its answer lost while a lost answer is pending.
func TestFakeFaultsComeInOrder(t *testing.T) {
	w := newWorld(t)
	it := w.item(day, day+3600, 1_000_000, 25_000)
	w.f.Fail("POST /v1/usage", http.StatusServiceUnavailable, "unavailable", 1)
	w.f.LoseAnswers("POST /v1/usage", 1)
	for _, tc := range []struct {
		name string
		key  *ecdsa.PrivateKey
		want string // the answer's status and code
		kept int    // the items kept after it
	}{
		{"a report by the layout's key", w.layout, "403 missing_scope", 0},
		{"billing's report", w.billing, "503 unavailable", 0},
		{"billing's report again", w.billing, "500 internal", 1},
		{"billing's report a third time", w.billing, "200 ", 1},
	} {
		rec := raw(t, w.f, tc.key, http.MethodPost, "/v1/usage", itemsBody(it))
		if got, kept := fmt.Sprintf("%d %s", rec.Code, errCode(rec)), len(w.f.Items()); got != tc.want || kept != tc.kept {
			t.Errorf("%s: %s, %d items kept; want %s, %d", tc.name, got, kept, tc.want, tc.kept)
		}
	}
}

// A call waits its route's delay before anything else, so nothing it asks
// is done during the wait and a failure asked during it answers it; and
// the wait ends with the call's request, as when its caller hangs up: the
// call goes on at once. With no failure pending it is handled though
// nobody is left to read its answer, so a report delayed past its caller's
// timeout is still applied.
func TestFakeDelayEndsWithItsRequest(t *testing.T) {
	w := newWorld(t)
	w.f.Delay("POST /v1/usage", time.Hour)
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	r := signed(t, w.billing, http.MethodPost, "/v1/usage", itemsBody(w.items(1)...), w.f.now()).WithContext(ctx)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		w.f.ServeHTTP(rec, r)
		answered <- rec
	}()
	for deadline := time.Now().Add(5 * time.Second); w.f.Calls("POST /v1/usage") == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the delayed report was never counted")
		}
	}
	if kept := w.f.Items(); len(kept) != 0 {
		t.Fatalf("a report in its delay kept %+v; want nothing yet", kept)
	}
	w.f.Fail("POST /v1/usage", http.StatusServiceUnavailable, "unavailable", 1)
	hangUp()
	select {
	case rec := <-answered:
		if kept := w.f.Items(); rec.Code != http.StatusServiceUnavailable || errCode(rec) != "unavailable" || len(kept) != 0 {
			t.Fatalf("a report failed in its delay, then hung up on: %d %s, kept %+v; want 503 unavailable, nothing", rec.Code,
				rec.Body, kept)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a report hung up on still waits its delay")
	}
	it := w.items(1)[0]
	rec, took := timed(t, w.f, w.billing, http.MethodPost, "/v1/usage", itemsBody(it), 50*time.Millisecond)
	if kept := w.f.Items(); rec.Code != http.StatusOK || len(kept) != 1 || kept[0].EventID != it.EventID || took >= 5*time.Second {
		t.Errorf("a report hung up on in its delay: %d in %v, kept %+v; want handled at once, its item kept", rec.Code, took, kept)
	}
}

// Each route has its own faults and count: a failure, a lost answer and a
// delay asked of reports leave voids and key lookups answered at once, and
// counted as theirs alone. And they are not the database's: a Restore
// leaves every route's faults and count as they were.
func TestFakeFaultsAreEachRoutesOwn(t *testing.T) {
	w := newWorld(t)
	before := w.f.Snapshot()
	w.f.Fail("POST /v1/usage", http.StatusServiceUnavailable, "unavailable", 1<<20)
	w.f.LoseAnswers("POST /v1/usage", 1<<20)
	w.f.Delay("POST /v1/usage", time.Hour)
	for _, tc := range []struct {
		name              string
		key               *ecdsa.PrivateKey
		method, uri, body string
	}{
		{"a void", w.billing, http.MethodPost, "/v1/usage:void", voidBody(newEventID())},
		{"a key lookup", w.layout, http.MethodGet, "/v1/keys/" + w.keyAddr.Hex(), ""},
	} {
		rec, took := timed(t, w.f, tc.key, tc.method, tc.uri, tc.body, 5*time.Second)
		if rec.Code != http.StatusOK || took >= 2*time.Second {
			t.Errorf("%s while reports fail: %d %.200s in %v; want 200 at once", tc.name, rec.Code, rec.Body, took)
		}
	}
	for route, want := range map[string]int{"POST /v1/usage": 0, "POST /v1/usage:void": 1, "GET /v1/keys/{address}": 1} {
		if n := w.f.Calls(route); n != want {
			t.Errorf("Calls(%q) = %d; want %d", route, n, want)
		}
	}
	routes := func() map[string]routeRow {
		w.f.mu.Lock()
		defer w.f.mu.Unlock()
		return maps.Clone(w.f.routes)
	}
	asked := routes()
	w.f.Restore(before)
	if got := routes(); !maps.Equal(got, asked) {
		t.Errorf("the routes after a Restore: %+v; want them as before it, %+v", got, asked)
	}
}

// The fault controls panic on a test's mistake, as the other controls do,
// changing nothing: a route the fake does not serve, named by its path
// alone or with a method it does not route; a count or a delay below 0; a
// failure whose status is no error's, 400 to 599, or without a code.
func TestFakeFaultControlsPanicOnMistakes(t *testing.T) {
	w := newWorld(t)
	for name, control := range map[string]func(){
		"Calls of a path without its method":       func() { w.f.Calls("/v1/usage") },
		"Calls of a method the path does not take": func() { w.f.Calls("GET /v1/usage") },
		"Fail of an unknown route":                 func() { w.f.Fail("POST /v1/nope", 503, "unavailable", 1) },
		"Fail of -1 calls":                         func() { w.f.Fail("POST /v1/usage", 503, "unavailable", -1) },
		"Fail with a 200":                          func() { w.f.Fail("POST /v1/usage", 200, "ok", 1) },
		"Fail with a 399":                          func() { w.f.Fail("POST /v1/usage", 399, "unavailable", 1) },
		"Fail with a 600":                          func() { w.f.Fail("POST /v1/usage", 600, "unavailable", 1) },
		"Fail without a code":                      func() { w.f.Fail("POST /v1/usage", 503, "", 1) },
		"LoseAnswers of an unknown route":          func() { w.f.LoseAnswers("POST /v1/nope", 1) },
		"LoseAnswers of -1 calls":                  func() { w.f.LoseAnswers("POST /v1/usage", -1) },
		"Delay of an unknown route":                func() { w.f.Delay("POST /v1/nope", time.Second) },
		"a Delay below 0":                          func() { w.f.Delay("POST /v1/usage", -time.Nanosecond) },
	} {
		if !panics(control) {
			t.Errorf("%s: no panic", name)
		}
	}
	w.f.mu.Lock()
	routes := maps.Clone(w.f.routes)
	w.f.mu.Unlock()
	for route, r := range routes {
		if r != (routeRow{}) {
			t.Errorf("after the refused controls, %s: %+v; want nothing asked or taken", route, r)
		}
	}
	if len(routes) != 18 {
		t.Errorf("after the refused controls: %d routes; want the 18 the fake serves", len(routes))
	}
	for _, status := range []int{400, 599} {
		if panics(func() { w.f.Fail("POST /v1/usage", status, "unavailable", 1) }) {
			t.Errorf("Fail with a %d: a panic; want it taken", status)
		}
	}
}
