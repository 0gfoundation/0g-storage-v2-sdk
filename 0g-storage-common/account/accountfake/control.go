package accountfake

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// ControlHandler is f's Go controls as JSON over HTTP, for whatever drives
// the fake from outside the test's process, as the TS e2e and the dev
// cluster do. It authenticates no one, so it is served on loopback alone.
// Each POST /control/<name> takes a JSON object, decoded strictly as the
// service decodes a body, and calls the control of its name, answering 200
// with {"id"} of what the control makes, else 204; /control/user,
// /control/member and /control/mgmt-key answer what theirs make, and GET
// /control/email-code, /control/items and /control/head read the fake. A body that does not decode is 400
// invalid_json; an id it names that the fake does not hold (has), 404
// not_found, as are a snapshot the endpoint did not take and a path or a
// method it does not route; anything else the control refuses as a test's
// mistake (refused), 400 bad_request. Neither changes anything.
func ControlHandler(f *Fake) http.Handler {
	c := &controls{f: f, snapshots: map[string]Snapshot{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such control")
	})
	for pattern, serve := range map[string]http.HandlerFunc{
		"POST /control/account":          c.account,
		"POST /control/principal":        c.principal,
		"POST /control/key":              c.key,
		"POST /control/account-status":   c.accountStatus,
		"POST /control/email-bound":      c.emailBound,
		"POST /control/role":             c.role,
		"POST /control/remove-principal": c.removePrincipal,
		"POST /control/revoke-key":       c.revokeKey,
		"POST /control/limit":            c.limit,
		"POST /control/balance":          c.payerMicros(f.SetBalance),
		"POST /control/recurring":        c.payerMicros(f.SetRecurring),
		"POST /control/budget":           c.budget,
		"POST /control/sponsor":          c.sponsor,
		"POST /control/hand-back":        c.sponsorship(f.HandBack),
		"POST /control/end-sponsorship":  c.sponsorship(f.EndSponsorship),
		"POST /control/pay-conflict":     c.payConflict,
		"POST /control/read-delay":       c.readDelay,
		"POST /control/suspension":       c.suspension,
		"POST /control/reclaim":          c.reclaim,
		"POST /control/hold":             itemControl(f.Hold),
		"POST /control/release":          itemControl(f.Release),
		"POST /control/reject":           c.reject,
		"POST /control/freeze-charges":   c.freezeCharges,
		"GET /control/items":             c.items,
		"GET /control/head":              c.head,
		"POST /control/prune":            c.prune,
		"POST /control/snapshot":         c.snapshot,
		"POST /control/restore":          c.restore,
		"POST /control/fail":             c.fail,
		"POST /control/lose-answers":     c.loseAnswers,
		"POST /control/delay":            c.delay,
		"POST /control/user":             c.user,
		"POST /control/member":           c.member,
		"POST /control/mgmt-key":         c.mgmtKey,
		"GET /control/email-code":        c.emailCode,
	} {
		mux.HandleFunc(pattern, serve)
	}
	return mux
}

// controls serve ControlHandler's routes on the fake f, keeping the
// snapshots its route takes by the random id each answers.
type controls struct {
	f         *Fake
	mu        sync.Mutex // guards snapshots
	snapshots map[string]Snapshot
}

// ref is an id a control's body names, and its kind, as has takes them.
type ref struct{ kind, id string }

// has says whether the fake holds the id of kind: "account", "principal",
// "key", "sponsorship" or "user", or "route", a route it serves as Fail
// names it. Any other kind holds nothing.
func (f *Fake) has(kind, id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ok bool
	switch kind {
	case "account":
		_, ok = f.accounts[id]
	case "principal":
		_, ok = f.principals[id]
	case "key":
		_, ok = f.keys[id]
	case "sponsorship":
		_, ok = f.sponsorships[id]
	case "user":
		_, ok = f.users[id]
	case "route":
		_, ok = f.routes[id]
	}
	return ok
}

// holds says whether the fake holds each id refs names; it answers 404
// not_found for the first it does not, on which the control would panic.
func (c *controls) holds(w http.ResponseWriter, refs ...ref) bool {
	for _, x := range refs {
		if !c.f.has(x.kind, x.id) {
			writeError(w, http.StatusNotFound, "not_found", "no "+x.kind+" "+strconv.Quote(x.id))
			return false
		}
	}
	return true
}

// at is the scope at level for id, as the ref of its id, of the kind the
// level names; a level that is none of the three is no ref: its control
// refuses it.
func at(level Level, id string) []ref {
	switch level {
	case LevelAccount, LevelPrincipal, LevelKey:
		return []ref{{string(level), id}}
	}
	return nil
}

// idAnswer is what a control that makes something answers: its id.
type idAnswer struct {
	ID string `json:"id"`
}

// made runs control and answers 200 with the id of what it made, unless it
// refused.
func made(w http.ResponseWriter, control func() string) {
	var id string
	if !refused(w, func() { id = control() }) {
		writeJSON(w, http.StatusOK, idAnswer{id})
	}
}

// done runs control and answers 204, unless it refused.
func done(w http.ResponseWriter, control func()) {
	if !refused(w, control) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// refused runs control, a call of one of the fake's controls, and says
// whether it refused what it was asked as a test's mistake: it panicked,
// before it changed anything, as each control checks first, and is
// answered 400 bad_request with its reason. A panic that is not the fake's
// own is no refusal but a fault, and goes on.
func refused(w http.ResponseWriter, control func()) (yes bool) {
	defer func() {
		if p := recover(); p != nil {
			reason, ok := p.(string)
			if !ok || !strings.HasPrefix(reason, "accountfake: ") {
				panic(p)
			}
			writeError(w, http.StatusBadRequest, "bad_request", strings.TrimPrefix(reason, "accountfake: "))
			yes = true
		}
	}()
	control()
	return false
}

// account is POST /control/account {"kind"}: Account.
func (c *controls) account(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Kind string `json:"kind"`
	}
	if decode(w, r, &b) {
		made(w, func() string { return c.f.Account(b.Kind) })
	}
}

// principal is POST /control/principal {"account","kind","role"}:
// Principal.
func (c *controls) principal(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Account string `json:"account"`
		Kind    string `json:"kind"`
		Role    string `json:"role"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"account", b.Account}) {
		made(w, func() string { return c.f.Principal(b.Account, b.Kind, b.Role) })
	}
}

// key is POST /control/key {"principal","address","products"}: Key. An
// address that is not "0x" and 40 hex digits does not decode.
func (c *controls) key(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Principal string         `json:"principal"`
		Address   common.Address `json:"address"`
		Products  []string       `json:"products"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"principal", b.Principal}) {
		made(w, func() string { return c.f.Key(b.Principal, b.Address, b.Products...) })
	}
}

// accountStatus is POST /control/account-status {"account","status"}:
// SetAccountStatus.
func (c *controls) accountStatus(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Account string `json:"account"`
		Status  string `json:"status"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"account", b.Account}) {
		done(w, func() { c.f.SetAccountStatus(b.Account, b.Status) })
	}
}

// emailBound is POST /control/email-bound {"account","bound"}:
// SetEmailBound.
func (c *controls) emailBound(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Account string `json:"account"`
		Bound   bool   `json:"bound"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"account", b.Account}) {
		done(w, func() { c.f.SetEmailBound(b.Account, b.Bound) })
	}
}

// role is POST /control/role {"principal","role"}: SetRole.
func (c *controls) role(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Principal string `json:"principal"`
		Role      string `json:"role"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"principal", b.Principal}) {
		done(w, func() { c.f.SetRole(b.Principal, b.Role) })
	}
}

// removePrincipal is POST /control/remove-principal {"principal"}:
// RemovePrincipal.
func (c *controls) removePrincipal(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Principal string `json:"principal"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"principal", b.Principal}) {
		done(w, func() { c.f.RemovePrincipal(b.Principal) })
	}
}

// revokeKey is POST /control/revoke-key {"key"}: RevokeKey.
func (c *controls) revokeKey(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Key string `json:"key"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"key", b.Key}) {
		done(w, func() { c.f.RevokeKey(b.Key) })
	}
}

// limit is POST /control/limit {"level","id","name","value"}: SetLimit.
func (c *controls) limit(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Level Level  `json:"level"`
		ID    string `json:"id"`
		Name  string `json:"name"`
		Value int64  `json:"value"`
	}
	if decode(w, r, &b) && c.holds(w, at(b.Level, b.ID)...) {
		done(w, func() { c.f.SetLimit(b.Level, b.ID, b.Name, b.Value) })
	}
}

// payerMicros is the route of control, which sets an amount of a payer's,
// {"payer","micros"}: POST /control/balance (SetBalance) or
// /control/recurring (SetRecurring).
func (c *controls) payerMicros(control func(payer string, micros int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Payer  string `json:"payer"`
			Micros int64  `json:"micros"`
		}
		if decode(w, r, &b) && c.holds(w, ref{"account", b.Payer}) {
			done(w, func() { control(b.Payer, b.Micros) })
		}
	}
}

// budget is POST /control/budget {"level","id","limit_micros","resets_at"}:
// SetBudget.
func (c *controls) budget(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Level       Level  `json:"level"`
		ID          string `json:"id"`
		LimitMicros int64  `json:"limit_micros"`
		ResetsAt    int64  `json:"resets_at"`
	}
	if decode(w, r, &b) && c.holds(w, at(b.Level, b.ID)...) {
		done(w, func() { c.f.SetBudget(b.Level, b.ID, b.LimitMicros, b.ResetsAt) })
	}
}

// sponsor is POST /control/sponsor {"sponsor","beneficiary","cap_micros"}:
// Sponsor.
func (c *controls) sponsor(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Sponsor     string `json:"sponsor"`
		Beneficiary string `json:"beneficiary"`
		CapMicros   int64  `json:"cap_micros"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"account", b.Sponsor}, ref{"account", b.Beneficiary}) {
		made(w, func() string { return c.f.Sponsor(b.Sponsor, b.Beneficiary, b.CapMicros) })
	}
}

// sponsorship is the route of control, which acts on a sponsorship,
// {"sponsorship"}: POST /control/hand-back (HandBack) or
// /control/end-sponsorship (EndSponsorship).
func (c *controls) sponsorship(control func(sponsorship string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Sponsorship string `json:"sponsorship"`
		}
		if decode(w, r, &b) && c.holds(w, ref{"sponsorship", b.Sponsorship}) {
			done(w, func() { control(b.Sponsorship) })
		}
	}
}

// payConflict is POST /control/pay-conflict {"payer","on"}: SetPayConflict.
func (c *controls) payConflict(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Payer string `json:"payer"`
		On    bool   `json:"on"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"account", b.Payer}) {
		done(w, func() { c.f.SetPayConflict(b.Payer, b.On) })
	}
}

// readDelay is POST /control/read-delay {"payer","delay_ms"}: SetReadDelay.
func (c *controls) readDelay(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Payer   string `json:"payer"`
		DelayMS int64  `json:"delay_ms"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"account", b.Payer}) {
		done(w, func() { c.f.SetReadDelay(b.Payer, time.Duration(b.DelayMS)*time.Millisecond) })
	}
}

// suspension is POST /control/suspension
// {"account","unpaid_since","reclaim_at"}: SetSuspension.
func (c *controls) suspension(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Account     string `json:"account"`
		UnpaidSince int64  `json:"unpaid_since"`
		ReclaimAt   int64  `json:"reclaim_at"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"account", b.Account}) {
		done(w, func() { c.f.SetSuspension(b.Account, b.UnpaidSince, b.ReclaimAt) })
	}
}

// reclaim is POST /control/reclaim {"account","answer"}: SetReclaim.
func (c *controls) reclaim(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Account string          `json:"account"`
		Answer  account.Reclaim `json:"answer"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"account", b.Account}) {
		done(w, func() { c.f.SetReclaim(b.Account, b.Answer) })
	}
}

// itemControl is the route of control, which acts on the usage item of an
// event id, {"event_id"}: POST /control/hold (Hold) or /control/release
// (Release). An event id names no item the fake must hold, so none is
// looked up: the control refuses one it may not act on.
func itemControl(control func(eventID string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			EventID string `json:"event_id"`
		}
		if decode(w, r, &b) {
			done(w, func() { control(b.EventID) })
		}
	}
}

// reject is POST /control/reject {"event_id","reason"}: Reject.
func (c *controls) reject(w http.ResponseWriter, r *http.Request) {
	var b struct {
		EventID string `json:"event_id"`
		Reason  string `json:"reason"`
	}
	if decode(w, r, &b) {
		done(w, func() { c.f.Reject(b.EventID, b.Reason) })
	}
}

// freezeCharges is POST /control/freeze-charges {}: FreezeCharges.
func (c *controls) freezeCharges(w http.ResponseWriter, r *http.Request) {
	var b struct{}
	if decode(w, r, &b) {
		done(w, c.f.FreezeCharges)
	}
}

// items is GET /control/items: Items, as {"items"}.
func (c *controls) items(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Items []account.Item `json:"items"`
	}{c.f.Items()})
}

// head is GET /control/head: Head, as {"head"}.
func (c *controls) head(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Head account.Cursor `json:"head"`
	}{c.f.Head()})
}

// prune is POST /control/prune {"through"}: Prune.
func (c *controls) prune(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Through account.Cursor `json:"through"`
	}
	if decode(w, r, &b) {
		done(w, func() { c.f.Prune(b.Through) })
	}
}

// snapshot is POST /control/snapshot {}: Snapshot, kept under a new random
// id, which it answers.
func (c *controls) snapshot(w http.ResponseWriter, r *http.Request) {
	var b struct{}
	if decode(w, r, &b) {
		made(w, func() string {
			id, s := newID(), c.f.Snapshot()
			c.mu.Lock()
			defer c.mu.Unlock()
			c.snapshots[id] = s
			return id
		})
	}
}

// restore is POST /control/restore {"id"}: Restore of the snapshot kept
// under id, which stays kept; an id that keeps none is 404 not_found.
func (c *controls) restore(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &b) {
		return
	}
	c.mu.Lock()
	s, ok := c.snapshots[b.ID]
	c.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no snapshot "+strconv.Quote(b.ID))
		return
	}
	done(w, func() { c.f.Restore(s) })
}

// fail is POST /control/fail {"route","status","code","times"}: Fail.
func (c *controls) fail(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Route  string `json:"route"`
		Status int    `json:"status"`
		Code   string `json:"code"`
		Times  int    `json:"times"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"route", b.Route}) {
		done(w, func() { c.f.Fail(b.Route, b.Status, b.Code, b.Times) })
	}
}

// loseAnswers is POST /control/lose-answers {"route","times"}: LoseAnswers.
func (c *controls) loseAnswers(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Route string `json:"route"`
		Times int    `json:"times"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"route", b.Route}) {
		done(w, func() { c.f.LoseAnswers(b.Route, b.Times) })
	}
}

// delay is POST /control/delay {"route","delay_ms"}: Delay.
func (c *controls) delay(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Route   string `json:"route"`
		DelayMS int64  `json:"delay_ms"`
	}
	if decode(w, r, &b) && c.holds(w, ref{"route", b.Route}) {
		done(w, func() { c.f.Delay(b.Route, time.Duration(b.DelayMS)*time.Millisecond) })
	}
}

// user is POST /control/user {"login"}: User, as {"user","account",
// "principal"}.
func (c *controls) user(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Login string `json:"login"`
	}
	if !decode(w, r, &b) {
		return
	}
	var a struct {
		User      string `json:"user"`
		Account   string `json:"account"`
		Principal string `json:"principal"`
	}
	if !refused(w, func() { a.User, a.Account, a.Principal = c.f.User(b.Login) }) {
		writeJSON(w, http.StatusOK, a)
	}
}

// member is POST /control/member {"account","user","role"}: Member, as
// {"principal"}.
func (c *controls) member(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Account string `json:"account"`
		User    string `json:"user"`
		Role    string `json:"role"`
	}
	if !decode(w, r, &b) || !c.holds(w, ref{"account", b.Account}, ref{"user", b.User}) {
		return
	}
	var principal string
	if !refused(w, func() { principal = c.f.Member(b.Account, b.User, b.Role) }) {
		writeJSON(w, http.StatusOK, struct {
			Principal string `json:"principal"`
		}{principal})
	}
}

// mgmtKey is POST /control/mgmt-key {"principal","scopes"}: MgmtKey, as
// {"token"}.
func (c *controls) mgmtKey(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Principal string   `json:"principal"`
		Scopes    []string `json:"scopes"`
	}
	if !decode(w, r, &b) || !c.holds(w, ref{"principal", b.Principal}) {
		return
	}
	var token string
	if !refused(w, func() { token = c.f.MgmtKey(b.Principal, b.Scopes...) }) {
		writeJSON(w, http.StatusOK, struct {
			Token string `json:"token"`
		}{token})
	}
}

// emailCode is GET /control/email-code?address=<address>: EmailCode, as
// {"code"}; 404 not_found while no code is pending for the address.
func (c *controls) emailCode(w http.ResponseWriter, r *http.Request) {
	address := r.URL.Query().Get("address")
	code, ok := c.f.EmailCode(address)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no code pending for "+strconv.Quote(address))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Code string `json:"code"`
	}{code})
}
