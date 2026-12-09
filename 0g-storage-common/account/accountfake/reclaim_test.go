package accountfake

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// reclaimBody is a reclaim check's body naming the account id.
func reclaimBody(id string) string {
	b, _ := json.Marshal(map[string]string{"account_id": id})
	return string(b)
}

// reclaim is the answer to the layout's reclaim check of the account id,
// answered 200.
func (w world) reclaim(t *testing.T, id string) account.Reclaim {
	t.Helper()
	var got struct {
		Reclaim account.Reclaim `json:"reclaim"`
	}
	if status := call(t, w.f, w.layout, http.MethodPost, "/v1/reclaim:check", reclaimBody(id), &got); status != http.StatusOK {
		t.Fatalf("the reclaim check of %s: %d", id, status)
	}
	return got.Reclaim
}

// A reclaim check answers as verdicts.Recheck at 49551b2f does, once its
// account's payer is read: no for an account not suspended, its payer read
// on the way; yes for one whose clock has passed reclaim_at; not_now for a
// payer in Pay conflict; and, before all that, what SetReclaim set. Its
// answer is {"reclaim"}, as reclaim.json's. An unknown account is 404
// not_found; an account_id that is not a UUID, or none, 400 bad_request; a
// field the service's body lacks 400 invalid_json; a key without lookup
// 403 missing_scope.
func TestFakeReclaimCheck(t *testing.T) {
	w := newWorld(t)
	if got := w.reclaim(t, w.a); got != account.ReclaimNo {
		t.Errorf("not suspended: %q; want no", got)
	}
	now := w.nowUnix()
	w.f.SetSuspension(w.a, now-10, now-1)
	if got := w.reclaim(t, w.a); got != account.ReclaimYes {
		t.Errorf("suspended, reclaimable a second ago: %q; want yes", got)
	}
	w.f.SetPayConflict(w.a, true)
	if got := w.reclaim(t, w.a); got != account.ReclaimNotNow {
		t.Errorf("then in Pay conflict: %q; want not_now", got)
	}
	w.f.SetPayConflict(w.a, false)
	w.f.SetReclaim(w.a, account.ReclaimNotNow)
	if rec := raw(t, w.f, w.layout, http.MethodPost, "/v1/reclaim:check", reclaimBody(w.a)); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"reclaim":"not_now"}` {
		t.Errorf("the conflict cleared, SetReclaim not_now: %d %s; want 200 {\"reclaim\":\"not_now\"}", rec.Code, rec.Body)
	}
	for _, tc := range []struct {
		name, body string
		key        *ecdsa.PrivateKey
		status     int
		code       string
	}{
		{"an unknown account", reclaimBody(unknownAccount), w.layout, http.StatusNotFound, "not_found"},
		{"an account_id not a UUID", `{"account_id":"nope"}`, w.layout, http.StatusBadRequest, "bad_request"},
		{"no account_id", `{}`, w.layout, http.StatusBadRequest, "bad_request"},
		{"an extra field", `{"account_id":"` + w.a + `","product":"storage"}`, w.layout, http.StatusBadRequest, "invalid_json"},
		{"a key without lookup", reclaimBody(w.a), w.billingUsageOnly, http.StatusForbidden, "missing_scope"},
	} {
		if rec := raw(t, w.f, tc.key, http.MethodPost, "/v1/reclaim:check", tc.body); rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("%s: %d %.200s; want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
}

// suspensions are the clocks the suspension events on the feed after after
// carry, as the layout's key reads them; each event is about its clock's
// account.
func (w world) suspensions(t *testing.T, after account.Cursor) []account.SuspensionEvent {
	t.Helper()
	events, _ := w.feedCursor(t, w.layout, after)
	var out []account.SuspensionEvent
	for _, e := range events {
		if e.Kind == account.KindSuspension {
			if e.Suspension == nil || e.ID != e.Suspension.AccountID {
				t.Fatalf("a suspension event %s; want one about its clock's account", js(e))
			}
			out = append(out, *e.Suspension)
		}
	}
	return out
}

// SetSuspension sets an account's reclaim clock by hand: a suspension event
// carrying it, whether the account is asked about or not, and lookups carry
// it while it is suspended; 0, 0 clears it, an event too. The clock then
// moves only as its payer's live balance crosses 0, as an asked account's
// clock does: a change that crosses nothing (a budget, a balance still above
// 0) leaves it standing; a balance gone below 0 runs it on, as set; cleared
// while below 0, it stays cleared further below 0, and back above 0; below
// 0 again, it starts, unpaid since now.
func TestFakeSetSuspension(t *testing.T) {
	w := newWorldWith(t, func(c *Config) { c.GraceSecs = 100 })
	clock := func(id string, unpaid, reclaim int64) account.SuspensionEvent {
		return account.SuspensionEvent{AccountID: id, Product: "storage", UnpaidSince: unpaid, ReclaimAt: reclaim}
	}
	step := func(name string, change func(), want ...account.SuspensionEvent) {
		t.Helper()
		head := w.f.Head()
		change()
		if got := w.suspensions(t, head); !slices.Equal(got, want) {
			t.Errorf("%s: suspension events %+v; want %+v", name, got, want)
		}
	}
	x := w.f.Account("org")
	step("x's clock set, never asked about", func() { w.f.SetSuspension(x, 100, 200) }, clock(x, 100, 200))
	if s := w.lookUp(t, x).Suspension; s == nil || *s != (account.Suspension{UnpaidSince: 100, ReclaimAt: 200}) {
		t.Errorf("x looked up: suspension %s; want unpaid since 100, reclaimable at 200", js(s))
	}
	step("x's clock cleared", func() { w.f.SetSuspension(x, 0, 0) }, clock(x, 0, 0))
	if s := w.lookUp(t, x).Suspension; s != nil {
		t.Errorf("x looked up, its clock cleared: suspension %+v; want none", *s)
	}
	w.keyBundle(t) // (a, p, k) asked; a at 10 USD
	step("a's clock set", func() { w.f.SetSuspension(w.a, 100, 200) }, clock(w.a, 100, 200))
	step("a key budget of 0, then a balance of 5 USD", func() {
		w.f.SetBudget(LevelKey, w.k, 0, 1_800_086_400)
		w.f.SetBalance(w.a, 5_000_000)
	})
	step("a balance of -1", func() { w.f.SetBalance(w.a, -1) })
	if s := w.keyBundle(t).Suspension; s == nil || *s != (account.Suspension{UnpaidSince: 100, ReclaimAt: 200}) {
		t.Errorf("at -1, its clock set before: suspension %s; want unpaid since 100, reclaimable at 200", js(s))
	}
	step("a's clock cleared at -1", func() { w.f.SetSuspension(w.a, 0, 0) }, clock(w.a, 0, 0))
	step("-5", func() { w.f.SetBalance(w.a, -5) })
	step("back to 1", func() { w.f.SetBalance(w.a, 1) })
	step("-1 again", func() { w.f.SetBalance(w.a, -1) }, clock(w.a, w.nowUnix(), w.nowUnix()+100))
}

// SetReclaim's answer is a reclaim check's, once the account's payer is
// read, whatever the clock and the payer say: yes for an account not
// suspended and in Pay conflict, no for one past its reclaim_at; a payer
// never read is read all the same. It answers for its own account alone,
// and "" gives the check back to the clock. It is not the database's: a
// Restore leaves it as it is.
func TestFakeSetReclaim(t *testing.T) {
	w := newWorld(t)
	w.f.SetReclaim(w.a, account.ReclaimYes)
	w.f.SetPayConflict(w.a, true)
	if got := w.reclaim(t, w.a); got != account.ReclaimYes {
		t.Errorf("SetReclaim yes, not suspended, in Pay conflict: %q; want yes", got)
	}
	if got := w.reclaim(t, w.sponsor); got != account.ReclaimNo {
		t.Errorf("another account: %q; want no", got)
	}
	w.f.SetPayConflict(w.a, false)
	now := w.nowUnix()
	w.f.SetSuspension(w.a, now-10, now-1)
	w.f.SetReclaim(w.a, account.ReclaimNo)
	if got := w.reclaim(t, w.a); got != account.ReclaimNo {
		t.Errorf("SetReclaim no, past its reclaim_at: %q; want no", got)
	}
	snap := w.f.Snapshot()
	w.f.SetReclaim(w.a, "")
	if got := w.reclaim(t, w.a); got != account.ReclaimYes {
		t.Errorf("SetReclaim cleared, past its reclaim_at: %q; want yes", got)
	}
	w.f.SetReclaim(w.a, account.ReclaimNotNow)
	w.f.Restore(snap)
	if got := w.reclaim(t, w.a); got != account.ReclaimNotNow {
		t.Errorf("SetReclaim not_now, then a Restore to when it was no: %q; want not_now", got)
	}
	unread := w.newPayer(0)
	w.f.SetReclaim(unread, account.ReclaimYes)
	got := w.reclaim(t, unread)
	w.f.mu.Lock()
	read := w.f.payers[unread].read
	w.f.mu.Unlock()
	if got != account.ReclaimYes || !read {
		t.Errorf("SetReclaim yes, its payer never read: %q, its payer read %v; want yes, read", got, read)
	}
}

// A reclaim check reads whoever pays for the account now: while a sponsor
// pays, the sponsor's Pay conflict answers not_now and the account's own
// does not. A payer that changed during the check answers not_now, as
// verdicts.Recheck at 49551b2f answers when the payer it read is no longer
// the account's (products.md, Reclaim): an account whose first read takes
// 500 ms, sponsored while the check waits for that read.
func TestFakeReclaimCheckReadsWhoeverPays(t *testing.T) {
	w := newWorld(t)
	w.f.Sponsor(w.sponsor, w.a, 5_000_000)
	w.f.SetPayConflict(w.a, true)
	if got := w.reclaim(t, w.a); got != account.ReclaimNo {
		t.Errorf("sponsored, the account in Pay conflict: %q; want no", got)
	}
	w.f.SetPayConflict(w.sponsor, true)
	if got := w.reclaim(t, w.a); got != account.ReclaimNotNow {
		t.Errorf("sponsored, the sponsor in Pay conflict: %q; want not_now", got)
	}
	w.f.SetPayConflict(w.sponsor, false)
	x := w.newPayer(500 * time.Millisecond)
	r := signed(t, w.layout, http.MethodPost, "/v1/reclaim:check", reclaimBody(x), w.f.now())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		w.f.ServeHTTP(rec, r)
		answered <- rec
	}()
	for deadline := time.Now().Add(time.Second); ; time.Sleep(time.Millisecond) {
		w.f.mu.Lock()
		_, underWay := w.f.reading[x]
		w.f.mu.Unlock()
		if underWay {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no read of x under way 1 s after its check began")
		}
	}
	w.f.Sponsor(w.sponsor, x, 1_000_000)
	if rec := <-answered; rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"reclaim":"not_now"}` {
		t.Errorf("sponsored while its check waited for its read: %d %s; want 200 {\"reclaim\":\"not_now\"}", rec.Code, rec.Body)
	}
}

// A reclaim check reads the account's payer afresh before it answers, as
// verdicts.Recheck at 49551b2f reads Pay (standing.ReadNow), here the way a
// verdict call does: a payer never read has its first read started, or
// joined while under way, and waited for, at most [billing]
// first_read_wait_ms; until it lands the check answers not_now, as when Pay
// cannot be read. With a wait of 400 ms: a payer read in 30 ms answers no;
// one read in 600 ms not_now once the whole wait is over, then, asked again
// at once, no, as the read it joins lands; a payer in Pay conflict, whose
// read never starts, not_now without a wait, though its read would take 5 s.
func TestFakeReclaimCheckReadsThePayer(t *testing.T) {
	w := newWorldWith(t, func(c *Config) { c.FirstReadWait = 400 * time.Millisecond })
	timed := func(id string) (account.Reclaim, time.Duration) {
		start := time.Now()
		return w.reclaim(t, id), time.Since(start)
	}
	if got, took := timed(w.newPayer(30 * time.Millisecond)); got != account.ReclaimNo {
		t.Errorf("a payer read in 30 ms: %q after %v; want no", got, took)
	}
	slow := w.newPayer(600 * time.Millisecond)
	if got, took := timed(slow); got != account.ReclaimNotNow || took < 400*time.Millisecond {
		t.Errorf("a payer read in 600 ms: %q after %v; want not_now, after the 400 ms wait", got, took)
	}
	if got, took := timed(slow); got != account.ReclaimNo {
		t.Errorf("asked again while its read is under way: %q after %v; want no", got, took)
	}
	conflict := w.newPayer(5 * time.Second)
	w.f.SetPayConflict(conflict, true)
	if got, took := timed(conflict); got != account.ReclaimNotNow || took >= 400*time.Millisecond {
		t.Errorf("a payer in Pay conflict, read in 5 s: %q after %v; want not_now, within the 400 ms wait", got, took)
	}
}

// An account is past its reclaim_at from reclaim_at on, by the fake's
// clock: one reclaimable now answers yes, one reclaimable a second from now
// no, then yes once the clock moves a second on.
func TestFakeReclaimAtOnTheFakesClock(t *testing.T) {
	w := newWorld(t)
	now := w.nowUnix()
	w.f.SetSuspension(w.a, now-10, now)
	if got := w.reclaim(t, w.a); got != account.ReclaimYes {
		t.Errorf("reclaimable now: %q; want yes", got)
	}
	w.f.SetSuspension(w.a, now-10, now+1)
	if got := w.reclaim(t, w.a); got != account.ReclaimNo {
		t.Errorf("reclaimable a second from now: %q; want no", got)
	}
	w.advance(time.Second)
	if got := w.reclaim(t, w.a); got != account.ReclaimYes {
		t.Errorf("the clock a second on: %q; want yes", got)
	}
}

// SetSuspension and SetReclaim panic on a test's mistake, as the other
// controls do, changing nothing: an unknown account, or a principal's id; a
// time below 0, or a clock half set, one time 0 and not the other; an
// answer none of yes, no and not_now, nor "".
func TestFakeReclaimControlsPanicOnMistakes(t *testing.T) {
	w := newWorld(t)
	for name, control := range map[string]func(){
		"an unknown account's clock":       func() { w.f.SetSuspension("nope", 1, 2) },
		"a principal's clock":              func() { w.f.SetSuspension(w.p, 1, 2) },
		"unpaid since -1":                  func() { w.f.SetSuspension(w.a, -1, 2) },
		"reclaimable at -1":                func() { w.f.SetSuspension(w.a, 1, -1) },
		"unpaid since 0, reclaimable at 2": func() { w.f.SetSuspension(w.a, 0, 2) },
		"unpaid since 1, reclaimable at 0": func() { w.f.SetSuspension(w.a, 1, 0) },
		"an unknown account's answer":      func() { w.f.SetReclaim("nope", account.ReclaimYes) },
		"a principal's answer":             func() { w.f.SetReclaim(w.p, account.ReclaimYes) },
		"an answer of maybe":               func() { w.f.SetReclaim(w.a, "maybe") },
		"an answer of YES":                 func() { w.f.SetReclaim(w.a, "YES") },
	} {
		if !panics(control) {
			t.Errorf("%s: no panic", name)
		}
	}
	w.f.mu.Lock()
	clocks, answers := len(w.f.clocks), len(w.f.reclaims)
	w.f.mu.Unlock()
	if got := w.reclaim(t, w.a); got != account.ReclaimNo || clocks != 0 || answers != 0 || w.f.Head() != 0 {
		t.Errorf("after the refused controls: %q, %d clocks, %d answers set, head %d; want no, none, none, head 0", got,
			clocks, answers, w.f.Head())
	}
}
