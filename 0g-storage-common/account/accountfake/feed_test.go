package accountfake

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// feedURI is a feed read's URI: the events after after, waiting up to
// waitMs for one.
func feedURI(after account.Cursor, waitMs int64) string {
	return fmt.Sprintf("/v1/feed?after=%d&wait_ms=%d", after, waitMs)
}

// feed is the fake's answer to key's read of the feed after after, waiting
// for nothing.
func (w world) feed(t *testing.T, key *ecdsa.PrivateKey, after account.Cursor) *httptest.ResponseRecorder {
	t.Helper()
	return w.feedWait(t, key, after, 0)
}

// feedWait is the fake's answer to key's read of the feed after after,
// waiting up to waitMs for an event.
func (w world) feedWait(t *testing.T, key *ecdsa.PrivateKey, after account.Cursor, waitMs int64) *httptest.ResponseRecorder {
	t.Helper()
	return raw(t, w.f, key, http.MethodGet, feedURI(after, waitMs), "")
}

// headOf is the head rec's answer carries, a 410 cursor_gone's; -1 for none.
func headOf(rec *httptest.ResponseRecorder) account.Cursor {
	var answer struct {
		Head *account.Cursor `json:"head"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &answer) != nil || answer.Head == nil {
		return -1
	}
	return *answer.Head
}

// feedCursor is the events and the cursor of key's read of the feed after
// after, waiting for nothing, answered 200.
func (w world) feedCursor(t *testing.T, key *ecdsa.PrivateKey, after account.Cursor) ([]account.Event, account.Cursor) {
	t.Helper()
	return w.feedCursorWait(t, key, after, 0)
}

// feedCursorWait is the events and the cursor of key's read of the feed
// after after, waiting up to waitMs for an event, answered 200.
func (w world) feedCursorWait(t *testing.T, key *ecdsa.PrivateKey, after account.Cursor, waitMs int64) ([]account.Event, account.Cursor) {
	t.Helper()
	var got feedAnswer
	if status := call(t, w.f, key, http.MethodGet, feedURI(after, waitMs), "", &got); status != http.StatusOK {
		t.Fatalf("the feed after %d: %d", after, status)
	}
	return got.Events, got.Cursor
}

// answered is a feed read's answer, decoded when 200, and how long it took.
type answered struct {
	rec    *httptest.ResponseRecorder
	answer feedAnswer
	took   time.Duration
}

// poll starts key's read of the feed after after, waiting up to waitMs for
// an event, under ctx: signed here, served on a goroutine of its own, its
// answer coming on the channel.
func (w world) poll(t *testing.T, ctx context.Context, key *ecdsa.PrivateKey, after account.Cursor, waitMs int64) <-chan answered {
	t.Helper()
	r := signed(t, key, http.MethodGet, feedURI(after, waitMs), "", w.f.now()).WithContext(ctx)
	out, start := make(chan answered, 1), time.Now()
	go func() {
		a := answered{rec: httptest.NewRecorder()}
		w.f.ServeHTTP(a.rec, r)
		a.took = time.Since(start)
		if a.rec.Code == http.StatusOK {
			_ = json.Unmarshal(a.rec.Body.Bytes(), &a.answer)
		}
		out <- a
	}()
	return out
}

// churn makes n changes, each one event: a's email bound and unbound in
// turn, account events about a that turn no verdict.
func (w world) churn(n int) {
	for i := range n {
		w.f.SetEmailBound(w.a, i%2 == 0)
	}
}

// lookUp is the entry the layout's account lookup of id answers, asking for
// the account's own verdict.
func (w world) lookUp(t *testing.T, id string) entryBody {
	t.Helper()
	var got accountsAnswer
	if status := call(t, w.f, w.layout, http.MethodPost, "/v1/accounts:lookup", idsBody(id), &got); status != http.StatusOK ||
		len(got.Accounts) != 1 {
		t.Fatalf("the account lookup of %s: %d %+v", id, status, got)
	}
	return got.Accounts[0]
}

// about are the verdict and suspension events of events about the account
// id.
func about(events []account.Event, id string) []account.Event {
	var out []account.Event
	for _, e := range events {
		if (e.Kind == account.KindVerdict || e.Kind == account.KindSuspension) && e.ID == id {
			out = append(out, e)
		}
	}
	return out
}

// Every change is kept on the feed, numbered from 1 in commit order and
// stamped with the fake's clock, as the service's feed.EmitFor keeps it: a
// key, a principal, an account or the product's limits changed is an event
// of that kind about it. GET /v1/feed answers the events after a cursor, in
// order, with the last one's seq as the cursor, or the cursor itself with
// none. A verdict's events are kept only while a product asks for it
// (products.md, Feed): an account never asked about gets none; one asked
// once while serving, then not within [feed] retention_secs, is forgotten
// and gets none, until it is asked again.
func TestFakeEmitsEveryChange(t *testing.T) {
	w := newWorld(t)
	w.keyBundle(t) // (a, p, k) asked
	for _, change := range []func(){
		func() { w.f.RevokeKey(w.k2) },
		func() { w.f.SetRole(w.p2, "member") },
		func() { w.f.SetEmailBound(w.a, false) },
		func() { w.f.SetProductLimits(DefaultConfig().Limits) },
	} {
		w.advance(time.Second)
		change()
	}
	const at = 1_800_057_600
	want := []account.Event{{Seq: 1, Kind: account.KindKey, ID: w.k2, At: at + 1},
		{Seq: 2, Kind: account.KindPrincipal, ID: w.p2, At: at + 2}, {Seq: 3, Kind: account.KindAccount, ID: w.a, At: at + 3},
		{Seq: 4, Kind: account.KindProduct, ID: "storage", At: at + 4}}
	if got, cursor := w.feedCursor(t, w.layout, 0); !reflect.DeepEqual(got, want) || cursor != 4 || cursor != w.f.Head() {
		t.Errorf("the feed after 0: %+v, cursor %d; want %+v, cursor %d", got, cursor, want, w.f.Head())
	}
	if got, cursor := w.feedCursor(t, w.layout, 2); !reflect.DeepEqual(got, want[2:]) || cursor != 4 {
		t.Errorf("the feed after 2: %+v, cursor %d; want %+v, cursor 4", got, cursor, want[2:])
	}
	if got, cursor := w.feedCursor(t, w.layout, 4); len(got) != 0 || cursor != 4 {
		t.Errorf("the feed after the head: %+v, cursor %d; want none, cursor 4", got, cursor)
	}
	w.advance(time.Second)
	w.f.SetBalance(w.a, -1)
	now, turned := w.nowUnix(), w.keyBundle(t).Verdict
	want = append(want, account.Event{Seq: 5, Kind: account.KindVerdict, ID: w.a, At: now, Verdict: &turned},
		account.Event{Seq: 6, Kind: account.KindSuspension, ID: w.a, At: now, Suspension: &account.SuspensionEvent{
			AccountID: w.a, Product: "storage", UnpaidSince: now, ReclaimAt: now + 2_592_000}})
	if got, cursor := w.feedCursor(t, w.layout, 0); !reflect.DeepEqual(got, want) || cursor != 6 || turned.Reason != account.ReasonNoFunds {
		t.Errorf("a's balance at -1: %s, cursor %d; want %s, cursor 6", js(got), cursor, js(want))
	}
	w.f.SetBalance(w.a, 1_000_000)
	if got, _ := w.feedCursor(t, w.layout, 6); len(got) != 2 || got[1].Kind != account.KindSuspension ||
		*got[1].Suspension != (account.SuspensionEvent{AccountID: w.a, Product: "storage"}) {
		t.Errorf("a funded again: %s; want a verdict event, then a's suspension cleared", js(got))
	}
	c := w.f.Account("org")
	head := w.f.Head()
	w.f.SetBalance(c, -1)
	if got, _ := w.feedCursor(t, w.layout, head); len(about(got, c)) != 0 {
		t.Errorf("an account never asked about at -1: %s; want no event about it", js(got))
	}
	b := w.f.Account("org")
	w.f.SetBalance(b, 5_000_000)
	w.lookUp(t, b)
	w.advance(DefaultConfig().FeedRetention + time.Second)
	head = w.f.Head()
	w.f.SetBalance(b, -1)
	if got, _ := w.feedCursor(t, w.layout, head); len(about(got, b)) != 0 {
		t.Errorf("b, not asked for a retention and a second, at -1: %s; want no event about it", js(got))
	}
	if e := w.lookUp(t, b); e.Verdict.Reason != account.ReasonNoFunds {
		t.Errorf("b looked up again: %q; want no_funds", e.Verdict.Reason)
	}
	head = w.f.Head()
	w.f.SetBalance(b, 1_000_000)
	if got, _ := w.feedCursor(t, w.layout, head); len(about(got, b)) == 0 || about(got, b)[0].Kind != account.KindVerdict ||
		about(got, b)[0].Verdict.Stop() {
		t.Errorf("b asked again, then funded: %s; want a serving verdict event about it", js(got))
	}
}

// A verdict that serves and that nothing asked for within [feed]
// retention_secs (86 400 s by default) is forgotten, as the service's prune
// loop deletes its row (prune.Rules at 49551b2f: no reason, and seen_at
// before now less the retention): a change no longer turns it, and its
// account's clock is no longer looked at. Asked exactly the retention ago,
// it is kept. A stopped verdict is kept however old, its account's clock
// with it, until it serves; computed again after a change, it is not asked
// for, so it is forgotten the retention after it was last asked for.
func TestFakeForgetsServingVerdictsNobodyAsks(t *testing.T) {
	if got := DefaultConfig().FeedRetention; got != 86_400*time.Second {
		t.Errorf("DefaultConfig().FeedRetention %v; want 86400 s", got)
	}
	w := newWorldWith(t, func(c *Config) { c.FeedRetention = 10 * time.Second })
	kept, forgotten, stopped := w.f.Account("org"), w.f.Account("org"), w.f.Account("org")
	w.f.SetBalance(kept, 1)
	w.f.SetBalance(forgotten, 1)
	w.lookUp(t, forgotten)
	w.lookUp(t, stopped)
	w.advance(time.Second)
	w.lookUp(t, kept)
	w.advance(10 * time.Second)
	head := w.f.Head()
	for _, id := range []string{kept, forgotten, stopped} {
		w.f.SetBalance(id, -1)
	}
	got, _ := w.feedCursor(t, w.layout, head)
	if !reflect.DeepEqual(short(about(got, kept)), []string{"verdict no_funds", "suspension"}) || len(about(got, forgotten)) != 0 ||
		!reflect.DeepEqual(short(about(got, stopped)), []string{"suspension"}) {
		t.Errorf("asked 10 s ago serving, 11 s ago serving and 11 s ago stopped, each at -1: %s; want the first's verdict "+
			"and clock, nothing of the second, the third's clock", js(got))
	}
	head = w.f.Head()
	w.f.SetBalance(stopped, 1)
	if got, _ := w.feedCursor(t, w.layout, head); !reflect.DeepEqual(short(about(got, stopped)), []string{"verdict serve", "suspension"}) {
		t.Errorf("the stopped one, asked 11 s ago, funded: %s; want its serving verdict and its clock cleared", js(got))
	}
	w.advance(5 * time.Second)
	head = w.f.Head()
	w.f.SetBalance(stopped, -1)
	if got, _ := w.feedCursor(t, w.layout, head); len(about(got, stopped)) != 0 {
		t.Errorf("serving for 5 s, last asked for 16 s ago, at -1: %s; want no event about it", js(got))
	}
}

// GET /v1/feed reads as productapi.feed at 49551b2f does: ?after= absent is
// 0, the start; a read answers at most [feed] max_events events, its cursor
// the last one's, so the next read takes the next ones; none is [], at the
// cursor sent. ?after= or ?wait_ms= not a whole number, 0 or more, is 400
// bad_request; a key holding neither lookup nor sessions 403 missing_scope.
func TestFakeFeedRoute(t *testing.T) {
	w := newWorldWith(t, func(c *Config) { c.FeedMaxEvents = 2 })
	if rec := raw(t, w.f, w.layout, http.MethodGet, "/v1/feed", ""); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"events":[],"cursor":0}` {
		t.Errorf("no events: %d %s; want 200 {\"events\":[],\"cursor\":0}", rec.Code, rec.Body)
	}
	w.churn(3)
	var got feedAnswer
	if status := call(t, w.f, w.layout, http.MethodGet, "/v1/feed", "", &got); status != http.StatusOK || len(got.Events) != 2 ||
		got.Events[0].Seq != 1 || got.Events[1].Seq != 2 || got.Cursor != 2 {
		t.Errorf("three events, after absent: %d %+v; want events 1 and 2, cursor 2", status, got)
	}
	if events, cursor := w.feedCursor(t, w.layout, 2); len(events) != 1 || events[0].Seq != 3 || cursor != 3 {
		t.Errorf("after 2: %+v, cursor %d; want event 3, cursor 3", events, cursor)
	}
	for _, query := range []string{"after=x", "after=-1", "after=1.5", "wait_ms=-1", "wait_ms=x", "after=1&wait_ms=-5"} {
		if rec := raw(t, w.f, w.layout, http.MethodGet, "/v1/feed?"+query, ""); rec.Code != http.StatusBadRequest ||
			errCode(rec) != "bad_request" {
			t.Errorf("?%s: %d %s; want 400 bad_request", query, rec.Code, rec.Body)
		}
	}
	if rec := raw(t, w.f, w.billingUsageOnly, http.MethodGet, feedURI(0, 0), ""); rec.Code != http.StatusForbidden ||
		errCode(rec) != "missing_scope" {
		t.Errorf("a key holding usage alone: %d %s; want 403 missing_scope", rec.Code, rec.Body)
	}
}

// A verdict asked for (by a lookup, POST /v1/verdicts or a usage answer) is
// computed again after a change, as the service's verdicts loop recomputes
// the rows a change marks: one that turned (serve ↔ stop, or another
// reason) is a verdict event about its account, carrying the verdict as it
// turned, its recurring cost included; several turned by one change come in
// entry order (account, principal, key id). One whose reason stays (a
// balance still above 0, or still at or below it; a recurring cost) is
// none, and so is a verdict never asked for.
func TestFakeVerdictEvents(t *testing.T) {
	w := newWorld(t)
	own, alone := account.VerdictEntry{AccountID: w.a, PrincipalID: w.p, KeyID: w.k}, account.VerdictEntry{AccountID: w.a}
	w.keyBundle(t)
	w.accountEntry(t)
	for _, tc := range []struct {
		name   string
		change func()
		turned bool // (a) and (a, p, k) turned
	}{
		{"a recurring cost", func() { w.f.SetRecurring(w.a, 864_000) }, false},
		{"a balance of 5 USD", func() { w.f.SetBalance(w.a, 5_000_000) }, false},
		{"a balance of 0", func() { w.f.SetBalance(w.a, 0) }, true},
		{"a balance of -1", func() { w.f.SetBalance(w.a, -1) }, false},
		{"in pay conflict", func() { w.f.SetPayConflict(w.a, true) }, true},
		{"the conflict cleared", func() { w.f.SetPayConflict(w.a, false) }, true},
		{"the sponsor at 0, never asked about", func() { w.f.SetBalance(w.sponsor, 0) }, false},
		{"a balance of 1", func() { w.f.SetBalance(w.a, 1) }, true},
	} {
		head := w.f.Head()
		tc.change()
		got, _ := w.feedCursor(t, w.layout, head)
		got = slices.DeleteFunc(got, func(e account.Event) bool { return e.Kind != account.KindVerdict }) // clocks aside
		var want []account.Event
		if tc.turned {
			now := w.verdicts(t, alone, own)
			want = []account.Event{{Seq: head + 1, Kind: account.KindVerdict, ID: w.a, At: w.nowUnix(), Verdict: &now[0]},
				{Seq: head + 2, Kind: account.KindVerdict, ID: w.a, At: w.nowUnix(), Verdict: &now[1]}}
		}
		if len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("%s: events %s; want %s", tc.name, js(got), js(want))
		}
	}
}

// short are events in brief: each one's kind, a verdict event's with the
// reason its verdict turned to, or serve.
func short(events []account.Event) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.Kind
		if e.Verdict != nil {
			out[i] += " " + cmp.Or(e.Verdict.Reason, account.VerdictServe)
		}
	}
	return out
}

// Every change that can turn a verdict settles the verdicts asked for: an
// account's status, a budget, a sponsorship made, handed back or ended, and
// usage reported (before its answer's cursor is read), voided or released;
// each is then a verdict event about (a, p, k), after the change's own event
// when it has one. A change that turns none (a limit, a role) is its own
// event alone.
func TestFakeVerdictEventsFollowEveryChange(t *testing.T) {
	tenUSD := func(w world) account.Item { return w.itemByKey(10_000_000) } // (a, p, k) alone asked
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, w world) string // what the change acts on
		change func(t *testing.T, w world, id string)
		want   []string
	}{
		{"closing", nil, func(_ *testing.T, w world, _ string) { w.f.SetAccountStatus(w.a, "closing") },
			[]string{"account", "verdict closed"}},
		{"a key budget of 0", nil, func(_ *testing.T, w world, _ string) { w.f.SetBudget(LevelKey, w.k, 0, 1_800_086_400) },
			[]string{"verdict key_budget"}},
		{"sponsored with a cap of 0", nil, func(_ *testing.T, w world, _ string) { w.f.Sponsor(w.sponsor, w.a, 0) },
			[]string{"account", "verdict sponsor_cap"}},
		{"handed back", func(_ *testing.T, w world) string { return w.f.Sponsor(w.sponsor, w.a, 5_000_000) },
			func(_ *testing.T, w world, sp string) { w.f.HandBack(sp) }, []string{"verdict sponsor_ending"}},
		{"ended", func(_ *testing.T, w world) string {
			sp := w.f.Sponsor(w.sponsor, w.a, 5_000_000)
			w.f.HandBack(sp)
			return sp
		}, func(_ *testing.T, w world, sp string) { w.f.EndSponsorship(sp) }, []string{"account", "verdict serve"}},
		{"10 USD reported", nil, func(t *testing.T, w world, _ string) {
			if got := w.report(t, tenUSD(w)); got.Cursor != w.f.Head() {
				t.Errorf("the report's cursor %d; want %d, past the verdict event", got.Cursor, w.f.Head())
			}
		}, []string{"verdict no_funds"}},
		{"10 USD voided", func(t *testing.T, w world) string {
			it := tenUSD(w)
			w.report(t, it)
			return it.EventID
		}, func(t *testing.T, w world, id string) { w.void(t, id) }, []string{"verdict serve"}},
		{"10 USD released", func(t *testing.T, w world) string {
			it := tenUSD(w)
			w.f.Hold(it.EventID)
			w.report(t, it)
			return it.EventID
		}, func(_ *testing.T, w world, id string) { w.f.Release(id) }, []string{"verdict no_funds"}},
		{"a limit", nil, func(_ *testing.T, w world, _ string) { w.f.SetLimit(LevelKey, w.k, "hot", 0) }, []string{"key"}},
		{"a role", nil, func(_ *testing.T, w world, _ string) { w.f.SetRole(w.p, "member") }, []string{"principal"}},
	} {
		w := newWorld(t)
		w.keyBundle(t)
		var id string
		if tc.setup != nil {
			id = tc.setup(t, w)
		}
		head := w.f.Head()
		tc.change(t, w, id)
		got, _ := w.feedCursor(t, w.layout, head)
		if !reflect.DeepEqual(short(got), tc.want) {
			t.Errorf("%s: events %q; want %q", tc.name, short(got), tc.want)
		}
		own := account.VerdictEntry{AccountID: w.a, PrincipalID: w.p, KeyID: w.k}
		for _, e := range got {
			if e.Kind == account.KindVerdict && (e.ID != w.a || e.Verdict.VerdictEntry != own) {
				t.Errorf("%s: a verdict event about %s of %+v; want one about a, of (a, p, k)", tc.name, e.ID, e.Verdict.VerdictEntry)
			}
		}
	}
}

// An asked account's reclaim clock moves as verdicts.clocked at 49551b2f
// keeps it, by the live balance of whoever pays for it: below 0 it starts,
// unpaid since now and reclaimable [billing] grace_secs later; at 0 or above
// it clears, both times 0; each a suspension event about the account, after
// the verdict events of the change. It moves only as that balance crosses 0:
// further below 0, or a payer changed and still below 0, it runs on; at 0
// exactly it does not start. An account first asked about while its payer is
// below 0 starts it as it is asked.
func TestFakeReclaimClock(t *testing.T) {
	w := newWorldWith(t, func(c *Config) { c.GraceSecs = 100 })
	w.keyBundle(t)
	step := func(name string, change func(), want ...account.SuspensionEvent) {
		t.Helper()
		head := w.f.Head()
		change()
		events, _ := w.feedCursor(t, w.layout, head)
		var got []account.SuspensionEvent
		for i, e := range events {
			if e.Kind == account.KindSuspension {
				got = append(got, *e.Suspension)
				if e.ID != e.Suspension.AccountID || i < len(events)-1 && events[i+1].Kind != account.KindSuspension {
					t.Errorf("%s: %s; want each suspension event about its account, after the verdict events", name, js(events))
				}
			}
		}
		if len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("%s: suspensions %+v; want %+v", name, got, want)
		}
	}
	since := func(id string) account.SuspensionEvent {
		return account.SuspensionEvent{AccountID: id, Product: "storage", UnpaidSince: w.nowUnix(), ReclaimAt: w.nowUnix() + 100}
	}
	cleared := account.SuspensionEvent{AccountID: w.a, Product: "storage"}
	step("a balance of 0", func() { w.f.SetBalance(w.a, 0) })
	step("a balance of -1", func() { w.f.SetBalance(w.a, -1) }, since(w.a))
	w.advance(time.Minute)
	step("-5, a minute on", func() { w.f.SetBalance(w.a, -5) })
	step("back to 0", func() { w.f.SetBalance(w.a, 0) }, cleared)
	step("-1 again", func() { w.f.SetBalance(w.a, -1) }, since(w.a))
	var sp string
	step("sponsored by a sponsor at -1", func() { w.f.SetBalance(w.sponsor, -1); sp = w.f.Sponsor(w.sponsor, w.a, 5_000_000) })
	step("the sponsor funded", func() { w.f.SetBalance(w.sponsor, 1) }, cleared)
	w.advance(time.Minute)
	step("the sponsorship ended, a still at -1", func() { w.f.EndSponsorship(sp) }, since(w.a))
	x := w.f.Account("org")
	step("x at -1, never asked about", func() { w.f.SetBalance(x, -1) })
	step("x asked about", func() { w.lookUp(t, x) }, since(x))
}

// A lookup carries the account's reclaim clock while it is suspended, as
// productapi's freshBody at 49551b2f does, read after its verdict is given:
// a key's, a principal's and an account's alike; none otherwise. Its
// cursor, like POST /v1/verdicts', is read before the verdicts are given,
// so a clock that asking starts is an event after it.
func TestFakeLookupsCarryTheClock(t *testing.T) {
	w := newWorld(t)
	clocks := func() []*account.Suspension {
		var principals principalsAnswer
		if status := call(t, w.f, w.layout, http.MethodPost, "/v1/principals:lookup", idsBody(w.svc), &principals); status != http.StatusOK {
			t.Fatalf("principal lookup: %d", status)
		}
		return []*account.Suspension{w.keyBundle(t).Suspension, principals.Principals[0].Suspension, w.accountEntry(t).Suspension}
	}
	for _, s := range clocks() {
		if s != nil {
			t.Errorf("funded: suspension %+v; want none", *s)
		}
	}
	w.f.SetBalance(w.a, -1)
	want := account.Suspension{UnpaidSince: w.nowUnix(), ReclaimAt: w.nowUnix() + 2_592_000}
	for i, s := range clocks() {
		if s == nil || *s != want {
			t.Errorf("at -1, lookup %d: suspension %s; want %+v", i, js(s), want)
		}
	}
	w.f.SetBalance(w.a, 1)
	for i, s := range clocks() {
		if s != nil {
			t.Errorf("funded again, lookup %d: suspension %+v; want none", i, *s)
		}
	}
	x, y := w.f.Account("org"), w.f.Account("org")
	w.f.SetBalance(x, -1)
	w.f.SetBalance(y, -1)
	var got accountsAnswer
	if status := call(t, w.f, w.layout, http.MethodPost, "/v1/accounts:lookup", idsBody(x), &got); status != http.StatusOK ||
		got.Cursor != w.f.Head()-1 || len(got.Accounts) != 1 || got.Accounts[0].Suspension == nil {
		t.Errorf("x first asked about at -1: %d, cursor %d, entries %s; want 200, cursor %d before x's clock, x's with the clock",
			status, got.Cursor, js(got.Accounts), w.f.Head()-1)
	}
	var verdicts verdictsAnswer
	status := call(t, w.f, w.layout, http.MethodPost, "/v1/verdicts", entriesBody(account.VerdictEntry{AccountID: y}), &verdicts)
	if status != http.StatusOK || verdicts.Cursor != w.f.Head()-1 {
		t.Errorf("y's verdict first asked for at -1: %d, cursor %d; want 200, cursor %d before y's clock", status, verdicts.Cursor,
			w.f.Head()-1)
	}
}

// addSessionsKey lists key in c as the product's key named sessions,
// holding sessions alone.
func addSessionsKey(c *Config, key *ecdsa.PrivateKey) {
	c.Keys = append(c.Keys, ProductKey{Name: "sessions", Address: addr(key), Scopes: []string{account.ScopeSessions}})
}

// Product, verdict and suspension events reach only the product's keys
// holding lookup, as productapi's visible at 49551b2f has it: a key holding
// sessions alone reads the events every product reads (key, principal and
// account events), its cursor passing the others, to the head when they
// come last. The layout's key, holding lookup, reads them all.
func TestFakeFeedVisibility(t *testing.T) {
	sessions := newKey(t)
	w := newWorldWith(t, func(c *Config) { addSessionsKey(c, sessions) })
	w.keyBundle(t)
	w.f.SetBalance(w.a, -1) // a verdict and a suspension event
	w.f.RevokeKey(w.k2)
	if got, cursor := w.feedCursor(t, sessions, 0); !reflect.DeepEqual(short(got), []string{"key"}) || got[0].ID != w.k2 ||
		cursor != w.f.Head() {
		t.Errorf("the sessions key after a verdict, a suspension and a key event: %s, cursor %d; want the key event, cursor %d",
			js(got), cursor, w.f.Head())
	}
	if got, cursor := w.feedCursor(t, w.layout, 0); !reflect.DeepEqual(short(got), []string{"verdict no_funds", "suspension", "key"}) ||
		cursor != w.f.Head() {
		t.Errorf("the layout's key: %q, cursor %d; want all three, cursor %d", short(got), cursor, w.f.Head())
	}
	head := w.f.Head()
	w.f.SetEmailBound(w.a, true)
	w.f.SetProductLimits(DefaultConfig().Limits)
	w.f.SetBalance(w.a, 1) // a verdict and a suspension event
	if got, cursor := w.feedCursor(t, sessions, head); !reflect.DeepEqual(short(got), []string{"account"}) || cursor != w.f.Head() {
		t.Errorf("the sessions key after an account, a product, a verdict and a suspension event: %q, cursor %d; want the "+
			"account event, cursor %d", short(got), cursor, w.f.Head())
	}
	if got, cursor := w.feedCursor(t, sessions, head+1); len(got) != 0 || cursor != w.f.Head() {
		t.Errorf("the sessions key after the account event: %q, cursor %d; want none, cursor %d", short(got), cursor, w.f.Head())
	}
	if got, _ := w.feedCursor(t, w.layout, head); !reflect.DeepEqual(short(got), []string{"account", "product", "verdict serve", "suspension"}) {
		t.Errorf("the layout's key: %q; want all four", short(got))
	}
	// A read scans at most max_events: the sessions key's, over a page of
	// events it does not read, answers [] past them at once without a wait,
	// and with one reads on to the next page.
	paged := newWorldWith(t, func(c *Config) {
		c.FeedMaxEvents = 2
		addSessionsKey(c, sessions)
	})
	paged.keyBundle(t)
	paged.f.SetBalance(paged.a, -1) // events 1 and 2, a verdict and a suspension
	paged.f.RevokeKey(paged.k2)
	if got, cursor := paged.feedCursor(t, sessions, 0); len(got) != 0 || cursor != 2 {
		t.Errorf("max_events 2, no wait: %q, cursor %d; want none, cursor 2", short(got), cursor)
	}
	start := time.Now()
	if got, cursor := paged.feedCursorWait(t, sessions, 0, 2000); !reflect.DeepEqual(short(got), []string{"key"}) || cursor != 3 ||
		time.Since(start) >= time.Second {
		t.Errorf("max_events 2, a 2 s wait: %q, cursor %d after %v; want the key event, cursor 3, at once", short(got), cursor,
			time.Since(start))
	}
}

// A read with no event after its cursor waits up to ?wait_ms= for one, and
// at most [feed] max_wait_ms, as productapi.feed at 49551b2f does: an event
// made 50 ms into a 2 s wait is answered at once; a wait that no event ends
// is answered [], at the cursor sent, once it is over; one asked for longer
// than max_wait_ms ends at max_wait_ms.
func TestFakeFeedLongPolls(t *testing.T) {
	w := newWorld(t)
	w.churn(1)
	polled := w.poll(t, context.Background(), w.layout, 1, 2000)
	time.Sleep(50 * time.Millisecond)
	w.churn(1)
	if a := <-polled; a.rec.Code != http.StatusOK || len(a.answer.Events) != 1 || a.answer.Events[0].Seq != 2 ||
		a.answer.Cursor != 2 || a.took < 50*time.Millisecond || a.took >= time.Second {
		t.Errorf("an event 50 ms into a 2 s wait: %d %s after %v; want it, after 50 ms to 1 s", a.rec.Code, a.rec.Body, a.took)
	}
	start := time.Now()
	if events, cursor := w.feedCursorWait(t, w.layout, 2, 100); len(events) != 0 || cursor != w.f.Head() ||
		time.Since(start) < 100*time.Millisecond || time.Since(start) >= time.Second {
		t.Errorf("a 100 ms wait with no event: %s, cursor %d after %v; want none, cursor %d, after 100 ms to 1 s", js(events),
			cursor, time.Since(start), w.f.Head())
	}
	capped := newWorldWith(t, func(c *Config) { c.FeedMaxWait = 100 * time.Millisecond })
	start = time.Now()
	if events, cursor := capped.feedCursorWait(t, capped.layout, 0, 60_000); len(events) != 0 || cursor != 0 ||
		time.Since(start) < 100*time.Millisecond || time.Since(start) >= time.Second {
		t.Errorf("a 60 s wait, max_wait_ms 100: %s, cursor %d after %v; want none, cursor 0, after 100 ms to 1 s", js(events),
			cursor, time.Since(start))
	}
}

// A read waits on past the events its key does not read, as productapi.feed
// at 49551b2f does: a sessions key's read, given a verdict and a suspension
// event 50 ms in and a key event 100 ms in, is answered the key event alone;
// one whose wait ends on such events alone is answered [], its cursor past
// them. A read whose request ends (the product hung up) ends with it,
// answering nothing.
func TestFakeFeedWaitsPastOthers(t *testing.T) {
	sessions := newKey(t)
	w := newWorldWith(t, func(c *Config) { addSessionsKey(c, sessions) })
	w.keyBundle(t)
	polled := w.poll(t, context.Background(), sessions, 0, 2000)
	time.Sleep(50 * time.Millisecond)
	w.f.SetBalance(w.a, -1) // events 1 and 2, a verdict and a suspension
	time.Sleep(50 * time.Millisecond)
	w.f.RevokeKey(w.k2)
	if a := <-polled; !reflect.DeepEqual(short(a.answer.Events), []string{"key"}) || a.answer.Cursor != 3 ||
		a.took < 100*time.Millisecond || a.took >= time.Second {
		t.Errorf("a sessions key's 2 s wait: %d %s after %v; want the key event, cursor 3, after 100 ms to 1 s", a.rec.Code,
			a.rec.Body, a.took)
	}
	polled = w.poll(t, context.Background(), sessions, 3, 150)
	time.Sleep(50 * time.Millisecond)
	w.f.SetBalance(w.a, 1) // events 4 and 5, a verdict and a suspension
	if a := <-polled; a.rec.Code != http.StatusOK || len(a.answer.Events) != 0 || a.answer.Cursor != 5 ||
		a.took < 150*time.Millisecond || a.took >= time.Second {
		t.Errorf("a sessions key's 150 ms wait over a verdict and a suspension event: %d %s after %v; want none, cursor 5, "+
			"after 150 ms to 1 s", a.rec.Code, a.rec.Body, a.took)
	}
	ctx, hangUp := context.WithCancel(context.Background())
	polled = w.poll(t, ctx, w.layout, 5, 2000)
	time.Sleep(50 * time.Millisecond)
	hangUp()
	if a := <-polled; a.rec.Body.Len() != 0 || a.took >= time.Second {
		t.Errorf("a 2 s wait hung up on at 50 ms: %q after %v; want nothing, at once", a.rec.Body, a.took)
	}
}

// A read after a cursor whose events are not all kept is 410 cursor_gone
// with the head, as feed.check at 49551b2f has it: a cursor past the head,
// or before the oldest event kept less one; with none kept, before the
// head. Prune deletes the events up to a cursor, past the head too, and
// leaves the head; the events kept, and the new ones after them, are read
// as before. A gone cursor is answered at once, whatever its wait.
func TestFakeFeedPrunedIsGone(t *testing.T) {
	w := newWorld(t)
	w.churn(5)
	head := w.f.Head()
	w.f.Prune(head - 2)
	gone := func(name string, after account.Cursor, waitMs int64) {
		t.Helper()
		start := time.Now()
		if rec := w.feedWait(t, w.layout, after, waitMs); rec.Code != http.StatusGone || errCode(rec) != "cursor_gone" ||
			headOf(rec) != w.f.Head() || time.Since(start) >= time.Second {
			t.Errorf("%s, after %d: %d %s after %v; want 410 cursor_gone with head %d, at once", name, after, rec.Code, rec.Body,
				time.Since(start), w.f.Head())
		}
	}
	gone("pruned through head-2", head-4, 0)
	gone("pruned through head-2", head-3, 0)
	gone("pruned through head-2, a 2 s wait", head-4, 2000)
	gone("past the head", head+1, 0)
	if events, cursor := w.feedCursor(t, w.layout, head-2); len(events) != 2 || events[0].Seq != head-1 || cursor != head {
		t.Errorf("after head-2: %s, cursor %d; want events head-1 and head, cursor head", js(events), cursor)
	}
	want := `{"error":{"code":"cursor_gone","message":"the events after that cursor are gone; read on from the head"},"head":5}`
	if rec := w.feed(t, w.layout, 1); strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("the 410's body: %s; want %s", rec.Body, want)
	}
	w.f.Prune(head + 3)
	gone("none kept", head-1, 0)
	if events, cursor := w.feedCursor(t, w.layout, head); len(events) != 0 || cursor != head || w.f.Head() != head {
		t.Errorf("none kept, after the head: %s, cursor %d, head %d; want none, cursor %d, the head kept", js(events), cursor,
			w.f.Head(), head)
	}
	w.churn(1)
	if events, cursor := w.feedCursor(t, w.layout, head); len(events) != 1 || events[0].Seq != head+1 || cursor != head+1 {
		t.Errorf("a new event: %s, cursor %d; want event %d", js(events), cursor, head+1)
	}
	gone("none kept before the new event", head-1, 0)
}

// Restore puts back every piece of the fake's state as Snapshot copied it,
// whatever changed since: the accounts, principals and keys, the limits and
// their values, money, budgets and sponsorships, the verdicts asked for and
// the clocks, the usage items, the ids held or rejected and the charge
// window, and the feed, its head included. A snapshot is a copy: restored,
// changed and restored again, it gives the same state. Restoring a Snapshot
// that Snapshot did not take panics.
func TestFakeRestorePutsEveryThingBack(t *testing.T) {
	w := newWorld(t)
	held, rejected, applied := w.items(1)[0], w.items(1)[0], w.items(1)[0]
	w.f.SetLimit(LevelKey, w.k, "hot_tickets_per_minute", 60)
	w.f.Hold(held.EventID)
	w.f.Reject(rejected.EventID, account.ReasonBadItem)
	w.report(t, applied)
	bundle, entry := w.keyBundle(t), w.accountEntry(t)
	snap, items := w.f.Snapshot(), w.f.Items()
	events, head := w.feedCursor(t, w.layout, 0)
	for round := range 2 {
		w.f.SetAccountStatus(w.a, "closing")
		w.f.SetRole(w.p, "member")
		w.f.RevokeKey(w.k)
		w.f.SetLimit(LevelKey, w.k, "hot_tickets_per_minute", 30)
		w.f.SetProductLimits(DefaultConfig().Limits[:4])
		w.f.SetBalance(w.a, -1)
		w.f.SetBudget(LevelKey, w.k, 1, 0)
		w.f.Sponsor(w.sponsor, w.a, 1)
		w.f.Release(held.EventID)
		w.f.Reject(rejected.EventID, "")
		w.f.FreezeCharges()
		w.report(t, w.items(1)...)
		w.lookUp(t, w.sponsor)
		w.f.Restore(snap)
		if got, cursor := w.feedCursor(t, w.layout, 0); !reflect.DeepEqual(got, events) || cursor != head || w.f.Head() != head {
			t.Errorf("round %d: the feed %q, cursor %d, head %d; want %q, %d", round, short(got), cursor, w.f.Head(), short(events), head)
		}
		if got := w.f.Items(); !reflect.DeepEqual(got, items) {
			t.Errorf("round %d: items %+v; want %+v", round, got, items)
		}
		if got, gotEntry := w.keyBundle(t), w.accountEntry(t); !reflect.DeepEqual(got, bundle) || !reflect.DeepEqual(gotEntry, entry) {
			t.Errorf("round %d: the key bundle %s, the entry %s; want %s, %s", round, js(got), js(gotEntry), js(bundle), js(entry))
		}
		want := []string{account.OutcomeHeld, "rejected bad_item", account.OutcomeDuplicate}
		if got := w.report(t, held, rejected, applied); !reflect.DeepEqual(kinds(got.Outcomes), want) {
			t.Errorf("round %d: [held, rejected, applied] reported again: %q; want %q", round, kinds(got.Outcomes), want)
		}
		if got := w.void(t, applied.EventID); len(got) != 1 || got[0].Outcome != account.OutcomeVoided {
			t.Errorf("round %d: the item applied before the snapshot voided: %+v; want it voided, its window open", round, got)
		}
		h := w.f.Head()
		if w.f.SetBalance(w.sponsor, 0); w.f.Head() != h {
			t.Errorf("round %d: the sponsor at 0, asked for only after the snapshot: head %d; want %d, no event", round, w.f.Head(), h)
		}
	}
	if !panics(func() { w.f.Restore(Snapshot{}) }) {
		t.Error("a Snapshot not from Snapshot restored: no panic")
	}
}

// A snapshot shares no storage with the fake: each map and slice of the
// state, each inner map of the limit values and each user's memberships
// too, is copied, so nothing the fake changes in place reaches it. A field
// added to the state fails here until the setup fills it and Snapshot
// copies it.
func TestFakeSnapshotsShareNothing(t *testing.T) {
	w := newWorld(t)
	w.f.SetLimit(LevelKey, w.k, "hot", 0)
	w.f.Hold(newEventID())
	w.f.Reject(newEventID(), account.ReasonBadItem)
	w.f.SetBudget(LevelKey, w.k, 1, 0)
	w.f.Sponsor(w.sponsor, w.a, 1)
	w.report(t, w.items(1)...)
	user, _, pp := w.f.User("ada@example.com")
	keyNonce(t, w.f, w.f.MgmtKey(pp, "keys:create"))
	postIdem(t, w.f, "/v1/accounts/"+w.a+"/keys", w.f.MgmtKey(pp, "keys:create"), "idem", "{}")
	w.f.mu.Lock()
	w.f.issueSession(user)
	w.f.mu.Unlock()
	post(t, w.f, "/v1/auth/email/start", `{"address":"ada@example.com"}`)
	walletNonce(t, w.f)
	s := w.f.Snapshot().state
	w.f.mu.Lock()
	live := w.f.state
	w.f.mu.Unlock()
	lv, sv := reflect.ValueOf(live), reflect.ValueOf(s)
	for i := range lv.NumField() {
		switch name, f := lv.Type().Field(i).Name, lv.Field(i); {
		case f.Kind() != reflect.Map && f.Kind() != reflect.Slice:
		case f.Len() == 0:
			t.Errorf("state.%s is empty: fill it here", name)
		case f.Pointer() == sv.Field(i).Pointer():
			t.Errorf("state.%s is shared with a snapshot", name)
		}
	}
	for at, v := range live.values {
		if reflect.ValueOf(v).Pointer() == reflect.ValueOf(s.values[at]).Pointer() {
			t.Errorf("the limit values at %+v are shared with a snapshot", at)
		}
	}
	for user, principals := range live.joined {
		if reflect.ValueOf(principals).Pointer() == reflect.ValueOf(s.joined[user]).Pointer() {
			t.Errorf("the memberships of %s are shared with a snapshot", user)
		}
	}
}

// head is the feed's head the snapshot holds.
func (s Snapshot) head() account.Cursor { return s.state.head }

// A restored database answers as the service's does (products.md, Usage
// kept for a restore): a read after a cursor past the snapshot's head is
// 410 cursor_gone with that head, below the cursor, and an item reported
// since the snapshot is gone, so reported again it is applied. A read
// waiting when the restore comes is woken, and answered so at once.
func TestFeedAfterRestoreIsGone(t *testing.T) {
	w := newWorld(t)
	w.churn(2)
	snap := w.f.Snapshot()
	it := w.items(1)[0]
	w.report(t, it)
	w.churn(3)
	later := w.f.Head()
	polled := w.poll(t, context.Background(), w.layout, later, 2000)
	time.Sleep(50 * time.Millisecond)
	w.f.Restore(snap)
	if rec := w.feed(t, w.layout, later); rec.Code != http.StatusGone || errCode(rec) != "cursor_gone" || headOf(rec) != snap.head() ||
		snap.head() != 2 || w.f.Head() != 2 {
		t.Errorf("after %d, restored to head %d: %d %s, head %d; want 410 cursor_gone with head 2", later, snap.head(), rec.Code,
			rec.Body, w.f.Head())
	}
	if a := <-polled; a.rec.Code != http.StatusGone || headOf(a.rec) != 2 || a.took >= time.Second {
		t.Errorf("a 2 s wait after %d, restored 50 ms in: %d %s after %v; want 410 with head 2, at once", later, a.rec.Code,
			a.rec.Body, a.took)
	}
	if got := w.report(t, it); !slices.Equal(kinds(got.Outcomes), []string{account.OutcomeApplied}) {
		t.Errorf("the item reported since the snapshot, reported again: %q; want applied", kinds(got.Outcomes))
	}
}
