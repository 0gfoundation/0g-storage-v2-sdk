package accountfake

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// Head is the feed's head: the last event's seq, 0 before any.
func (f *Fake) Head() account.Cursor {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.head
}

// emit keeps an event of kind about id: a key, a principal, an account or
// the product changed. The caller holds the mutex.
func (f *Fake) emit(kind, id string) { f.keep(account.Event{Kind: kind, ID: id}) }

// keep keeps e on the feed, numbered the next in commit order and stamped
// with the fake's clock, as feed.EmitFor at 49551b2f keeps it, and wakes the
// reads waiting for one. The caller holds the mutex.
func (f *Fake) keep(e account.Event) {
	f.head++
	e.Seq, e.At = f.head, f.now().Unix()
	f.events = append(f.events, e)
	f.wake()
}

// wake wakes the feed's waiting reads, to read again. The caller holds the
// mutex.
func (f *Fake) wake() {
	close(f.news)
	f.news = make(chan struct{})
}

// settle brings the verdicts asked for up to date after a change. First an
// entry that serves and that nothing asked for within FeedRetention is
// forgotten until asked again, as the service's prune loop deletes its row
// (prune.Rules at 49551b2f); a stopped one is kept until it serves. Then, as
// the service's verdicts loop does with the rows a change marks
// (verdicts.Step), each other one's verdict is computed again, in entry
// order, and one whose reason turned (serve ↔ stop, or another reason) is
// kept with its new reason and announced by a verdict event, carrying the
// verdict and its recurring cost. Last, each account they name has its
// reclaim clock looked at, in id order. The caller holds the mutex.
func (f *Fake) settle() {
	forgotten := f.now().Add(-f.cfg.FeedRetention).Unix() // a serving verdict last given before it
	var accounts []string
	for _, e := range f.askedInOrder() {
		r := f.asked[e]
		if r.reason == "" && r.at < forgotten {
			delete(f.asked, e)
			continue
		}
		if v := f.verdict(e); v.Reason != r.reason {
			f.asked[e] = askedRow{reason: v.Reason, at: r.at}
			f.keep(account.Event{Kind: account.KindVerdict, ID: e.AccountID, Verdict: &v})
		}
		if len(accounts) == 0 || accounts[len(accounts)-1] != e.AccountID {
			accounts = append(accounts, e.AccountID)
		}
	}
	for _, id := range accounts {
		f.clock(id)
	}
}

// clockRow is an account's reclaim clock in the product (verdicts.Suspension
// at 49551b2f): unpaid since unpaidSince and reclaimable from reclaimAt,
// both 0 while it is not suspended; and whether the live balance of
// whoever pays for it was below 0 when the clock was last looked at.
type clockRow struct {
	unpaidSince, reclaimAt int64
	negative               bool
}

// clock looks at accountID's reclaim clock by the live balance of whoever
// pays for it now, approximating verdicts.clocked at 49551b2f: as that goes
// below 0, a clock not running starts, unpaid since now and reclaimable
// GraceSecs later; as it comes back to 0 or above, a running one clears;
// each a suspension event. It moves only as that balance crosses 0, so a
// change of payer still below 0 does not break it, and a clock set by
// SetSuspension stands until it does. Unlike the service, which starts a
// clock at max(negative_since, paying_since, cleared_at), the fake starts it
// when it first looks: an account first asked about while its payer is
// already below 0 has its clock start then, later than the service's by how
// long the payer was below 0 before. The caller holds the mutex.
func (f *Fake) clock(accountID string) {
	was := f.clocks[accountID]
	c := clockRow{unpaidSince: was.unpaidSince, reclaimAt: was.reclaimAt,
		negative: f.payers[f.payerOf(accountID)].live() < 0}
	switch now := f.now().Unix(); {
	case c.negative && !was.negative && was.unpaidSince == 0:
		c.unpaidSince, c.reclaimAt = now, now+f.cfg.GraceSecs
	case !c.negative && was.negative:
		c.unpaidSince, c.reclaimAt = 0, 0
	}
	f.clocks[accountID] = c
	if c.unpaidSince != was.unpaidSince {
		f.announce(accountID, c)
	}
}

// SetSuspension sets account's reclaim clock in the product by hand:
// suspended, unpaid since unpaidSince and reclaimable from reclaimAt, both
// above 0; or, both 0, not suspended. It is a suspension event, whether the
// product asks about the account or not, and lookups carry the clock while
// it is suspended. It then moves as clock moves an asked account's, only as
// the live balance of whoever pays for the account crosses 0, so a change
// crossing nothing leaves it as set. A time below 0, or one of the two 0
// and not the other, panics: a test's mistake.
func (f *Fake) SetSuspension(account string, unpaidSince, reclaimAt int64) {
	if unpaidSince < 0 || reclaimAt < 0 || (unpaidSince == 0) != (reclaimAt == 0) {
		panic(fmt.Sprintf("accountfake: a reclaim clock unpaid since %d, reclaimable at %d", unpaidSince, reclaimAt))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustAccount(account)
	c := f.clocks[account]
	c.unpaidSince, c.reclaimAt = unpaidSince, reclaimAt
	f.clocks[account] = c
	f.announce(account, c)
}

// reclaimAnswers are what SetReclaim takes: a reclaim check's three answers,
// and "" to clear one.
var reclaimAnswers = []string{"", string(account.ReclaimYes), string(account.ReclaimNo), string(account.ReclaimNotNow)}

// SetReclaim makes account's reclaim checks answer answer, yes, no or
// not_now, whatever its clock and its payer say, each check still reading
// the payer first (recheck); "" gives them back to the clock. It is not the
// database's, so a Restore leaves it as it is. Any other answer panics, as
// an unknown account does: a test's mistake.
func (f *Fake) SetReclaim(account string, answer account.Reclaim) {
	mustBe("a reclaim check's answer", string(answer), reclaimAnswers...)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustAccount(account)
	if answer == "" {
		delete(f.reclaims, account)
		return
	}
	f.reclaims[account] = answer
}

// serveReclaim answers POST /v1/reclaim:check as productapi.reclaimCheck at
// 49551b2f does: whether the body's account's data in the product may be
// reclaimed now (recheck). An account_id that is not a UUID is 400
// bad_request; an unknown account 404 not_found.
func (f *Fake) serveReclaim(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID string `json:"account_id"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !validID(req.AccountID) {
		writeError(w, http.StatusBadRequest, "bad_request", "account_id is a UUID")
		return
	}
	answer, ok := f.recheck(r.Context(), req.AccountID)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such account")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Reclaim account.Reclaim `json:"reclaim"`
	}{answer})
}

// recheck is whether accountID's data in the product may be reclaimed now,
// approximating verdicts.Recheck at 49551b2f, its payer read first: the
// account's payer now (payerOf) is read as a verdict's is (fresh), its
// first read started or joined, and waited for outside the mutex, under
// ctx. Then the answer is SetReclaim's, if set; else not_now for a payer in
// Pay conflict, which is not read, or whose read has not landed, as when
// Pay cannot be read, or that is no longer the account's, having changed
// during the check; else yes while the account is suspended and the fake's
// clock has reached its reclaim_at; else no. ok is false for an unknown
// account. Unlike the service, whose check runs the clock again on the
// fresh read (clocked), it answers from the clock as it stands: a clock set
// by SetSuspension on a funded account answers yes where the service would
// clear it and answer no, and an account never asked about whose payer is
// below 0 answers no where the service might start its clock and answer
// yes; a test that needs those answers sets them with SetReclaim.
func (f *Fake) recheck(ctx context.Context, accountID string) (account.Reclaim, bool) {
	f.mu.Lock()
	if _, ok := f.accounts[accountID]; !ok {
		f.mu.Unlock()
		return "", false
	}
	payer, reads := f.payerOf(accountID), f.startFirstReads([]account.VerdictEntry{{AccountID: accountID}})
	f.mu.Unlock()
	f.waitFirstReads(ctx, reads)
	f.mu.Lock()
	defer f.mu.Unlock()
	p, c := f.payers[payer], f.clocks[accountID]
	switch {
	case f.reclaims[accountID] != "":
		return f.reclaims[accountID], true
	case p.conflict || !p.read || f.payerOf(accountID) != payer:
		return account.ReclaimNotNow, true
	case c.unpaidSince > 0 && f.now().Unix() >= c.reclaimAt:
		return account.ReclaimYes, true
	}
	return account.ReclaimNo, true
}

// announce keeps a suspension event about accountID, carrying its reclaim
// clock c. The caller holds the mutex.
func (f *Fake) announce(accountID string, c clockRow) {
	f.keep(account.Event{Kind: account.KindSuspension, ID: accountID, Suspension: &account.SuspensionEvent{
		AccountID: accountID, Product: f.cfg.Product, UnpaidSince: c.unpaidSince, ReclaimAt: c.reclaimAt}})
}

// suspension is accountID's reclaim clock as a lookup answers it, while it
// is suspended; nil otherwise. The caller holds the mutex.
func (f *Fake) suspension(accountID string) *account.Suspension {
	if c := f.clocks[accountID]; c.unpaidSince > 0 {
		return &account.Suspension{UnpaidSince: c.unpaidSince, ReclaimAt: c.reclaimAt}
	}
	return nil
}

// payerOf is who pays for accountID's usage in the product now: the
// sponsor covering it, else the account. The caller holds the mutex.
func (f *Fake) payerOf(accountID string) string {
	if _, sp, ok := f.covering(accountID); ok {
		return sp.sponsor
	}
	return accountID
}

// askedInOrder are the entries asked for, in order of account, principal and
// key id, as the service reads its rows. The caller holds the mutex.
func (f *Fake) askedInOrder() []account.VerdictEntry {
	return slices.SortedFunc(maps.Keys(f.asked), func(x, y account.VerdictEntry) int {
		return cmp.Or(strings.Compare(x.AccountID, y.AccountID), strings.Compare(x.PrincipalID, y.PrincipalID),
			strings.Compare(x.KeyID, y.KeyID))
	})
}

// feedAnswer is a feed read's answer, as productapi.feed at 49551b2f writes
// it: the events, [] for none, and the cursor to read on from.
type feedAnswer struct {
	Events []account.Event `json:"events"`
	Cursor account.Cursor  `json:"cursor"`
}

// goneAnswer is a feed read's 410 cursor_gone, as productapi.feed at
// 49551b2f writes it: the error, and the head to read on from.
type goneAnswer struct {
	Error errorDetail    `json:"error"`
	Head  account.Cursor `json:"head"`
}

// serveFeed answers GET /v1/feed as productapi.feed at 49551b2f does: of up
// to FeedMaxEvents events after ?after= (0, the start, by default), in
// commit order, those the calling key reads, and the cursor to read on
// from, past those it does not. With none yet, it waits up to ?wait_ms=, at
// most FeedMaxWait, in real time (the fake's clock stamps the events), for
// one, on past those the key does not read, then answers [] at the cursor;
// a read whose request ends answers nothing. A read whose events are gone
// is 410 cursor_gone with the head, at once. ?after= or ?wait_ms= not a
// whole number, 0 or more, is 400 bad_request.
func (f *Fake) serveFeed(w http.ResponseWriter, r *http.Request) {
	after, err := number(r, "after")
	waitMS, err2 := number(r, "wait_ms")
	if err != nil || err2 != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "after and wait_ms are whole numbers, 0 or more")
		return
	}
	lookup, cursor := signer(r).holds(account.ScopeLookup), account.Cursor(after)
	wait := time.Duration(min(waitMS, f.cfg.FeedMaxWait.Milliseconds())) * time.Millisecond
	deadline, timeout := time.Now().Add(wait), time.NewTimer(wait)
	defer timeout.Stop()
	for {
		p := f.read(cursor)
		if p.gone {
			writeJSON(w, http.StatusGone, goneAnswer{errorDetail{"cursor_gone", "the events after that cursor are gone; read on from the head"},
				p.head})
			return
		}
		cursor = p.cursor
		switch out := visible(p.events, lookup); {
		case len(out) > 0, len(p.events) > 0 && !time.Now().Before(deadline):
			writeJSON(w, http.StatusOK, feedAnswer{out, cursor})
			return
		case len(p.events) > 0: // none the key reads: on past them
			continue
		}
		select {
		case <-p.news:
		case <-timeout.C:
			writeJSON(w, http.StatusOK, feedAnswer{[]account.Event{}, cursor})
			return
		case <-r.Context().Done(): // the product hung up
			return
		}
	}
}

// ownKinds are the kinds of the events for the product alone.
var ownKinds = []string{account.KindProduct, account.KindVerdict, account.KindSuspension}

// visible are the events of events that a key reads, as productapi's
// visible at 49551b2f has them: those every product reads (key, principal
// and account events), and the product's own while the key holds lookup,
// as only lookups and verdicts cache what they change. [] for none.
func visible(events []account.Event, lookup bool) []account.Event {
	out := []account.Event{}
	for _, e := range events {
		if lookup || !slices.Contains(ownKinds, e.Kind) {
			out = append(out, e)
		}
	}
	return out
}

// page is what a feed read takes under the mutex: the head, and whether the
// events after its cursor are gone; else up to FeedMaxEvents of them, in
// order, the cursor to read on from (the last one's seq, or its own with
// none), and the channel the next event, or a restore, closes.
type page struct {
	head, cursor account.Cursor
	gone         bool
	events       []account.Event
	news         <-chan struct{}
}

// read is the page after cursor, as feed.Wait at 49551b2f reads it: gone,
// as feed.check has it, when cursor is past the head or before the oldest
// event kept less one, and with none kept, before the head.
func (f *Fake) read(cursor account.Cursor) page {
	f.mu.Lock()
	defer f.mu.Unlock()
	floor := f.head
	if len(f.events) > 0 {
		floor = f.events[0].Seq - 1
	}
	if cursor > f.head || cursor < floor {
		return page{head: f.head, gone: true}
	}
	from := int(cursor - floor) // the events kept are numbered without a gap
	p := page{head: f.head, cursor: cursor, news: f.news,
		events: slices.Clone(f.events[from : from+min(len(f.events)-from, f.cfg.FeedMaxEvents)])}
	if len(p.events) > 0 {
		p.cursor = p.events[len(p.events)-1].Seq
	}
	return p
}

// number is the query parameter name, a whole number, 0 when absent, as
// productapi's number at 49551b2f reads it.
func number(r *http.Request, name string) (int64, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err == nil && n < 0 {
		err = strconv.ErrRange
	}
	return n, err
}

// Prune deletes the events up to through, past the head too, as the
// service's prune loop deletes those past [feed] retention_secs (feed.Prune
// at 49551b2f): a read after a cursor before the oldest event kept less
// one, and with none kept before the head, is then 410 cursor_gone. The
// head stays.
func (f *Fake) Prune(through account.Cursor) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.events, func(e account.Event) bool { return e.Seq > through })
	if i < 0 {
		i = len(f.events)
	}
	f.events = f.events[i:]
}

// Snapshot is the fake's state at a moment, as a backup of the service's
// database holds it: what Restore puts back.
type Snapshot struct{ state state }

// Snapshot is a copy of the fake's state now, every piece of it: the
// accounts, principals and keys, the limits, money, verdicts asked for and
// reclaim clocks, the usage items, and the feed, its head included.
func (f *Fake) Snapshot() Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return Snapshot{f.state.clone()}
}

// Restore puts s back, every piece of the fake's state, the head included,
// as the service's database restored from a backup: what changed since s
// is gone, so a read of the feed after a cursor past s's head is 410
// cursor_gone with that head, the reads waiting woken to answer so. s stays
// as it is, to be restored again. A Snapshot that Snapshot did not take
// panics: a test's mistake.
func (f *Fake) Restore(s Snapshot) {
	if s.state.accounts == nil {
		panic("accountfake: a Snapshot not taken by Snapshot")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = s.state.clone()
	f.wake()
}

// clone is a copy of s sharing nothing the fake changes in place: each map
// and slice is copied, the inner maps of the limit values and each user's
// memberships too. A row is a value, and a key's products or scopes, a
// limit or an event never change once kept.
func (s state) clone() state {
	c := s
	c.accounts, c.principals, c.keys = maps.Clone(s.accounts), maps.Clone(s.principals), maps.Clone(s.keys)
	c.limits, c.values = slices.Clone(s.limits), maps.Clone(s.values)
	for at, v := range c.values {
		c.values[at] = maps.Clone(v)
	}
	c.events = slices.Clone(s.events)
	c.payers, c.budgets, c.sponsorships = maps.Clone(s.payers), maps.Clone(s.budgets), maps.Clone(s.sponsorships)
	c.asked, c.clocks = maps.Clone(s.asked), maps.Clone(s.clocks)
	c.items, c.arrived, c.holds, c.rejects = maps.Clone(s.items), slices.Clone(s.arrived), maps.Clone(s.holds), maps.Clone(s.rejects)
	c.users, c.logins, c.sessions, c.codes = maps.Clone(s.users), maps.Clone(s.logins), maps.Clone(s.sessions), maps.Clone(s.codes)
	c.nonces, c.mgmtKeys, c.keyNonces, c.idem = maps.Clone(s.nonces), maps.Clone(s.mgmtKeys), maps.Clone(s.keyNonces), maps.Clone(s.idem)
	c.joined = maps.Clone(s.joined)
	for user, principals := range c.joined {
		c.joined[user] = slices.Clone(principals)
	}
	return c
}
