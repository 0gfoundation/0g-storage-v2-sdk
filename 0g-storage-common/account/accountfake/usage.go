package accountfake

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// itemBody is a usage item as a product sends it (productapi's itemBody at
// 49551b2f): storage's account.Item, and the fields storage never sends
// (spec §8.1), which the fake takes as the service does: the provider paid
// and its share, the request the item belongs to and the app that made it.
type itemBody struct {
	account.Item
	ProviderID     string `json:"provider_id"`
	ProviderMicros int64  `json:"provider_micros"`
	RequestRef     string `json:"request_ref"`
	IntegratorID   string `json:"integrator_id"`
}

// itemRow is an item the fake keeps (usage.kept at 49551b2f): as first
// reported; who pays for it, its account or the sponsor of the sponsorship
// covering it at its window's start, and that sponsorship, "" for none; the
// principal and key it counts toward, "" when not its account's; its state;
// and, applied, the number of the application that counted it and the
// charge window it is in.
type itemRow struct {
	itemBody
	payer, sponsorship, principal, key string
	state                              string // stateApplied | stateHeld | stateVoided
	seq, window                        int64
}

// The states of an item kept: applied counts and is charged; held counts
// nowhere until it is released or voided; voided was taken back, its id
// still consumed.
const (
	stateApplied = "applied"
	stateHeld    = "held"
	stateVoided  = "voided"
)

// reasons are the service's twelve reasons an item is rejected.
var reasons = []string{account.ReasonBadItem, account.ReasonEventIDTooLong, account.ReasonOverflow, account.ReasonAmountMismatch,
	account.ReasonOverProvider, account.ReasonOverItemMax, account.ReasonCrossesDay, account.ReasonWindowTooLong,
	account.ReasonTooOld, account.ReasonInFuture, account.ReasonUnknownSKU, account.ReasonUnknownAccount}

// The widths of the columns an item is kept in, at the service and in Pay
// (request_ref and integrator_id), as validate.go has them at 49551b2f.
const (
	eventIDWidth    = 154
	idWidth         = 36
	skuWidth        = 64
	unitWidth       = 32
	providerWidth   = 64
	resourceWidth   = 128
	requestRefWidth = 128
	integratorWidth = 64
)

// check is why item it is rejected at now, a unix time, or "" when it may be
// taken in, as validate.go's check at 49551b2f, its cases in the same order,
// so an item with two faults gets the service's reason: bad_item for a field
// missing, negative or past its column, a provider's share without its
// provider, no resource, a control character in the event id or the
// resource, or a window starting after it ends; event_id_too_long past 154
// bytes; then Pay's arithmetic, amount = account.Round(quantity, rate)
// within 1 (overflow past 64 bits, amount_mismatch); a provider's share
// within both the amount and Pay's figure (over_provider), and both within
// MaxItemMicros (over_item_max); a window within one UTC day (crosses_day)
// and MaxWindowSecs (window_too_long), ending at most MaxClockSkewSecs after
// now (in_future); and a SKU and unit of the product's together
// (unknown_sku). Its age is checked once its id is looked up, as a kept id
// is taken at any age.
func (f *Fake) check(it itemBody, now int64) string {
	switch {
	case it.EventID == "" || it.AccountID == "" || it.PrincipalID == "" || it.SKU == "" || it.Unit == "",
		hasControl(it.EventID),
		len(it.AccountID) > idWidth || len(it.PrincipalID) > idWidth || len(it.KeyID) > idWidth || len(it.SKU) > skuWidth,
		len(it.Unit) > unitWidth || len(it.ProviderID) > providerWidth,
		it.QuantityMicros < 0 || it.RateMicros < 0 || it.AmountMicros < 0 || it.ProviderMicros < 0,
		it.ProviderMicros > 0 && it.ProviderID == "",
		it.Resource == "" || len(it.Resource) > resourceWidth || hasControl(it.Resource),
		len(it.RequestRef) > requestRefWidth || len(it.IntegratorID) > integratorWidth,
		it.WindowStart < 0 || it.WindowStart > it.WindowEnd:
		return account.ReasonBadItem
	case len(it.EventID) > eventIDWidth:
		return account.ReasonEventIDTooLong
	}
	want, err := account.Round(it.QuantityMicros, it.RateMicros)
	if err != nil {
		return account.ReasonOverflow
	}
	switch {
	case it.AmountMicros < want-1 || it.AmountMicros > want+1:
		return account.ReasonAmountMismatch
	case it.ProviderMicros > min(it.AmountMicros, want): // Pay holds the share to its own figure
		return account.ReasonOverProvider
	case max(it.AmountMicros, want) > f.cfg.MaxItemMicros:
		return account.ReasonOverItemMax
	case it.WindowEnd > it.WindowStart && it.WindowStart/86400 != (it.WindowEnd-1)/86400:
		return account.ReasonCrossesDay
	case it.WindowEnd-it.WindowStart > f.cfg.MaxWindowSecs:
		return account.ReasonWindowTooLong
	case it.WindowEnd > now+f.cfg.MaxClockSkewSecs:
		return account.ReasonInFuture
	case !slices.ContainsFunc(f.cfg.SKUs, func(s SKU) bool { return s.Name == it.SKU && s.Unit == it.Unit }):
		return account.ReasonUnknownSKU
	}
	return ""
}

// hasControl says whether s holds a control character, which the service's
// collation ignores: "a\x00b" would be "ab".
func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }

// serveReport answers POST /v1/usage as productapi.report at 49551b2f does:
// an outcome per item of the body, in order, with the fresh verdicts of the
// entries of the items kept and the cursor read before them. More items
// than MaxItemsPerReport is 400 too_many_items.
func (f *Fake) serveReport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []itemBody `json:"items"`
	}
	if !decode(w, r, &req) {
		return
	}
	if len(req.Items) > f.cfg.MaxItemsPerReport {
		writeError(w, http.StatusBadRequest, "too_many_items", "more items than max_items_per_report")
		return
	}
	writeJSON(w, http.StatusOK, f.report(r.Context(), req.Items))
}

// report is items' report, as productapi.report at 49551b2f answers it:
// the items taken in (takeIn), then the fresh verdicts of the entries they
// touched (touched), with the cursor read before them (fresh), under ctx.
func (f *Fake) report(ctx context.Context, items []itemBody) account.ReportAnswer {
	a := account.ReportAnswer{Outcomes: f.takeIn(items)}
	a.Verdicts, _, a.Cursor = f.fresh(ctx, touched(items, a.Outcomes))
	return a
}

// takeIn takes items in, as usage.Report at 49551b2f does, under the mutex,
// so whole, as one transaction, and is their outcomes: each item, in order,
// rejected with the reason Reject gave its id or else the reason it fails a
// check for, else taken in; then the verdicts asked for are settled.
func (f *Fake) takeIn(items []itemBody) []account.Outcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now().Unix()
	out := make([]account.Outcome, len(items))
	for i, it := range items {
		o := account.Outcome{EventID: it.EventID, Outcome: account.OutcomeRejected, Reason: f.rejects[strings.ToLower(it.EventID)]}
		if o.Reason == "" {
			o.Reason = f.check(it, now)
		}
		if o.Reason == "" {
			o.Outcome, o.Reason = f.ingest(it, now)
		}
		out[i] = o
	}
	f.settle()
	return out
}

// touched are the entries of the items whose outcomes are applied,
// duplicate or held, each once, in order, as productapi's touched at
// 49551b2f has them.
func touched(items []itemBody, outcomes []account.Outcome) []account.VerdictEntry {
	seen, entries := map[account.VerdictEntry]bool{}, []account.VerdictEntry{}
	for i, it := range items {
		e := account.VerdictEntry{AccountID: it.AccountID, PrincipalID: it.PrincipalID, KeyID: it.KeyID}
		switch o := outcomes[i].Outcome; {
		case o != account.OutcomeApplied && o != account.OutcomeDuplicate && o != account.OutcomeHeld, seen[e]:
			continue
		}
		seen[e] = true
		entries = append(entries, e)
	}
	return entries
}

// ingest takes it in at now, an item passing its checks, as usage.ingest at
// 49551b2f, and is its outcome and, rejected, the reason: an item under a
// kept id, its event id compared ignoring case, is answered by resent, at
// any age; a new one whose window ended more than MaxItemAgeSecs before now
// is too_old, one of an account the fake does not know unknown_account (a
// closing or closed account's usage is taken); any other is kept, paid by
// the sponsor covering its account at its window's start or by the account,
// counting toward its principal and key when they are the account's: held
// when Hold held its id, applied otherwise. The caller holds the mutex.
func (f *Fake) ingest(it itemBody, now int64) (outcome, reason string) {
	id := strings.ToLower(it.EventID)
	if r, ok := f.items[id]; ok {
		return resent(r, it), ""
	}
	switch _, known := f.accounts[it.AccountID]; {
	case it.WindowEnd < now-f.cfg.MaxItemAgeSecs:
		return account.OutcomeRejected, account.ReasonTooOld
	case !known:
		return account.OutcomeRejected, account.ReasonUnknownAccount
	}
	c := f.countedOf(account.VerdictEntry{AccountID: it.AccountID, PrincipalID: it.PrincipalID, KeyID: it.KeyID})
	r, outcome := itemRow{itemBody: it, payer: it.AccountID, principal: c.principal, key: c.key, state: stateHeld}, account.OutcomeHeld
	if sid, sp, ok := f.coverIn(it.AccountID, it.WindowStart); ok {
		r.payer, r.sponsorship = sp.sponsor, sid
	}
	if !f.holds[id] {
		f.apply(&r)
		outcome = account.OutcomeApplied
	}
	delete(f.holds, id)
	f.items[id] = r
	f.arrived = append(f.arrived, id)
	return outcome, ""
}

// resent is the outcome of it, resent under kept item r's id, as
// usage.resent at 49551b2f: event_id_collision when a field Pay charges by,
// or takes unchanged, differs (the account, the SKU and unit, the quantity,
// rate and amount, the provider and its share, request_ref and
// integrator_id); else held while r is held, duplicate otherwise. The rest
// of r stays as first reported.
func resent(r itemRow, it itemBody) string {
	same := r.AccountID == it.AccountID && r.SKU == it.SKU && r.Unit == it.Unit && r.QuantityMicros == it.QuantityMicros &&
		r.RateMicros == it.RateMicros && r.AmountMicros == it.AmountMicros && r.ProviderID == it.ProviderID &&
		r.ProviderMicros == it.ProviderMicros && r.RequestRef == it.RequestRef && r.IntegratorID == it.IntegratorID
	switch {
	case !same:
		return account.OutcomeCollision
	case r.state == stateHeld:
		return account.OutcomeHeld
	}
	return account.OutcomeDuplicate
}

// apply counts r, kept, as applied: the fake's next application of usage to
// spend, in the open charge window. The caller holds the mutex.
func (f *Fake) apply(r *itemRow) {
	f.seq++
	r.state, r.seq, r.window = stateApplied, f.seq, f.window
	f.spend(*r, r.AmountMicros)
}

// spend adds micros, below 0 to take usage back, to what r, applied, counts
// in (usage.spend's scopes at 49551b2f): its payer's usage applied, and the
// budgets of its account, and of its principal and key when counted, each
// when set before r was applied, so a balance or a budget set after it has
// it neither counted nor taken back; and its sponsorship's spend. The
// caller holds the mutex.
func (f *Fake) spend(r itemRow, micros int64) {
	if p := f.payers[r.payer]; r.seq > p.since {
		p.applied += micros
		f.payers[r.payer] = p
	}
	for _, sc := range []scope{{LevelAccount, r.AccountID}, {LevelPrincipal, r.principal}, {LevelKey, r.key}} {
		if b, ok := f.budgets[sc]; ok && r.seq > b.since {
			b.spent += micros
			f.budgets[sc] = b
		}
	}
	if sp, ok := f.sponsorships[r.sponsorship]; ok {
		sp.spent += micros
		f.sponsorships[r.sponsorship] = sp
	}
}

// coverIn is the sponsorship whose sponsor pays for accountID's usage in
// the windows starting at t, a unix time, and its id, as
// sponsorships.CoverIn at 49551b2f finds it: the one covering the account
// over [from, to) holding t, ended since or not; ok is false when none
// does. The caller holds the mutex.
func (f *Fake) coverIn(accountID string, t int64) (string, sponsorshipRow, bool) {
	for id, sp := range f.sponsorships {
		if sp.beneficiary == accountID && sp.from <= t && (sp.to == 0 || t < sp.to) {
			return id, sp, true
		}
	}
	return "", sponsorshipRow{}, false
}

// Hold holds the item of eventID, compared ignoring case, as an ingest cap
// does at the service: kept when reported, it is held, counted nowhere, and
// its reports answer held until Release. An item kept held already stays
// so; Hold of one kept otherwise panics, as the service never holds an item
// it took.
func (f *Fake) Hold(eventID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := strings.ToLower(eventID)
	if r, ok := f.items[id]; ok {
		mustBe("the state of an item held", r.state, stateHeld)
		return
	}
	f.holds[id] = true
}

// Release releases the item of eventID, compared ignoring case, as an
// operator does at the service (usage.Release at 49551b2f): kept held, it
// is applied now, counted from now in the open charge window, and resent it
// answers duplicate; held and not yet reported, it is applied when it is.
// Any other id panics, as the service's ErrNotHeld.
func (f *Fake) Release(eventID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := strings.ToLower(eventID)
	switch r, ok := f.items[id]; {
	case ok && r.state == stateHeld:
		f.apply(&r)
		f.items[id] = r
	case !ok && f.holds[id]:
		delete(f.holds, id)
	default:
		panic("accountfake: no item held under " + eventID)
	}
	f.settle()
}

// Reject makes the reports of eventID, compared ignoring case, answer
// rejected with reason, one of the service's twelve, keeping nothing, as an
// item failing its checks: before its id is looked up, so a kept id's too.
// Reason "" clears it.
func (f *Fake) Reject(eventID, reason string) {
	if reason != "" {
		mustBe("a rejection's reason", reason, reasons...)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if reason == "" {
		delete(f.rejects, strings.ToLower(eventID))
		return
	}
	f.rejects[strings.ToLower(eventID)] = reason
}

// FreezeCharges closes the open charge window, as the service's closer
// freezes it for Pay: the items applied so far are charged, their voids
// answering frozen; the items applied from now on, released ones too, are
// in the next window.
func (f *Fake) FreezeCharges() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.window++
}

// serveVoid answers POST /v1/usage:void as productapi.void at 49551b2f
// does: an outcome per event id of the body, in order. More ids than
// MaxItemsPerReport is 400 too_many_items.
func (f *Fake) serveVoid(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EventIDs []string `json:"event_ids"`
	}
	if !decode(w, r, &req) {
		return
	}
	if len(req.EventIDs) > f.cfg.MaxItemsPerReport {
		writeError(w, http.StatusBadRequest, "too_many_items", "more items than max_items_per_report")
		return
	}
	writeJSON(w, http.StatusOK, account.VoidAnswer{Outcomes: f.void(req.EventIDs)})
}

// void takes back the items of ids, compared ignoring case, as usage.void at
// 49551b2f does, under the mutex, so whole, and is each id's outcome, in
// order: an applied item whose charge window is open is voided, out of
// spend, its id staying consumed; one in a window frozen is frozen, its
// charge corrected in Pay; a held item is voided whenever, counted nowhere;
// a voided one answers voided again; an id never kept is not_found. Then
// the verdicts asked for are settled.
func (f *Fake) void(ids []string) []account.Outcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]account.Outcome, len(ids))
	for i, eventID := range ids {
		out[i] = account.Outcome{EventID: eventID, Outcome: account.OutcomeVoided}
		id := strings.ToLower(eventID)
		r, ok := f.items[id]
		switch {
		case !ok:
			out[i].Outcome = account.OutcomeNotFound
			continue
		case r.state == stateApplied && r.window < f.window:
			out[i].Outcome = account.OutcomeFrozen
			continue
		case r.state == stateApplied:
			f.spend(r, -r.AmountMicros)
		}
		r.state = stateVoided
		f.items[id] = r
	}
	f.settle()
	return out
}

// Items are the items kept, applied, held or voided, in arrival order, each
// as first reported.
func (f *Fake) Items() []account.Item {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]account.Item, len(f.arrived))
	for i, id := range f.arrived {
		out[i] = f.items[id].Item
	}
	return out
}
