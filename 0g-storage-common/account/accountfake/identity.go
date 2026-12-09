package accountfake

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// accountRow is an account as the fake keeps it.
type accountRow struct {
	kind       string // personal | org
	status     string // active | closing | closed
	emailBound bool   // an owner or a billing manager of it holds an email login
}

// body is the account id as a lookup answers it (accountBody).
func (a accountRow) body(id string) account.Account {
	return account.Account{ID: id, Kind: a.kind, Status: a.status, EmailBound: a.emailBound}
}

// principalRow is a principal of an account: a member, with its user and
// role, or a service, with neither.
type principalRow struct {
	account, kind, userID, role string
	status                      string // active | removed
}

// keyRow is a signed product key of a principal.
type keyRow struct {
	principal string
	address   string // "0x" and 40 hex digits, in lower case
	products  []string
	expiresAt int64 // unix seconds; 0 for none
	revoked   bool
}

// scope is where limit values are set: an account, a principal or a key.
type scope struct {
	level Level
	id    string
}

// roles are a member's roles (authz.Role at 49551b2f).
var roles = []string{"owner", "admin", "billing", "member"}

// Account is a new active account of kind, "personal" or "org", whose email
// is bound to no one, and its id.
func (f *Fake) Account(kind string) string {
	mustBe("account kind", kind, "personal", "org")
	f.mu.Lock()
	defer f.mu.Unlock()
	id := newID()
	f.accounts[id] = accountRow{kind: kind, status: "active"}
	return id
}

// Principal is a new active principal of account, and its id: a "member"
// with role owner, admin, billing or member, its user a new id; or a
// "service", with role "" and no user.
func (f *Fake) Principal(account, kind, role string) string {
	switch kind {
	case "member":
		mustBe("a member's role", role, roles...)
	case "service":
		mustBe("a service's role", role, "")
	default:
		mustBe("principal kind", kind, "member", "service")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustAccount(account)
	p := principalRow{account: account, kind: kind, role: role, status: "active"}
	if kind == "member" {
		p.userID = newID()
	}
	id := newID()
	f.principals[id] = p
	return id
}

// Key is a new signed product key of principal at addr, naming products, and
// its id; it does not expire. As at the service, an address is one key,
// ever, and a product key names a product at least.
func (f *Fake) Key(principal string, addr common.Address, products ...string) string {
	if len(products) == 0 {
		panic("accountfake: a product key names a product at least")
	}
	address := strings.ToLower(addr.Hex())
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustPrincipal(principal)
	for _, k := range f.keys {
		if k.address == address {
			panic("accountfake: " + address + " is a key's address already")
		}
	}
	id := newID()
	f.keys[id] = keyRow{principal: principal, address: address, products: slices.Clone(products)}
	return id
}

// SetAccountStatus sets account's status, active, closing or closed: an
// account event.
func (f *Fake) SetAccountStatus(account, status string) {
	mustBe("account status", status, "active", "closing", "closed")
	f.changeAccount(account, func(a *accountRow) { a.status = status })
}

// SetEmailBound sets whether an owner or a billing manager of account holds
// an email login: an account event.
func (f *Fake) SetEmailBound(account string, bound bool) {
	f.changeAccount(account, func(a *accountRow) { a.emailBound = bound })
}

// SetRole sets the role of principal, a member, to owner, admin, billing or
// member: a principal event.
func (f *Fake) SetRole(principal, role string) {
	mustBe("a member's role", role, roles...)
	f.changePrincipal(principal, func(p *principalRow) {
		mustBe("the kind of a principal with a role", p.kind, "member")
		p.role = role
	})
}

// RemovePrincipal removes principal, which answers with status removed from
// then on: a principal event.
func (f *Fake) RemovePrincipal(principal string) {
	f.changePrincipal(principal, func(p *principalRow) { p.status = "removed" })
}

// RevokeKey revokes key: a key event.
func (f *Fake) RevokeKey(key string) {
	f.changeKey(key, func(k *keyRow) { k.revoked = true })
}

// ExpireKey sets key's expiry to at, from when it is revoked: a key event.
func (f *Fake) ExpireKey(key string, at time.Time) {
	f.changeKey(key, func(k *keyRow) { k.expiresAt = at.Unix() })
}

// SetLimit sets the product's limit name to value at level for id, as the
// service's limits.Set takes it: a flag's value 0 (off) or 1 (on), a
// quantity's or a rate's from 0 to its ceiling, and at a key only for a key
// naming the product. It is an event of the level's kind: account,
// principal or key.
func (f *Fake) SetLimit(level Level, id, name string, value int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	kind := f.mustScope(level, id)
	if level == LevelKey && !slices.Contains(f.keys[id].products, f.cfg.Product) {
		panic(fmt.Sprintf("accountfake: the key %q does not use the product %q", id, f.cfg.Product))
	}
	i := slices.IndexFunc(f.limits, func(l Limit) bool { return l.Name == name })
	if i < 0 {
		panic(fmt.Sprintf("accountfake: the product has no limit %q", name))
	}
	if l := f.limits[i]; l.Kind == "flag" && value != 0 && value != 1 || l.Kind != "flag" && (value < 0 || value > l.Ceiling) {
		panic(fmt.Sprintf("accountfake: %d is no value of the limit %q", value, name))
	}
	at := scope{level, id}
	if f.values[at] == nil {
		f.values[at] = map[string]int64{}
	}
	f.values[at][name] = value
	f.emit(kind, id)
	f.settle()
}

// SetProductLimits sets the product's limits ([[products.limits]]) to
// limits, as the service restarted with them: a product event.
func (f *Fake) SetProductLimits(limits []Limit) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = slices.Clone(limits)
	f.emit(account.KindProduct, f.cfg.Product)
	f.settle()
}

// changeAccount, changePrincipal and changeKey run change on the account,
// the principal or the key id, as changeRow does on its table.
func (f *Fake) changeAccount(id string, change func(*accountRow)) {
	changeRow(f, &f.accounts, account.KindAccount, id, change)
}

func (f *Fake) changePrincipal(id string, change func(*principalRow)) {
	changeRow(f, &f.principals, account.KindPrincipal, id, change)
}

func (f *Fake) changeKey(id string, change func(*keyRow)) {
	changeRow(f, &f.keys, account.KindKey, id, change)
}

// changeRow runs change on the row at id of *table, the fake's table of
// kind, keeps an event of kind about id and settles the verdicts asked for,
// under the mutex. An id not in the table panics, as change does on a
// test's mistake, changing nothing.
func changeRow[R any](f *Fake, table *map[string]R, kind, id string, change func(*R)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := mustRow(*table, kind, id)
	change(&r)
	(*table)[id] = r
	f.emit(kind, id)
	f.settle()
}

// serveKey answers GET /v1/keys/{address} as productapi.keyByAddress does:
// the bundle of the signed key at the address, its verdict given once the
// key is found, and the cursor read before it; or 404 not_found.
func (f *Fake) serveKey(w http.ResponseWriter, r *http.Request) {
	b, cursor, ok := f.keyBundle(r.PathValue("address"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such key for this product")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		account.Bundle
		Cursor account.Cursor `json:"cursor"`
	}{f.withVerdicts(r.Context(), []account.Bundle{b})[0], cursor})
}

// keyBundle is the bundle of the signed key at address, "0x" and 40 hex
// digits in any case, when it is a product key naming the fake's product, as
// lookup.KeyByAddress finds it, but for its verdict and clock
// (withVerdicts); and the cursor read before it.
func (f *Fake) keyBundle(address string) (account.Bundle, account.Cursor, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cursor := f.head
	address = strings.ToLower(address)
	for id, k := range f.keys {
		if k.address == address && slices.Contains(k.products, f.cfg.Product) {
			return f.bundle(k.principal, id), cursor, true
		}
	}
	return account.Bundle{}, 0, false
}

// bundle is the bundle of principal pid and its key kid ("" for none), as
// productapi's bundleBody but for its verdict and clock (withVerdicts):
// the key, the principal and its account, and their flags and bounds. The
// caller holds the mutex.
func (f *Fake) bundle(pid, kid string) account.Bundle {
	p := f.principals[pid]
	a := f.accounts[p.account]
	b := account.Bundle{
		Principal: account.Principal{ID: pid, Kind: p.kind, UserID: p.userID, Role: p.role, Status: p.status},
		Account:   a.body(p.account),
	}
	set := levels{account: f.valuesAt(LevelAccount, p.account), principal: f.valuesAt(LevelPrincipal, pid)}
	if kid != "" {
		k := f.keys[kid]
		// Revoked as lookup.key sets it: revoked, or expired at the fake's
		// clock, of a principal or account no longer active, or of a principal
		// who may not use products.
		revoked := k.revoked || k.expiresAt != 0 && k.expiresAt <= f.now().Unix() || p.status != "active" ||
			a.status != "active" || !usesProducts(p)
		b.Key = &account.KeyInfo{ID: kid, Type: "signed", Kind: "key", Purpose: "product",
			Products: slices.Clone(k.products), ExpiresAt: k.expiresAt, Revoked: revoked}
		set.key = f.valuesAt(LevelKey, kid)
	}
	b.Flags, b.Limits = evaluate(f.limits, set, p.role)
	return b
}

// withVerdicts are bundles, each with the fresh verdict of its account,
// principal and key ("" for none) and its account's reclaim clock while it
// is suspended, as productapi's withVerdicts at 49551b2f gives them once
// the bundles and their cursor are read (fresh), under ctx.
func (f *Fake) withVerdicts(ctx context.Context, bundles []account.Bundle) []account.Bundle {
	entries := make([]account.VerdictEntry, len(bundles))
	for i, b := range bundles {
		entries[i] = account.VerdictEntry{AccountID: b.Account.ID, PrincipalID: b.Principal.ID}
		if b.Key != nil {
			entries[i].KeyID = b.Key.ID
		}
	}
	verdicts, suspensions, _ := f.fresh(ctx, entries)
	for i := range bundles {
		bundles[i].Verdict, bundles[i].Suspension = verdicts[i], suspensions[i]
	}
	return bundles
}

// usesProducts says whether p may use products, as lookup's usesProducts: a
// service, or a member whose role may (authz.UseProducts); a billing manager
// touches no data.
func usesProducts(p principalRow) bool {
	return p.kind == "service" || slices.Contains([]string{"owner", "admin", "member"}, p.role)
}

// servePrincipals answers POST /v1/principals:lookup as
// productapi.principals does: the bundles of the principals the body names,
// their verdicts given once they are found, and the cursor read before
// them.
func (f *Fake) servePrincipals(w http.ResponseWriter, r *http.Request) {
	ids, ok := lookupIDs(w, r, f.cfg.MaxPrincipals, "principals")
	if !ok {
		return
	}
	list, cursor := f.principalBundles(ids)
	writeJSON(w, http.StatusOK, struct {
		Principals []account.Bundle `json:"principals"`
		Cursor     account.Cursor   `json:"cursor"`
	}{f.withVerdicts(r.Context(), list), cursor})
}

// principalBundles are the bundles of the principals ids names, each once,
// of any account, removed or not, one unknown left out, as lookup.Principals
// has them, but for their verdicts and clocks (withVerdicts); and the
// cursor read before them.
func (f *Fake) principalBundles(ids []string) ([]account.Bundle, account.Cursor) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cursor, out, seen := f.head, []account.Bundle{}, map[string]bool{}
	for _, id := range ids {
		if _, ok := f.principals[id]; ok && !seen[id] {
			seen[id] = true
			out = append(out, f.bundle(id, ""))
		}
	}
	return out, cursor
}

// serveAccounts answers POST /v1/accounts:lookup as productapi.accounts
// does: the entries of the accounts the body names, each with its own
// verdict, of no principal and no key, and its reclaim clock while it is
// suspended, given once they are found (fresh), and the cursor read before
// them.
func (f *Fake) serveAccounts(w http.ResponseWriter, r *http.Request) {
	ids, ok := lookupIDs(w, r, f.cfg.MaxAccounts, "accounts")
	if !ok {
		return
	}
	list, cursor := f.accountEntries(ids)
	entries := make([]account.VerdictEntry, len(list))
	for i, e := range list {
		entries[i] = account.VerdictEntry{AccountID: e.Account.ID}
	}
	verdicts, suspensions, _ := f.fresh(r.Context(), entries)
	for i := range list {
		list[i].Verdict, list[i].Suspension = verdicts[i], suspensions[i]
	}
	writeJSON(w, http.StatusOK, struct {
		Accounts []entryBody    `json:"accounts"`
		Cursor   account.Cursor `json:"cursor"`
	}{list, cursor})
}

// entryBody is an account's entry as the service writes it
// (accountEntryBody): account.Entry and the account level's bounds, which
// storage does not read.
type entryBody struct {
	account.Entry
	Limits map[string]int64 `json:"limits"`
}

// accountEntries are the entries of the accounts ids names, each once,
// closing or not, one unknown left out, as lookup.Accounts has them, but for
// their verdicts and clocks (serveAccounts); and the cursor read before
// them. An entry is the account by itself, none of its principals acting:
// its flags and bounds at the account level alone (productapi's
// accountEntryBody).
func (f *Fake) accountEntries(ids []string) ([]entryBody, account.Cursor) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cursor, out, seen := f.head, []entryBody{}, map[string]bool{}
	for _, id := range ids {
		a, ok := f.accounts[id]
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		e := entryBody{Entry: account.Entry{Account: a.body(id)}}
		e.Flags, e.Limits = evaluateAccount(f.limits, f.valuesAt(LevelAccount, id))
		out = append(out, e)
	}
	return out, cursor
}

// lookupIDs are the ids a lookup's body, {"ids"}, names, decoded as the
// service decodes it; more than most is 400 too_many_ids, a lookup naming at
// most that many of what. False when it answered.
func lookupIDs(w http.ResponseWriter, r *http.Request, most int, what string) ([]string, bool) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decode(w, r, &req) {
		return nil, false
	}
	if len(req.IDs) > most {
		writeError(w, http.StatusBadRequest, "too_many_ids", "a lookup names at most "+strconv.Itoa(most)+" "+what)
		return nil, false
	}
	return req.IDs, true
}

// valuesAt are the limit values set at level for id, by name: an empty map,
// not nil, when none is.
func (f *Fake) valuesAt(level Level, id string) map[string]int64 {
	if v := f.values[scope{level, id}]; v != nil {
		return v
	}
	return map[string]int64{}
}

// levels are the limit values set at an account, a principal and a key, by
// name, as limits.Values: key is nil for no key (a principal's bundle),
// whose level then does not bound.
type levels struct{ account, principal, key map[string]int64 }

// evaluate is limits.Evaluate at 49551b2f: what the product enforces under
// limits for a principal of role. A flag is on unless the platform turns it
// off, or the account, the principal or the key does by its value or its
// default there, and never for a billing manager, who touches no data. A
// quantity or a rate is bounded at each level by the value set, else the
// level's default, within the ceiling, and by the ceiling alone with
// neither.
func evaluate(limits []Limit, set levels, role string) (map[string]bool, map[string]account.Bounds) {
	flags, bounds := map[string]bool{}, map[string]account.Bounds{}
	for _, l := range limits {
		keyDefault := l.KeyDefault
		if set.key == nil {
			keyDefault = nil
		}
		at := []*int64{pick(set.account, l.Name, l.AccountDefault), pick(set.principal, l.Name, l.PrincipalDefault),
			pick(set.key, l.Name, keyDefault)}
		if l.Kind == "flag" {
			on := (l.Allowed == nil || *l.Allowed) && role != "billing"
			for _, v := range at {
				on = on && (v == nil || *v != 0)
			}
			flags[l.Name] = on
			continue
		}
		bounds[l.Name] = account.Bounds{Account: bound(at[0], l.Ceiling), Principal: bound(at[1], l.Ceiling),
			Key: bound(at[2], l.Ceiling)}
	}
	return flags, bounds
}

// evaluateAccount is limits.EvaluateAccount at 49551b2f: what the product
// enforces under limits for an account by itself, from the values set at the
// account alone. A flag is on unless the platform turns it off, or the
// account does by its value or its default there; a quantity or a rate is
// bounded as evaluate bounds the account level. No principal acts, so no
// principal's or key's value or default counts, and no role.
func evaluateAccount(limits []Limit, set map[string]int64) (map[string]bool, map[string]int64) {
	flags, bounds := map[string]bool{}, map[string]int64{}
	for _, l := range limits {
		v := pick(set, l.Name, l.AccountDefault)
		if l.Kind == "flag" {
			flags[l.Name] = (l.Allowed == nil || *l.Allowed) && (v == nil || *v != 0)
			continue
		}
		bounds[l.Name] = bound(v, l.Ceiling)
	}
	return flags, bounds
}

// pick is the value set under name, else def.
func pick(set map[string]int64, name string, def *int64) *int64 {
	if v, ok := set[name]; ok {
		return &v
	}
	return def
}

// bound is v within ceiling: the ceiling for none.
func bound(v *int64, ceiling int64) int64 {
	if v == nil || *v > ceiling {
		return ceiling
	}
	return *v
}

// newID is a random UUID (version 4) in its 36-character form, as the
// service's ids are.
func newID() string {
	var b [16]byte
	rand.Read(b[:])         // never fails: crypto/rand ends the program instead
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 9562's variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// mustBe panics unless v is one of allowed: a test's mistake.
func mustBe(what, v string, allowed ...string) {
	if !slices.Contains(allowed, v) {
		panic(fmt.Sprintf("accountfake: %s %q is none of %q", what, v, allowed))
	}
}

// mustAccount, mustPrincipal and mustKey are the account, the principal and
// the key id, read under the mutex; an unknown id panics: a test's mistake.
func (f *Fake) mustAccount(id string) accountRow     { return mustRow(f.accounts, "account", id) }
func (f *Fake) mustPrincipal(id string) principalRow { return mustRow(f.principals, "principal", id) }
func (f *Fake) mustKey(id string) keyRow             { return mustRow(f.keys, "key", id) }

// mustScope is the kind of the events about the scope at level for id,
// account, principal or key, read under the mutex; an unknown level or id
// panics: a test's mistake.
func (f *Fake) mustScope(level Level, id string) string {
	switch level {
	case LevelAccount:
		f.mustAccount(id)
		return account.KindAccount
	case LevelPrincipal:
		f.mustPrincipal(id)
		return account.KindPrincipal
	case LevelKey:
		f.mustKey(id)
		return account.KindKey
	}
	panic(fmt.Sprintf("accountfake: no level %q", level))
}

// mustRow is rows[id], a row of the fake's table of what; an id not in it
// panics.
func mustRow[R any](rows map[string]R, what, id string) R {
	r, ok := rows[id]
	if !ok {
		panic(fmt.Sprintf("accountfake: no %s %q", what, id))
	}
	return r
}
