package accountfake

import (
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// world is a fake of DefaultConfig on a test clock standing at 1 800 057 600
// (2027-01-16, a UTC midnight), moved only by advance, with three product
// keys: the layout's (lookup), billing's (lookup and usage) and
// billingUsageOnly (usage alone). In it: an org a of 10 USD; its admin p,
// whose storage key k is at keyAddr; its service principal svc; p2, an
// admin of another org, with its storage key k2; and a sponsor, an org of
// 50 USD.
type world struct {
	f                                 *Fake
	a, p, k, k2, p2, svc, sponsor     string
	layout, billing, billingUsageOnly *ecdsa.PrivateKey
	keyAddr                           common.Address
	clock                             *atomic.Int64 // the fake's clock, in unix nanoseconds
}

func newWorld(t *testing.T) world { return newWorldWith(t, nil) }

// newWorldWith is newWorld, its config changed by change, if not nil,
// before the fake is made.
func newWorldWith(t *testing.T, change func(*Config)) world {
	t.Helper()
	w := world{layout: newKey(t), billing: newKey(t), billingUsageOnly: newKey(t), keyAddr: addr(newKey(t)),
		clock: new(atomic.Int64)}
	w.clock.Store(time.Unix(1_800_057_600, 0).UnixNano())
	cfg := DefaultConfig()
	cfg.Keys = []ProductKey{
		{Name: "layout", Address: addr(w.layout), Scopes: []string{account.ScopeLookup}},
		{Name: "billing", Address: addr(w.billing), Scopes: []string{account.ScopeLookup, account.ScopeUsage}},
		{Name: "billing-usage-only", Address: addr(w.billingUsageOnly), Scopes: []string{account.ScopeUsage}},
	}
	clock := w.clock
	cfg.Now = func() time.Time { return time.Unix(0, clock.Load()) }
	if change != nil {
		change(&cfg)
	}
	w.f = New(cfg)
	w.a = w.f.Account("org")
	w.p = w.f.Principal(w.a, "member", "admin")
	w.k = w.f.Key(w.p, w.keyAddr, "storage")
	w.svc = w.f.Principal(w.a, "service", "")
	w.p2 = w.f.Principal(w.f.Account("org"), "member", "admin")
	w.k2 = w.f.Key(w.p2, addr(newKey(t)), "storage")
	w.sponsor = w.f.Account("org")
	w.f.SetBalance(w.a, 10_000_000)
	w.f.SetBalance(w.sponsor, 50_000_000)
	return w
}

// advance moves the fake's clock d on.
func (w world) advance(d time.Duration) { w.clock.Add(int64(d)) }

// keyBundle is the bundle the layout's key lookup of k answers: (a, p, k)'s.
func (w world) keyBundle(t *testing.T) account.Bundle {
	t.Helper()
	var got keyAnswer
	if status := call(t, w.f, w.layout, http.MethodGet, "/v1/keys/"+w.keyAddr.Hex(), "", &got); status != http.StatusOK {
		t.Fatalf("key lookup: %d", status)
	}
	return got.Bundle
}

// accountEntry is the entry the layout's account lookup of a answers: its
// verdict is the entry (a) alone's.
func (w world) accountEntry(t *testing.T) account.Entry {
	t.Helper()
	var got accountsAnswer
	if status := call(t, w.f, w.layout, http.MethodPost, "/v1/accounts:lookup", idsBody(w.a), &got); status != http.StatusOK ||
		len(got.Accounts) != 1 {
		t.Fatalf("account lookup: %d %+v", status, got)
	}
	return got.Accounts[0]
}

// verdictsAnswer is a verdicts call's answer.
type verdictsAnswer struct {
	Verdicts []account.Verdict `json:"verdicts"`
	Cursor   account.Cursor    `json:"cursor"`
}

// verdicts are the verdicts the layout's POST /v1/verdicts answers for
// entries.
func (w world) verdicts(t *testing.T, entries ...account.VerdictEntry) []account.Verdict {
	t.Helper()
	var got verdictsAnswer
	if status := call(t, w.f, w.layout, http.MethodPost, "/v1/verdicts", entriesBody(entries...), &got); status != http.StatusOK {
		t.Fatalf("verdicts: %d", status)
	}
	return got.Verdicts
}

// entriesBody is a verdicts call's body naming entries.
func entriesBody(entries ...account.VerdictEntry) string {
	b, _ := json.Marshal(map[string][]account.VerdictEntry{"entries": entries})
	return string(b)
}

// entries are n entries, each naming an account the fake does not know.
func entries(n int) []account.VerdictEntry {
	out := make([]account.VerdictEntry, n)
	for i := range out {
		out[i].AccountID = fmt.Sprintf("0193a8f0-6c1e-7a00-8000-%012x", i)
	}
	return out
}

// unknownAccount is an account the fake does not know, verdicts.json's.
const unknownAccount = "0193a8f0-6c1e-7a00-8000-0000000000ff"

// monthEnd is when the UTC month holding now ends: the next one's start.
func monthEnd(now time.Time) int64 {
	u := now.UTC()
	return time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC).Unix()
}

// js is v in JSON, as the fake answers it: a verdict's scopes, readable.
func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// The verdict of (a, p, k), as the key lookup answers it, is the first stop
// in precedence order, as verdicts.compute at 49551b2f has it, else serve:
// closed for an account closing or closed, sponsor_ending for a sponsorship
// handed back, sponsor_cap for a sponsor's cap spent, pay_conflict for a
// payer in Pay conflict, no_funds for a live balance of 0 or below, then a
// budget spent at the account, the principal and the key. Each case pits a
// stop against the next; while sponsored, the sponsor's money counts, not
// the account's balance or its Pay conflict. A stop allows nothing; its
// resets_at is a budget's reset, the next UTC month's start (2027-02-01) for
// a cap, which the fake never renews, or 0 for a lifetime budget's and a
// stop that does not lift by itself.
func TestFakeVerdictPrecedence(t *testing.T) {
	const later = 1_800_086_400 // 08:00 that day
	for name, tc := range map[string]struct {
		act    func(w world)
		reason string // "" to serve
		resets int64
	}{
		"funded":                 {func(w world) {}, "", 0},
		"a balance of 0":         {func(w world) { w.f.SetBalance(w.a, 0) }, account.ReasonNoFunds, 0},
		"a balance below 0":      {func(w world) { w.f.SetBalance(w.a, -1) }, account.ReasonNoFunds, 0},
		"in pay conflict":        {func(w world) { w.f.SetPayConflict(w.a, true) }, account.ReasonPayConflict, 0},
		"a pay conflict cleared": {func(w world) { w.f.SetPayConflict(w.a, true); w.f.SetPayConflict(w.a, false) }, "", 0},
		"a balance of 0, in pay conflict": {func(w world) { w.f.SetBalance(w.a, 0); w.f.SetPayConflict(w.a, true) },
			account.ReasonPayConflict, 0},
		"in pay conflict, the account closing": {func(w world) { w.f.SetPayConflict(w.a, true); w.f.SetAccountStatus(w.a, "closing") },
			account.ReasonClosed, 0},
		"the account closed":        {func(w world) { w.f.SetAccountStatus(w.a, "closed") }, account.ReasonClosed, 0},
		"sponsored with a cap of 0": {func(w world) { w.f.Sponsor(w.sponsor, w.a, 0) }, account.ReasonSponsorCap, 1_801_440_000},
		"sponsored with 5 USD, handed back": {func(w world) { w.f.HandBack(w.f.Sponsor(w.sponsor, w.a, 5_000_000)) },
			account.ReasonSponsorEnding, 0},
		"a cap of 0, handed back": {func(w world) { w.f.HandBack(w.f.Sponsor(w.sponsor, w.a, 0)) }, account.ReasonSponsorEnding, 0},
		"handed back, the account closing": {func(w world) {
			w.f.HandBack(w.f.Sponsor(w.sponsor, w.a, 5_000_000))
			w.f.SetAccountStatus(w.a, "closing")
		}, account.ReasonClosed, 0},
		"a cap of 0, the account closing": {func(w world) { w.f.Sponsor(w.sponsor, w.a, 0); w.f.SetAccountStatus(w.a, "closing") },
			account.ReasonClosed, 0},
		"a cap of 0, the sponsor in pay conflict": {func(w world) { w.f.Sponsor(w.sponsor, w.a, 0); w.f.SetPayConflict(w.sponsor, true) },
			account.ReasonSponsorCap, 1_801_440_000},
		"sponsored, the account in pay conflict at 0": {func(w world) {
			w.f.Sponsor(w.sponsor, w.a, 5_000_000)
			w.f.SetBalance(w.a, 0)
			w.f.SetPayConflict(w.a, true)
		}, "", 0},
		"sponsored, the sponsor in pay conflict": {func(w world) { w.f.Sponsor(w.sponsor, w.a, 5_000_000); w.f.SetPayConflict(w.sponsor, true) },
			account.ReasonPayConflict, 0},
		"sponsored, the sponsor at 0": {func(w world) { w.f.Sponsor(w.sponsor, w.a, 5_000_000); w.f.SetBalance(w.sponsor, 0) },
			account.ReasonNoFunds, 0},
		"a balance of 0, an account budget of 0": {func(w world) { w.f.SetBalance(w.a, 0); w.f.SetBudget(LevelAccount, w.a, 0, later) },
			account.ReasonNoFunds, 0},
		"a key budget of 0":    {func(w world) { w.f.SetBudget(LevelKey, w.k, 0, later) }, account.ReasonKeyBudget, later},
		"a key budget unspent": {func(w world) { w.f.SetBudget(LevelKey, w.k, 1, later) }, "", 0},
		"principal and key budgets of 0": {func(w world) { w.f.SetBudget(LevelKey, w.k, 0, 1); w.f.SetBudget(LevelPrincipal, w.p, 0, later) },
			account.ReasonPrincipalBudget, later},
		"a key budget of 0 resetting 1, a lifetime account budget of 0": {func(w world) {
			w.f.SetBudget(LevelKey, w.k, 0, 1)
			w.f.SetBudget(LevelAccount, w.a, 0, 0)
		}, account.ReasonAccountBudget, 0},
		"principal and account budgets of 0": {func(w world) {
			w.f.SetBudget(LevelPrincipal, w.p, 0, 1)
			w.f.SetBudget(LevelAccount, w.a, 0, later)
		}, account.ReasonAccountBudget, later},
	} {
		w := newWorld(t)
		tc.act(w)
		v := w.keyBundle(t).Verdict
		want := account.VerdictStop
		if tc.reason == "" {
			want = account.VerdictServe
		}
		if v.Verdict != want || v.Reason != tc.reason || v.ResetsAt != tc.resets || v.Stop() != (v.AllowanceMicros == 0) {
			t.Errorf("%s: %s %q resetting %d, allowance %d; want %s %q resetting %d, an allowance only to serve",
				name, v.Verdict, v.Reason, v.ResetsAt, v.AllowanceMicros, want, tc.reason, tc.resets)
		}
	}
}

// A verdict counts its scopes, as verdicts.remainders at 49551b2f has them,
// each with what is left in it: the payer, the account or the sponsor paying
// for it, its share (allowance_share) of its live balance, truncated, never
// below 0; the sponsorship, while a sponsor pays, what is left of its cap;
// the account, and its principal and key when they are the account's, each
// with what is left of its budget, unbounded (no left_micros) without one:
// another account's principal or key counts for nothing, its budget
// included. The allowance is the least left among the bounded scopes, and
// the verdict carries its payer's live balance and recurring cost.
func TestFakeScopes(t *testing.T) {
	w := newWorld(t)
	w.f.SetBudget(LevelKey, w.k, 400_000, 1_800_086_400)
	w.f.SetRecurring(w.a, 1_250_000)
	v := w.keyBundle(t).Verdict
	want := account.Scopes{Payer: &account.Scope{ID: w.a, LeftMicros: ptr(10_000_000)}, Account: &account.Scope{ID: w.a},
		Principal: &account.Scope{ID: w.p}, Key: &account.Scope{ID: w.k, LeftMicros: ptr(400_000)}}
	if !reflect.DeepEqual(v.Scopes, want) || v.AllowanceMicros != 400_000 || v.PayerID != w.a || v.LiveMicros != 10_000_000 ||
		v.RecurringMicros != 1_250_000 {
		t.Errorf("scopes %s, allowance %d, payer %s, live %d, recurring %d; want %s, 400000, %s, 10000000, 1250000",
			js(v.Scopes), v.AllowanceMicros, v.PayerID, v.LiveMicros, v.RecurringMicros, js(want), w.a)
	}
	w.f.SetBudget(LevelAccount, w.a, 200_000, 0)
	w.f.SetBudget(LevelPrincipal, w.p, 300_000, 0)
	w.f.SetBudget(LevelKey, w.k, 250_000, 0) // replacing the key's
	want.Account.LeftMicros, want.Principal.LeftMicros, want.Key.LeftMicros = ptr(200_000), ptr(300_000), ptr(250_000)
	if v = w.keyBundle(t).Verdict; !reflect.DeepEqual(v.Scopes, want) || v.AllowanceMicros != 200_000 {
		t.Errorf("budgets at each level: scopes %s, allowance %d; want %s, 200000", js(v.Scopes), v.AllowanceMicros, js(want))
	}
	w.f.SetBudget(LevelPrincipal, w.p, 100_000, 0)
	if v = w.keyBundle(t).Verdict; *v.Scopes.Principal.LeftMicros != 100_000 || v.AllowanceMicros != 100_000 {
		t.Errorf("the principal's budget lowered: principal left %d, allowance %d; want 100000, 100000",
			*v.Scopes.Principal.LeftMicros, v.AllowanceMicros)
	}
	w.f.SetBalance(w.a, -1)
	if v = w.keyBundle(t).Verdict; *v.Scopes.Payer.LeftMicros != 0 || v.LiveMicros != -1 {
		t.Errorf("a balance of -1: payer left %d, live %d; want 0, -1", *v.Scopes.Payer.LeftMicros, v.LiveMicros)
	}
	s := newWorld(t)
	s.f.SetBudget(LevelKey, s.k, 400_000, 1_800_086_400)
	sp := s.f.Sponsor(s.sponsor, s.a, 3_000_000)
	s.f.SetRecurring(s.sponsor, 864_000)
	v = s.accountEntry(t).Verdict
	want = account.Scopes{Payer: &account.Scope{ID: s.sponsor, LeftMicros: ptr(50_000_000)},
		Sponsorship: &account.Scope{ID: sp, LeftMicros: ptr(3_000_000)}, Account: &account.Scope{ID: s.a}}
	if !reflect.DeepEqual(v.Scopes, want) || v.AllowanceMicros != 3_000_000 || v.PayerID != s.sponsor ||
		v.LiveMicros != 50_000_000 || v.RecurringMicros != 864_000 {
		t.Errorf("the entry (a) sponsored: scopes %s, allowance %d, payer %s, live %d, recurring %d; want %s, 3000000, %s, "+
			"50000000, 864000", js(v.Scopes), v.AllowanceMicros, v.PayerID, v.LiveMicros, v.RecurringMicros, js(want), s.sponsor)
	}
	o := newWorld(t)
	o.f.SetBudget(LevelPrincipal, o.p2, 0, 0)
	o.f.SetBudget(LevelKey, o.k2, 0, 0)
	got := o.verdicts(t, account.VerdictEntry{AccountID: o.a, PrincipalID: o.p2, KeyID: o.k2},
		account.VerdictEntry{AccountID: o.a, PrincipalID: o.p, KeyID: o.k2})
	want = account.Scopes{Payer: &account.Scope{ID: o.a, LeftMicros: ptr(10_000_000)}, Account: &account.Scope{ID: o.a}}
	if !reflect.DeepEqual(got[0].Scopes, want) || got[0].Stop() {
		t.Errorf("(a, p2, k2), both another account's: %s %q, scopes %s; want to serve, %s", got[0].Verdict, got[0].Reason,
			js(got[0].Scopes), js(want))
	}
	want.Principal = &account.Scope{ID: o.p}
	if !reflect.DeepEqual(got[1].Scopes, want) || got[1].Stop() {
		t.Errorf("(a, p, k2), k2 another account's: %s %q, scopes %s; want to serve, %s", got[1].Verdict, got[1].Reason,
			js(got[1].Scopes), js(want))
	}
	half := newWorldWith(t, func(c *Config) { c.AllowanceShare = 0.5 })
	half.f.SetBalance(half.a, 10_000_001)
	if v = half.keyBundle(t).Verdict; *v.Scopes.Payer.LeftMicros != 5_000_000 || v.LiveMicros != 10_000_001 ||
		v.AllowanceMicros != 5_000_000 {
		t.Errorf("a share of 0.5 of 10000001: payer left %d, live %d, allowance %d; want 5000000, 10000001, 5000000",
			*v.Scopes.Payer.LeftMicros, v.LiveMicros, v.AllowanceMicros)
	}
}

// The money controls panic on a test's mistake, as the identity controls
// do, changing nothing: a payer that is no account, a recurring cost below
// 0, a budget of an unknown scope, below 0 or resetting before 1970, a
// sponsorship of or by an unknown account, of itself or capped below 0, an
// unknown sponsorship handed back or ended.
func TestFakeMoneyControlsPanicOnMistakes(t *testing.T) {
	w := newWorld(t)
	for name, control := range map[string]func(){
		"an unknown payer's balance":         func() { w.f.SetBalance("nope", 1) },
		"a principal's balance":              func() { w.f.SetBalance(w.p, 1) },
		"an unknown payer's recurring":       func() { w.f.SetRecurring("nope", 1) },
		"a recurring cost below 0":           func() { w.f.SetRecurring(w.a, -1) },
		"an unknown payer in conflict":       func() { w.f.SetPayConflict("nope", true) },
		"a budget at an unknown level":       func() { w.f.SetBudget("org", w.a, 0, 0) },
		"an unknown account's budget":        func() { w.f.SetBudget(LevelAccount, "nope", 0, 0) },
		"an unknown principal's budget":      func() { w.f.SetBudget(LevelPrincipal, "nope", 0, 0) },
		"an unknown key's budget":            func() { w.f.SetBudget(LevelKey, "nope", 0, 0) },
		"a key's budget at a principal":      func() { w.f.SetBudget(LevelPrincipal, w.k, 0, 0) },
		"a budget below 0":                   func() { w.f.SetBudget(LevelKey, w.k, -1, 0) },
		"a budget resetting below 0":         func() { w.f.SetBudget(LevelKey, w.k, 0, -1) },
		"an unknown sponsor":                 func() { w.f.Sponsor("nope", w.a, 1) },
		"an unknown beneficiary":             func() { w.f.Sponsor(w.sponsor, "nope", 1) },
		"an account sponsoring itself":       func() { w.f.Sponsor(w.a, w.a, 1) },
		"a cap below 0":                      func() { w.f.Sponsor(w.sponsor, w.a, -1) },
		"an unknown sponsorship handed back": func() { w.f.HandBack("nope") },
		"an unknown sponsorship ended":       func() { w.f.EndSponsorship("nope") },
	} {
		if !panics(control) {
			t.Errorf("%s: no panic", name)
		}
	}
	if v := w.keyBundle(t).Verdict; v.Stop() || v.PayerID != w.a || v.LiveMicros != 10_000_000 || v.RecurringMicros != 0 ||
		w.f.Head() != 0 {
		t.Errorf("after the refused controls: %s %q, payer %s, live %d, recurring %d, head %d; want to serve, %s, 10000000, 0, 0",
			v.Verdict, v.Reason, v.PayerID, v.LiveMicros, v.RecurringMicros, w.f.Head(), w.a)
	}
}

// Sponsor makes the sponsor its beneficiary's payer at once, as an offer the
// service accepts: a new sponsorship, its id a UUID, and an account event
// about the beneficiary, whose payer changed. A beneficiary sponsored
// already is refused, by any sponsor. A cap spent stops the beneficiary's
// verdicts with sponsor_cap, resets_at the start of the UTC month after the
// fake's clock: the fake never renews the cap, so at that start the stop
// stands, resets_at a month on. HandBack hands an active sponsorship back:
// the sponsor still pays, its payer unchanged, so no event, while the
// beneficiary's verdicts stop with sponsor_ending. EndSponsorship ends one
// active or handing back: the account pays for itself again, an account
// event about it, and may be sponsored anew. A sponsorship is handed back,
// or ended, once.
func TestFakeSponsorships(t *testing.T) {
	w := newWorld(t)
	other := w.f.Account("org")
	sp := w.f.Sponsor(w.sponsor, w.a, 0)
	w.f.mu.Lock()
	last := w.f.events[len(w.f.events)-1]
	w.f.mu.Unlock()
	if want := (account.Event{Seq: 1, Kind: account.KindAccount, ID: w.a, At: 1_800_057_600}); !uuidV4.MatchString(sp) || last != want {
		t.Errorf("Sponsor: id %q, last event %+v; want a UUID, %+v", sp, last, want)
	}
	if refused := panics(func() { w.f.Sponsor(other, w.a, 1) }); !refused || w.f.Head() != 1 {
		t.Errorf("a second sponsor of a: refused %v, head %d; want refused, head 1", refused, w.f.Head())
	}
	for _, tc := range []struct{ at, resets int64 }{
		{1_800_057_600, 1_801_440_000}, // 2027-01-16: February's start
		{1_801_439_999, 1_801_440_000}, // January's last second
		{1_801_440_000, 1_803_859_200}, // February's start: March's
	} {
		w.advance(time.Unix(tc.at, 0).Sub(w.f.now()))
		if v := w.keyBundle(t).Verdict; v.Reason != account.ReasonSponsorCap || v.ResetsAt != tc.resets ||
			tc.resets != monthEnd(w.f.now()) {
			t.Errorf("at %d: %q resetting %d; want sponsor_cap resetting %d (monthEnd %d)", tc.at, v.Reason, v.ResetsAt, tc.resets,
				monthEnd(w.f.now()))
		}
	}
	w = newWorld(t)
	sp = w.f.Sponsor(w.sponsor, w.a, 5_000_000)
	w.f.HandBack(sp)
	if v := w.keyBundle(t).Verdict; v.Reason != account.ReasonSponsorEnding || v.PayerID != w.sponsor || w.f.Head() != 1 {
		t.Errorf("handed back: %q, payer %s, head %d; want sponsor_ending, %s, 1", v.Reason, v.PayerID, w.f.Head(), w.sponsor)
	}
	if !panics(func() { w.f.HandBack(sp) }) {
		t.Error("a sponsorship handed back twice: taken")
	}
	w.f.EndSponsorship(sp)
	w.f.mu.Lock()
	endEvent := w.f.events[1] // the one EndSponsorship kept; the verdict event of (a, p, k) turning follows
	w.f.mu.Unlock()
	if v := w.keyBundle(t).Verdict; v.Stop() || v.PayerID != w.a || v.Scopes.Sponsorship != nil ||
		endEvent != (account.Event{Seq: 2, Kind: account.KindAccount, ID: w.a, At: 1_800_057_600}) {
		t.Errorf("ended: %s %q, payer %s, sponsorship %s, its event %+v; want to serve, %s, none, an account event about a",
			v.Verdict, v.Reason, v.PayerID, js(v.Scopes.Sponsorship), endEvent, w.a)
	}
	if !panics(func() { w.f.HandBack(sp) }) || !panics(func() { w.f.EndSponsorship(sp) }) {
		t.Error("a sponsorship ended, then handed back or ended: taken")
	}
	again := w.f.Sponsor(w.sponsor, w.a, 1)
	if again == sp || w.keyBundle(t).Verdict.PayerID != w.sponsor {
		t.Errorf("sponsored anew: %s, the old sponsorship %s; want a new one, paying", again, sp)
	}
	head := w.f.Head()
	w.f.EndSponsorship(again) // active, never handed back
	w.f.mu.Lock()
	ended := slices.Clone(w.f.events[head:])
	w.f.mu.Unlock()
	if v := w.keyBundle(t).Verdict; v.PayerID != w.a || v.Scopes.Sponsorship != nil || len(ended) == 0 ||
		ended[0].Kind != account.KindAccount || ended[0].ID != w.a {
		t.Errorf("an active sponsorship ended: payer %s, sponsorship %s, events %+v; want %s, none, an account event about a first",
			v.PayerID, js(v.Scopes.Sponsorship), ended, w.a)
	}
}

// POST /v1/verdicts answers the fresh verdicts of its entries in order, as
// productapi.verdicts at 49551b2f does, with the cursor read before them: an
// unknown account's is its entry and error not_found alone, which is not
// Found; none is []. An account_id that is not a UUID, or a principal_id or
// key_id set to one that is not, is 400 bad_request; more entries than
// [lookup] max_verdicts (100) 400 too_many_entries, 100 not; a key without
// lookup 403 missing_scope. A key lookup's verdict is (a, p, k)'s, the same,
// and serves.
func TestFakeVerdictsRoute(t *testing.T) {
	w := newWorld(t)
	w.f.SetEmailBound(w.a, true) // an event: a cursor above 0
	own, alone := account.VerdictEntry{AccountID: w.a, PrincipalID: w.p, KeyID: w.k}, account.VerdictEntry{AccountID: w.a}
	unknown := account.VerdictEntry{AccountID: unknownAccount}
	var got verdictsAnswer
	if status := call(t, w.f, w.layout, http.MethodPost, "/v1/verdicts", entriesBody(unknown, own, alone, own), &got); status != http.StatusOK ||
		len(got.Verdicts) != 4 || got.Cursor != 1 || got.Cursor != w.f.Head() {
		t.Fatalf("verdicts of [unknown, own, alone, own]: %d, %d verdicts, cursor %d; want 200, 4, %d", status,
			len(got.Verdicts), got.Cursor, w.f.Head())
	}
	if v := got.Verdicts[0]; !reflect.DeepEqual(v, account.Verdict{VerdictEntry: unknown, Error: "not_found"}) || v.Found() {
		t.Errorf("an unknown account's verdict: %+v; want its entry and not_found alone", v)
	}
	for i, e := range []account.VerdictEntry{own, alone, own} {
		if v := got.Verdicts[i+1]; v.VerdictEntry != e || !v.Found() || v.Stop() || v.Product != "storage" {
			t.Errorf("verdict %d: %+v of %s, %s %q; want %+v of storage, serving", i+1, v.VerdictEntry, v.Product, v.Verdict,
				v.Reason, e)
		}
	}
	if v := w.keyBundle(t).Verdict; !reflect.DeepEqual(v, got.Verdicts[1]) {
		t.Errorf("the key lookup's verdict: %+v; want (a, p, k)'s, %+v", v, got.Verdicts[1])
	}
	if rec := raw(t, w.f, w.layout, http.MethodPost, "/v1/verdicts", `{"entries":[]}`); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"verdicts":[]`) {
		t.Errorf("no entries: %d %s; want 200 with []", rec.Code, rec.Body)
	}
	a := `{"entries":[{"account_id":"` + w.a + `"`
	for _, tc := range []struct {
		name, body string
		key        *ecdsa.PrivateKey
		status     int
		code       string
	}{
		{"an account_id not a UUID", `{"entries":[{"account_id":"nope"}]}`, w.layout, http.StatusBadRequest, "bad_request"},
		{"a dash missing", strings.Replace(entriesBody(alone), "-", "0", 1), w.layout, http.StatusBadRequest, "bad_request"},
		{"a digit not hex", entriesBody(account.VerdictEntry{AccountID: "g" + w.a[1:]}), w.layout, http.StatusBadRequest, "bad_request"},
		{"a principal_id not a UUID", a + `,"principal_id":"nope"}]}`, w.layout, http.StatusBadRequest, "bad_request"},
		{"a key_id not a UUID", a + `,"key_id":"nope"}]}`, w.layout, http.StatusBadRequest, "bad_request"},
		{"101 entries", entriesBody(entries(101)...), w.layout, http.StatusBadRequest, "too_many_entries"},
		{"a key without lookup", entriesBody(own), w.billingUsageOnly, http.StatusForbidden, "missing_scope"},
	} {
		if rec := raw(t, w.f, tc.key, http.MethodPost, "/v1/verdicts", tc.body); rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("%s: %d %.200s; want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	if all := w.verdicts(t, entries(100)...); len(all) != 100 || all[99].Error != "not_found" {
		t.Errorf("100 unknown accounts: %d verdicts; want 100, each not_found", len(all))
	}
}

// Every answer that carries a verdict records its entry as asked, as the
// service keeps each verdict it gives (verdicts.Fresh), for the feed's
// verdict events: the entry as named, with the reason given ("" to serve)
// and the fake's clock. So are a key lookup's (a, p, k), a principal
// lookup's (a, svc), an account lookup's (a) and the entries of POST
// /v1/verdicts, another account's principal and key as named; not an
// unknown account's. An entry asked again keeps its latest answer; one
// whose verdict a change turned keeps the reason it turned to, and when it
// was last given.
func TestFakeRecordsTheEntriesAsked(t *testing.T) {
	w := newWorld(t)
	w.keyBundle(t)
	var principals principalsAnswer
	if status := call(t, w.f, w.layout, http.MethodPost, "/v1/principals:lookup", idsBody(w.svc), &principals); status != http.StatusOK {
		t.Fatalf("principal lookup: %d", status)
	}
	w.accountEntry(t)
	w.f.SetBalance(w.a, 0)
	w.advance(time.Minute)
	own := account.VerdictEntry{AccountID: w.a, PrincipalID: w.p, KeyID: w.k}
	foreign := account.VerdictEntry{AccountID: w.a, PrincipalID: w.p2, KeyID: w.k2}
	w.verdicts(t, foreign, account.VerdictEntry{AccountID: unknownAccount}, own)
	w.f.mu.Lock()
	got := maps.Clone(w.f.asked)
	w.f.mu.Unlock()
	const at = 1_800_057_600
	want := map[account.VerdictEntry]askedRow{
		own:                                  {account.ReasonNoFunds, at + 60},
		{AccountID: w.a, PrincipalID: w.svc}: {account.ReasonNoFunds, at},
		{AccountID: w.a}:                     {account.ReasonNoFunds, at},
		foreign:                              {account.ReasonNoFunds, at + 60},
	}
	if !maps.Equal(got, want) {
		t.Errorf("asked: %+v; want %+v", got, want)
	}
}
