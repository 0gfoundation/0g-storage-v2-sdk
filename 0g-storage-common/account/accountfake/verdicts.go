package accountfake

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// payerRow is a payer's money as the fake keeps it: its balance at Pay as
// last set, below 0 for a debt; the usage applied since, the applications
// numbered after since; what it pays a day for held data; whether it is in
// Pay conflict (Pay refused to link it, so it is neither read nor charged);
// and whether its balance has been read from Pay, which every payer starts
// without (startFirstReads).
type payerRow struct {
	balance, applied, since, recurring int64
	conflict, read                     bool
}

// live is the payer's live balance: its balance at Pay less the usage
// applied since it was set, once read; 0 before, so its verdicts stop with
// no_funds until its first read lands (products.md, Verdicts). The service's
// standing.Live at 49551b2f gives an unread payer 0 less what it owes: with
// usage applied before the read lands, or to a payer never read (in Pay
// conflict), the fake answers live_micros 0 and starts no reclaim clock
// where the service answers below 0 and may start one.
func (p payerRow) live() int64 {
	if !p.read {
		return 0
	}
	return p.balance - p.applied
}

// budgetRow is a budget at a scope: its limit; when a stop it makes lifts,
// 0 for a lifetime budget's, which never does; and the usage applied in its
// scope since it was set, the applications numbered after since.
type budgetRow struct{ limit, resetsAt, spent, since int64 }

// sponsorshipRow is a sponsorship in the product: its sponsor pays for its
// beneficiary's usage in the windows starting over [from, to), to 0 while
// it is active or handing back, up to its cap; spent is the usage applied
// against the cap, never renewed by the fake.
type sponsorshipRow struct {
	sponsor, beneficiary       string
	status                     string // active | handing_back | ended
	capMicros, spent, from, to int64
}

// askedRow is an entry whose verdict an answer gave: the reason last kept,
// given or computed again after a change, "" for serve; and when it was
// last given.
type askedRow struct {
	reason string
	at     int64
}

// SetBalance sets payer's balance at Pay to micros, below 0 for a debt: its
// live balance is micros less the usage applied from now on, once its first
// read has landed.
func (f *Fake) SetBalance(payer string, micros int64) {
	f.changePayer(payer, func(p *payerRow) { p.balance, p.applied, p.since = micros, 0, f.seq })
}

// SetReadDelay makes payer's first balance read take d at Pay, 0 or more,
// 0 by default: the first call needing a verdict it pays for starts the
// read and waits for it at most FirstReadWait (fresh). A read under way
// keeps the delay it started with.
func (f *Fake) SetReadDelay(payer string, d time.Duration) {
	if d < 0 {
		panic(fmt.Sprintf("accountfake: a read delay of %v", d))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustAccount(payer)
	f.delays[payer] = d
}

// startFirstReads starts the first balance reads of the payers of entries'
// accounts never read, as verdicts.firstReads and standing's
// startFirstReads at 49551b2f start them, and is those reads: each
// account's payer now (payerOf) once, unless it is read, or in Pay
// conflict, which is not read; an unknown account has none. A payer whose
// read is under way joins it; any other's read starts, taking its delay
// (SetReadDelay), and lands as land has it. The caller holds the mutex.
func (f *Fake) startFirstReads(entries []account.VerdictEntry) []<-chan struct{} {
	var reads []<-chan struct{}
	seen := map[string]bool{}
	for _, e := range entries {
		if _, ok := f.accounts[e.AccountID]; !ok {
			continue
		}
		payer := f.payerOf(e.AccountID)
		if p := f.payers[payer]; seen[payer] || p.read || p.conflict {
			continue
		}
		seen[payer] = true
		done, ok := f.reading[payer]
		if !ok {
			done = make(chan struct{})
			f.reading[payer] = done
			time.AfterFunc(f.delays[payer], func() { f.land(payer, done) })
		}
		reads = append(reads, done)
	}
	return reads
}

// waitFirstReads waits for reads to land, at most FirstReadWait in all, in
// real time, and no longer than ctx, as standing.FirstReads at 49551b2f
// waits: then it returns, and the reads go on. The caller does not hold the
// mutex.
func (f *Fake) waitFirstReads(ctx context.Context, reads []<-chan struct{}) {
	if len(reads) == 0 {
		return
	}
	out := time.NewTimer(f.cfg.FirstReadWait)
	defer out.Stop()
	for _, done := range reads {
		select {
		case <-done:
		case <-out.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// land lands payer's first read, which done names: the payer is read, its
// balance at Pay its own from then on, and the verdicts asked for are
// settled, so each one the read turns is a verdict event; then the read
// ends. A payer whose account a Restore took is left alone.
func (f *Fake) land(payer string, done chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.accounts[payer]; ok {
		p := f.payers[payer]
		p.read = true
		f.payers[payer] = p
		f.settle()
	}
	delete(f.reading, payer)
	close(done)
}

// SetRecurring sets what payer pays a day for held data, 0 or more: its
// verdicts' recurring_micros.
func (f *Fake) SetRecurring(payer string, micros int64) {
	if micros < 0 {
		panic(fmt.Sprintf("accountfake: a recurring cost of %d", micros))
	}
	f.changePayer(payer, func(p *payerRow) { p.recurring = micros })
}

// SetPayConflict sets whether payer is in Pay conflict: the verdicts it
// pays for stop with pay_conflict.
func (f *Fake) SetPayConflict(payer string, on bool) {
	f.changePayer(payer, func(p *payerRow) { p.conflict = on })
}

// changePayer runs change on the money of payer, an account, under the
// mutex, then settles the verdicts asked for; any other payer panics,
// changing nothing. No change of a payer's money is a feed event at the
// service, but a verdict it turns is.
func (f *Fake) changePayer(payer string, change func(*payerRow)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustAccount(payer)
	p := f.payers[payer]
	change(&p)
	f.payers[payer] = p
	f.settle()
}

// SetBudget sets the budget of the scope at level for id to limitMicros,
// counting the usage applied in the scope from now on; a stop it makes lifts
// at resetsAt, 0 for a lifetime budget, which never lifts by itself. The
// fake starts no new period by itself: resetsAt is only what such a stop
// says. A scope has one budget, which a second SetBudget replaces. The
// service takes a budget above 0; the fake takes 0 too, a stop reached
// without usage.
func (f *Fake) SetBudget(level Level, id string, limitMicros, resetsAt int64) {
	if limitMicros < 0 || resetsAt < 0 {
		panic(fmt.Sprintf("accountfake: a budget of %d resetting at %d", limitMicros, resetsAt))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustScope(level, id)
	f.budgets[scope{level, id}] = budgetRow{limit: limitMicros, resetsAt: resetsAt, since: f.seq}
	f.settle()
}

// Sponsor makes sponsor pay for beneficiary's usage in the product, the
// items of the windows starting from now until EndSponsorship, up to
// capMicros, and is the new sponsorship's id: active at once, its cap
// unspent, as an offer the service accepts, the sponsor's balance read
// first, whatever its read delay, as the acceptance reads it afresh. The
// beneficiary's payer becomes the sponsor: an account event about the
// beneficiary. As at the service, an account sponsors another one, not
// sponsored already; unlike the service, the fake takes a cap of 0, a stop
// reached without usage, and a sponsor whatever its funds, and never renews
// the cap: what the sponsor pays for counts against it for the
// sponsorship's life, where the service's counts a month's, so a stop's
// resets_at is only what it says.
func (f *Fake) Sponsor(sponsor, beneficiary string, capMicros int64) string {
	if capMicros < 0 || sponsor == beneficiary {
		panic(fmt.Sprintf("accountfake: %s sponsoring %s, capped at %d", sponsor, beneficiary, capMicros))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustAccount(sponsor)
	f.mustAccount(beneficiary)
	if id, _, ok := f.covering(beneficiary); ok {
		panic("accountfake: " + beneficiary + " is sponsored already, by " + id)
	}
	p := f.payers[sponsor]
	p.read = true
	f.payers[sponsor] = p
	id := newID()
	f.sponsorships[id] = sponsorshipRow{sponsor: sponsor, beneficiary: beneficiary, status: "active", capMicros: capMicros,
		from: f.now().Unix()}
	f.emit(account.KindAccount, beneficiary)
	f.settle()
	return id
}

// HandBack hands sponsorship back, as its sponsor does at the service: its
// beneficiary's verdicts stop with sponsor_ending while the sponsor still
// pays for it, so its payer does not change and no event is kept, until
// EndSponsorship. Only an active sponsorship is handed back.
func (f *Fake) HandBack(sponsorship string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sp := mustRow(f.sponsorships, "sponsorship", sponsorship)
	mustBe("the status of a sponsorship handed back", sp.status, "active")
	sp.status = "handing_back"
	f.sponsorships[sponsorship] = sp
	f.settle()
}

// EndSponsorship ends sponsorship, active or handing back: its beneficiary
// pays for itself again, from the windows starting now, an account event
// about it.
func (f *Fake) EndSponsorship(sponsorship string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sp := mustRow(f.sponsorships, "sponsorship", sponsorship)
	mustBe("the status of a sponsorship ended", sp.status, "active", "handing_back")
	sp.status, sp.to = "ended", f.now().Unix()
	f.sponsorships[sponsorship] = sp
	f.emit(account.KindAccount, sp.beneficiary)
	f.settle()
}

// covering is the sponsorship paying for accountID's usage in the product,
// active or handing back, and its id; ok is false when none does. The
// caller holds the mutex.
func (f *Fake) covering(accountID string) (string, sponsorshipRow, bool) {
	for id, sp := range f.sponsorships {
		if sp.beneficiary == accountID && sp.status != "ended" {
			return id, sp, true
		}
	}
	return "", sponsorshipRow{}, false
}

// inputs are what a verdict is computed from, as verdicts.Inputs at
// 49551b2f: whether the account is closing or closed; whether a sponsorship
// covers it, handing back or not, with its cap, the usage against it over
// the sponsorship's life, and the start of the UTC month after the fake's
// clock, a sponsor_cap stop's resets_at; the payer, whether it is in Pay
// conflict, its live balance, and the product's allowance share; and the
// scopes counted, with their budgets, one a level at most.
type inputs struct {
	closed, sponsored, sponsorEnding bool
	capMicros, capSpent, monthEnds   int64
	payer                            string
	payConflict                      bool
	live                             int64
	share                            float64
	counted                          counted
	budgets                          map[Level]budgetRow
}

// counted names the scopes a verdict counts: the account always, its
// principal and key when they are the account's, "" for none, and the
// sponsorship covering it, if any.
type counted struct{ account, principal, key, sponsorship string }

// budgetLevels are the levels a budget stops a verdict at, in precedence
// order, each with its stop's reason.
var budgetLevels = []struct {
	level  Level
	reason string
}{{LevelAccount, account.ReasonAccountBudget}, {LevelPrincipal, account.ReasonPrincipalBudget},
	{LevelKey, account.ReasonKeyBudget}}

// compute is in's verdict, as verdicts.compute at 49551b2f: the first stop
// in precedence order, else serve with the least left among its bounded
// scopes. A stop allows nothing, and carries its scopes all the same.
func compute(in inputs) account.Verdict {
	v := account.Verdict{Verdict: account.VerdictServe, PayerID: in.payer, LiveMicros: in.live, Scopes: remainders(in)}
	stop := func(reason string, resets int64) account.Verdict {
		v.Verdict, v.Reason, v.ResetsAt = account.VerdictStop, reason, resets
		return v
	}
	switch {
	case in.closed:
		return stop(account.ReasonClosed, 0)
	case in.sponsorEnding:
		return stop(account.ReasonSponsorEnding, 0)
	case in.sponsored && in.capSpent >= in.capMicros:
		return stop(account.ReasonSponsorCap, in.monthEnds)
	case in.payConflict:
		return stop(account.ReasonPayConflict, 0)
	case in.live <= 0:
		return stop(account.ReasonNoFunds, 0)
	}
	for _, l := range budgetLevels {
		if b, ok := in.budgets[l.level]; ok && b.spent >= b.limit {
			return stop(l.reason, b.resetsAt)
		}
	}
	v.AllowanceMicros = least(v.Scopes)
	return v
}

// remainders are the scopes in counts, each with what is left in it, as
// verdicts.remainders at 49551b2f: the payer, always, with its share of its
// live balance; the sponsorship, when a sponsor pays, with what is left of
// its cap; the account always, and its principal and key when counted, each
// with what is left of its budget.
func remainders(in inputs) account.Scopes {
	sc := account.Scopes{Payer: left(in.payer, int64(float64(in.live)*in.share)),
		Account: in.scope(LevelAccount, in.counted.account), Principal: in.scope(LevelPrincipal, in.counted.principal),
		Key: in.scope(LevelKey, in.counted.key)}
	if in.sponsored {
		sc.Sponsorship = left(in.counted.sponsorship, in.capMicros-in.capSpent)
	}
	return sc
}

// scope is the scope id counted at level, nil for none: with what is left
// of its budget, or unbounded without one.
func (in inputs) scope(level Level, id string) *account.Scope {
	if id == "" {
		return nil
	}
	if b, ok := in.budgets[level]; ok {
		return left(id, b.limit-b.spent)
	}
	return &account.Scope{ID: id}
}

// left is the scope id, bounded, with micros left in it: nothing when
// overspent.
func left(id string, micros int64) *account.Scope {
	micros = max(micros, 0)
	return &account.Scope{ID: id, LeftMicros: &micros}
}

// least is the least left among the bounded scopes of sc: the payer's, and
// any other's that says what is left in it.
func least(sc account.Scopes) int64 {
	least := *sc.Payer.LeftMicros
	for _, s := range []*account.Scope{sc.Sponsorship, sc.Account, sc.Principal, sc.Key} {
		if s != nil && s.LeftMicros != nil {
			least = min(least, *s.LeftMicros)
		}
	}
	return least
}

// verdict is entry e's verdict in the product now, its inputs gathered from
// the fake's state as verdicts.inputs at 49551b2f gathers them; e's account
// is known. Its payer is the sponsor paying for the account, if any, else
// the account, the payer's recurring cost the verdict's. The caller holds
// the mutex.
func (f *Fake) verdict(e account.VerdictEntry) account.Verdict {
	in := inputs{closed: f.accounts[e.AccountID].status != "active", payer: e.AccountID, share: f.cfg.AllowanceShare,
		counted: f.countedOf(e), budgets: map[Level]budgetRow{}}
	if id, sp, ok := f.covering(e.AccountID); ok {
		in.sponsored, in.sponsorEnding, in.counted.sponsorship, in.payer = true, sp.status == "handing_back", id, sp.sponsor
		in.capMicros, in.capSpent, in.monthEnds = sp.capMicros, sp.spent, nextMonthStart(f.now())
	}
	p := f.payers[in.payer]
	in.payConflict, in.live = p.conflict, p.live()
	for _, sc := range []scope{{LevelAccount, in.counted.account}, {LevelPrincipal, in.counted.principal}, {LevelKey, in.counted.key}} {
		if b, ok := f.budgets[sc]; ok {
			in.budgets[sc.level] = b
		}
	}
	v := compute(in)
	v.VerdictEntry, v.Product, v.RecurringMicros = e, f.cfg.Product, p.recurring
	return v
}

// countedOf names the scopes e's verdict counts, as verdicts.counted at
// 49551b2f: its account, and its principal and key when they are the
// account's (a writer in another account's stream counts toward that
// account alone). The caller holds the mutex.
func (f *Fake) countedOf(e account.VerdictEntry) counted {
	c := counted{account: e.AccountID}
	if p, ok := f.principals[e.PrincipalID]; ok && p.account == e.AccountID {
		c.principal = e.PrincipalID
	}
	if k, ok := f.keys[e.KeyID]; ok && f.principals[k.principal].account == e.AccountID {
		c.key = e.KeyID
	}
	return c
}

// give is e's verdict, given in an answer: e is recorded as asked, with the
// reason given and when, as verdicts.Fresh keeps each verdict it gives, for
// the feed's verdict events, and its account's reclaim clock is looked at,
// as the service keeps one for each account asked about. The caller holds
// the mutex.
func (f *Fake) give(e account.VerdictEntry) account.Verdict {
	v := f.verdict(e)
	f.asked[e] = askedRow{reason: v.Reason, at: f.now().Unix()}
	f.clock(e.AccountID)
	return v
}

// nextMonthStart is when the UTC month holding t ends, where the next one
// begins: when a sponsor's monthly cap renews at the service
// (limits.PeriodEnd of a month at 49551b2f).
func nextMonthStart(t time.Time) int64 {
	u := t.UTC()
	return time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC).Unix()
}

// serveVerdicts answers POST /v1/verdicts as productapi.verdicts at 49551b2f
// does: the fresh verdicts of the body's entries, in order, with the cursor
// read before them. More entries than MaxVerdicts is 400 too_many_entries;
// an entry whose account_id, or principal_id or key_id when set, is not a
// UUID is 400 bad_request.
func (f *Fake) serveVerdicts(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Entries []account.VerdictEntry `json:"entries"`
	}
	if !decode(w, r, &req) {
		return
	}
	if len(req.Entries) > f.cfg.MaxVerdicts {
		writeError(w, http.StatusBadRequest, "too_many_entries", "a call names at most "+strconv.Itoa(f.cfg.MaxVerdicts)+" entries")
		return
	}
	for _, e := range req.Entries {
		if !validID(e.AccountID) || e.PrincipalID != "" && !validID(e.PrincipalID) || e.KeyID != "" && !validID(e.KeyID) {
			writeError(w, http.StatusBadRequest, "bad_request", "each entry names an account_id; ids are UUIDs")
			return
		}
	}
	list, _, cursor := f.fresh(r.Context(), req.Entries)
	writeJSON(w, http.StatusOK, struct {
		Verdicts []account.Verdict `json:"verdicts"`
		Cursor   account.Cursor    `json:"cursor"`
	}{list, cursor})
}

// fresh are the fresh verdicts of entries, in order, as verdicts.Fresh at
// 49551b2f has them, each with its account's reclaim clock while it is
// suspended, and the cursor read before them: the cursor is read and the
// first reads of their payers never read started (startFirstReads), those
// reads are waited for outside the mutex (waitFirstReads), under ctx, then
// each entry is given (give), an unknown account's verdict its entry and
// not_found alone, with no clock. It takes the mutex, so a route calls it
// once its own reads are done.
func (f *Fake) fresh(ctx context.Context, entries []account.VerdictEntry) ([]account.Verdict, []*account.Suspension, account.Cursor) {
	f.mu.Lock()
	cursor, reads := f.head, f.startFirstReads(entries)
	f.mu.Unlock()
	f.waitFirstReads(ctx, reads)
	f.mu.Lock()
	defer f.mu.Unlock()
	verdicts, suspensions := make([]account.Verdict, len(entries)), make([]*account.Suspension, len(entries))
	for i, e := range entries {
		if _, ok := f.accounts[e.AccountID]; !ok {
			verdicts[i] = account.Verdict{VerdictEntry: e, Error: "not_found"}
			continue
		}
		verdicts[i], suspensions[i] = f.give(e), f.suspension(e.AccountID)
	}
	return verdicts, suspensions, cursor
}

// validID says whether s is a UUID in its 36-character form, as the
// service's ids.Valid: hex digits in either case, dashes at 8, 13, 18 and
// 23.
func validID(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	_, err := hex.DecodeString(s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:])
	return err == nil
}
