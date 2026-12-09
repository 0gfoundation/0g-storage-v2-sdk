package accountfake

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// waitEvent is the first event of kind about id on the feed, as the
// layout's key reads it from the start, waiting up to timeout for it to
// come; the test fails without one.
func (w world) waitEvent(t *testing.T, kind, id string, timeout time.Duration) account.Event {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var after account.Cursor
	for {
		events, cursor := w.feedCursorWait(t, w.layout, after, max(time.Until(deadline).Milliseconds(), 0))
		for _, e := range events {
			if e.Kind == kind && e.ID == id {
				return e
			}
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("no %s event about %s within %v", kind, id, timeout)
		}
		after = cursor
	}
}

// ownEntry is the entry of the account id by itself, of no principal and no
// key.
func ownEntry(id string) account.VerdictEntry { return account.VerdictEntry{AccountID: id} }

// verdictOf is the verdict the layout's POST /v1/verdicts answers for e
// alone.
func (w world) verdictOf(t *testing.T, e account.VerdictEntry) account.Verdict {
	t.Helper()
	got := w.verdicts(t, e)
	if len(got) != 1 {
		t.Fatalf("the verdicts of %+v: %d; want 1", e, len(got))
	}
	return got[0]
}

// newPayer is a new org of 1 USD whose first balance read takes d.
func (w world) newPayer(d time.Duration) string {
	a := w.f.Account("org")
	w.f.SetBalance(a, 1_000_000)
	w.f.SetReadDelay(a, d)
	return a
}

// A payer starts unread: the first call needing a verdict it pays for
// starts its balance read from Pay and waits for it, at most [billing]
// first_read_wait_ms (products.md, Verdicts). With a wait of 300 ms, a
// payer of 1 USD whose read takes 90 ms serves, answered once the read
// lands; one whose read takes 900 ms stops with no_funds and a live balance
// of 0, answered as the wait ends while its read goes on, and the verdict
// the read turns as it lands comes as a serving verdict event; asked
// again, it serves. The bounds leave a loaded runner 200 ms at least.
func TestFakeFirstReadWait(t *testing.T) {
	w := newWorldWith(t, func(c *Config) { c.FirstReadWait = 300 * time.Millisecond })
	quick, slow := w.newPayer(90*time.Millisecond), w.newPayer(900*time.Millisecond)
	start := time.Now()
	v, took := w.verdictOf(t, ownEntry(quick)), time.Since(start)
	if v.Stop() || v.LiveMicros != 1_000_000 || took < 90*time.Millisecond || took >= 300*time.Millisecond {
		t.Errorf("a payer of 1 USD read in 90 ms: %s %q, live %d, after %v; want to serve, live 1000000, after 90 to 300 ms",
			v.Verdict, v.Reason, v.LiveMicros, took)
	}
	start = time.Now()
	v, took = w.verdictOf(t, ownEntry(slow)), time.Since(start)
	if v.Reason != account.ReasonNoFunds || v.LiveMicros != 0 || took < 300*time.Millisecond || took >= 750*time.Millisecond {
		t.Errorf("a payer of 1 USD read in 900 ms: %s %q, live %d, after %v; want no_funds, live 0, after 300 to 750 ms",
			v.Verdict, v.Reason, v.LiveMicros, took)
	}
	if e := w.waitEvent(t, account.KindVerdict, slow, 3*time.Second); e.Verdict == nil || e.Verdict.Stop() ||
		e.Verdict.LiveMicros != 1_000_000 || e.Verdict.VerdictEntry != ownEntry(slow) {
		t.Errorf("its read landed: a verdict event %s; want its own entry's, serving with live 1000000", js(e.Verdict))
	}
	if v = w.verdictOf(t, ownEntry(slow)); v.Stop() || v.LiveMicros != 1_000_000 {
		t.Errorf("asked again: %s %q, live %d; want to serve, live 1000000", v.Verdict, v.Reason, v.LiveMicros)
	}
}

// A lookup's verdict and a report's wait for their payers' first reads as
// POST /v1/verdicts does (products.md: every lookup does, and a usage
// report's verdicts are computed the same way): a key, a principal and an
// account lookup, and a report, each of a new org of 1 USD whose read takes
// 30 ms, answer its verdict serving, once the read lands.
func TestFakeEveryVerdictWaitsForTheFirstRead(t *testing.T) {
	w := newWorld(t)
	for name, verdict := range map[string]func(a, p string, at common.Address) account.Verdict{
		"a key lookup": func(_, _ string, at common.Address) account.Verdict {
			var got keyAnswer
			if status := call(t, w.f, w.layout, http.MethodGet, "/v1/keys/"+at.Hex(), "", &got); status != http.StatusOK {
				t.Fatalf("key lookup: %d", status)
			}
			return got.Verdict
		},
		"a principal lookup": func(_, p string, _ common.Address) account.Verdict {
			var got principalsAnswer
			if status := call(t, w.f, w.layout, http.MethodPost, "/v1/principals:lookup", idsBody(p), &got); status != http.StatusOK ||
				len(got.Principals) != 1 {
				t.Fatalf("principal lookup: %d %+v", status, got)
			}
			return got.Principals[0].Verdict
		},
		"an account lookup": func(a, _ string, _ common.Address) account.Verdict { return w.lookUp(t, a).Verdict },
		"a report": func(a, p string, _ common.Address) account.Verdict {
			it := w.item(day, day+3600, 1_000_000, 25_000)
			it.AccountID, it.PrincipalID = a, p
			got := w.report(t, it)
			if len(got.Verdicts) != 1 {
				t.Fatalf("report: %+v; want one verdict", got)
			}
			return got.Verdicts[0]
		},
	} {
		a := w.newPayer(30 * time.Millisecond)
		p, key := w.f.Principal(a, "member", "admin"), newKey(t)
		w.f.Key(p, addr(key), "storage")
		start := time.Now()
		if v, took := verdict(a, p, addr(key)), time.Since(start); v.Stop() || v.PayerID != a || took < 30*time.Millisecond ||
			took >= time.Second {
			t.Errorf("%s: %s %q, payer %s, after %v; want to serve, paid by the org, after 30 ms to 1 s", name, v.Verdict,
				v.Reason, v.PayerID, took)
		}
	}
}

// A call waits for its payers' first reads at most [billing]
// first_read_wait_ms in all, not each (standing.FirstReads at 49551b2f):
// with a wait of 600 ms, the verdicts of two payers read in 3 s each are
// both no_funds after 600 to 900 ms. A call made while a read is under way
// joins it: a payer read in 900 ms is no_funds after 600 to 900 ms, and
// asked again at once it serves within 600 ms, as the read it joined lands;
// a read of its own would land after its wait. The bounds leave a loaded
// runner 300 ms.
func TestFakeFirstReadsWaitInAll(t *testing.T) {
	w := newWorldWith(t, func(c *Config) { c.FirstReadWait = 600 * time.Millisecond })
	x, y := w.newPayer(3*time.Second), w.newPayer(3*time.Second)
	start := time.Now()
	got, took := w.verdicts(t, ownEntry(x), ownEntry(y)), time.Since(start)
	if len(got) != 2 || got[0].Reason != account.ReasonNoFunds || got[1].Reason != account.ReasonNoFunds ||
		took < 600*time.Millisecond || took >= 900*time.Millisecond {
		t.Errorf("two payers read in 3 s each: %s after %v; want no_funds both, after 600 to 900 ms", js(got), took)
	}
	z := w.newPayer(900 * time.Millisecond)
	start = time.Now()
	if v, took := w.verdictOf(t, ownEntry(z)), time.Since(start); v.Reason != account.ReasonNoFunds || took < 600*time.Millisecond ||
		took >= 900*time.Millisecond {
		t.Errorf("a payer read in 900 ms: %q after %v; want no_funds, after 600 to 900 ms", v.Reason, took)
	}
	start = time.Now()
	if v, took := w.verdictOf(t, ownEntry(z)), time.Since(start); v.Stop() || took >= 600*time.Millisecond {
		t.Errorf("asked again while its read is under way: %s %q after %v; want to serve, within 600 ms", v.Verdict, v.Reason, took)
	}
}

// Nothing waits for a read that does not start (standing.FirstReads at
// 49551b2f): a payer in Pay conflict is not read, so its verdict stops with
// pay_conflict at once, though its read would take 5 s; a sponsor is read
// as it sponsors, as the service's acceptance reads it afresh, so its
// beneficiary's verdict, paid by it, serves at once, though its first read
// would take 5 s. A call whose request ends stops waiting: with the wait
// of 2 s and a read of 5 s, a call ended at 50 ms is answered after 50 ms to
// 1 s.
func TestFakeFirstReadsWaitOnlyForReads(t *testing.T) {
	w := newWorld(t) // a wait of 2 s
	c := w.newPayer(5 * time.Second)
	w.f.SetPayConflict(c, true)
	start := time.Now()
	if v, took := w.verdictOf(t, ownEntry(c)), time.Since(start); v.Reason != account.ReasonPayConflict || took >= time.Second {
		t.Errorf("a payer in pay conflict: %q after %v; want pay_conflict, within 1 s", v.Reason, took)
	}
	sponsor := w.newPayer(5 * time.Second)
	w.f.Sponsor(sponsor, w.a, 1_000_000)
	start = time.Now()
	if v, took := w.verdictOf(t, ownEntry(w.a)), time.Since(start); v.Stop() || v.PayerID != sponsor || v.LiveMicros != 1_000_000 ||
		took >= time.Second {
		t.Errorf("sponsored by a new payer: %s %q, payer %s, live %d after %v; want to serve, paid by the sponsor, live 1000000, "+
			"within 1 s", v.Verdict, v.Reason, v.PayerID, v.LiveMicros, took)
	}
	r := signed(t, w.layout, http.MethodPost, "/v1/verdicts", entriesBody(ownEntry(w.newPayer(5*time.Second))), w.f.now())
	start = time.Now()
	ended, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	w.f.ServeHTTP(httptest.NewRecorder(), r.WithContext(ended))
	if took := time.Since(start); took < 50*time.Millisecond || took >= time.Second {
		t.Errorf("a call ended at 50 ms: answered after %v; want after 50 ms to 1 s", took)
	}
}

// SetReadDelay panics on a test's mistake, as the money controls do,
// changing nothing: a payer that is no account, or a delay below 0.
func TestFakeReadDelayPanicsOnMistakes(t *testing.T) {
	w := newWorld(t)
	for name, control := range map[string]func(){
		"an unknown payer": func() { w.f.SetReadDelay("nope", time.Second) },
		"a principal":      func() { w.f.SetReadDelay(w.p, time.Second) },
		"a delay below 0":  func() { w.f.SetReadDelay(w.a, -time.Nanosecond) },
	} {
		if !panics(control) {
			t.Errorf("%s: no panic", name)
		}
	}
	w.f.mu.Lock()
	delays := len(w.f.delays)
	w.f.mu.Unlock()
	if delays != 0 {
		t.Errorf("after the refused controls: %d delays; want none", delays)
	}
}

// A read under way when Restore puts back a state without its account
// lands on nothing: no payer is made for an account the restore took, and
// no read is left under way.
func TestFakeFirstReadAfterARestore(t *testing.T) {
	w := newWorldWith(t, func(c *Config) { c.FirstReadWait = 100 * time.Millisecond })
	snap := w.f.Snapshot()
	gone := w.f.Account("org")
	w.f.SetReadDelay(gone, 200*time.Millisecond)
	w.verdicts(t, ownEntry(gone))
	w.f.mu.Lock()
	underWay := len(w.f.reading)
	w.f.mu.Unlock()
	if underWay != 1 {
		t.Fatalf("a payer read in 200 ms asked for: %d reads under way; want 1", underWay)
	}
	w.f.Restore(snap)
	for deadline := time.Now().Add(time.Second); ; time.Sleep(10 * time.Millisecond) {
		w.f.mu.Lock()
		reading := len(w.f.reading)
		_, payer := w.f.payers[gone]
		w.f.mu.Unlock()
		if reading == 0 {
			if payer {
				t.Error("the read landed after the restore: a payer row for the account it took")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a read of 200 ms still under way after 1 s")
		}
	}
}
