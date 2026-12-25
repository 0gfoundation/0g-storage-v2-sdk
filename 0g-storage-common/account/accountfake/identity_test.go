package accountfake

import (
	"crypto/ecdsa"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// raw is the fake's answer to a call of method on uri with body, signed by
// key at the fake's clock.
func raw(t *testing.T, f *Fake, key *ecdsa.PrivateKey, method, uri, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, signed(t, key, method, uri, body, f.now()))
	return rec
}

// call is the status of the fake's answer to a call of method on uri with
// body, signed by key at the fake's clock; a 200's body is decoded into out
// as the client decodes it, with no field out lacks.
func call(t *testing.T, f *Fake, key *ecdsa.PrivateKey, method, uri, body string, out any) int {
	t.Helper()
	rec := raw(t, f, key, method, uri, body)
	if rec.Code == http.StatusOK {
		dec := json.NewDecoder(rec.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(out); err != nil {
			t.Fatalf("%s %s: decode %s: %v", method, uri, rec.Body, err)
		}
	}
	return rec.Code
}

// keyAnswer is a key lookup's answer: a bundle and the cursor read before
// it.
type keyAnswer struct {
	account.Bundle
	Cursor account.Cursor `json:"cursor"`
}

// org is a fake of DefaultConfig whose clock stands at 1 800 000 000, with
// the layout's key (lookup), and in it an org a, its admin p, and p's
// storage key k at address user.
type org struct {
	f       *Fake
	layout  *ecdsa.PrivateKey
	a, p, k string
	user    common.Address
}

func newOrg(t *testing.T) org {
	t.Helper()
	layout := newKey(t)
	cfg := DefaultConfig()
	cfg.Keys = []ProductKey{{Name: "layout", Address: addr(layout), Scopes: []string{account.ScopeLookup}}}
	cfg.Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	o := org{f: New(cfg), layout: layout, user: addr(newKey(t))}
	o.a = o.f.Account("org")
	o.p = o.f.Principal(o.a, "member", "admin")
	o.k = o.f.Key(o.p, o.user, "storage")
	return o
}

// lookupKey is the status of the layout's key lookup of address, and its
// answer when 200.
func (o org) lookupKey(t *testing.T, address string) (int, keyAnswer) {
	t.Helper()
	var got keyAnswer
	status := call(t, o.f, o.layout, http.MethodGet, "/v1/keys/"+address, "", &got)
	return status, got
}

// post is the status of the layout's call of POST path with body, and its
// answer decoded into out when 200.
func (o org) post(t *testing.T, path, body string, out any) int {
	t.Helper()
	return call(t, o.f, o.layout, http.MethodPost, path, body, out)
}

// lookupAfter is the bundle the key lookup answers for a new org's key k
// once act has run on the org.
func lookupAfter(t *testing.T, act func(o org)) account.Bundle {
	t.Helper()
	o := newOrg(t)
	act(o)
	status, got := o.lookupKey(t, o.user.Hex())
	if status != http.StatusOK {
		t.Fatalf("key lookup: %d", status)
	}
	return got.Bundle
}

// idsBody is a lookup's body naming ids.
func idsBody(ids ...string) string {
	b, _ := json.Marshal(map[string][]string{"ids": ids})
	return string(b)
}

// principalsAnswer is a principals lookup's answer.
type principalsAnswer struct {
	Principals []account.Bundle `json:"principals"`
	Cursor     account.Cursor   `json:"cursor"`
}

// accountsAnswer is an accounts lookup's answer.
type accountsAnswer struct {
	Accounts []entryBody    `json:"accounts"`
	Cursor   account.Cursor `json:"cursor"`
}

// manyIDs are n ids, none of them known.
func manyIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = "id-" + strconv.Itoa(i)
	}
	return ids
}

// uuidV4 is a random UUID in its 36-character form, as the fake mints ids.
var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// The fake's ids are random UUIDs in their 36-character form, as the
// service's are: every account, principal and key a new one.
func TestFakeMintsUUIDs(t *testing.T) {
	f := New(DefaultConfig())
	a := f.Account("org")
	p := f.Principal(a, "member", "owner")
	ids := []string{a, f.Account("personal"), p, f.Principal(a, "service", ""), f.Key(p, addr(newKey(t)), "storage")}
	seen := map[string]bool{}
	for _, id := range ids {
		if !uuidV4.MatchString(id) || seen[id] {
			t.Errorf("id %q: not a new UUIDv4 (all: %q)", id, ids)
		}
		seen[id] = true
	}
}

// panics says whether fn panics.
func panics(fn func()) (yes bool) {
	defer func() { yes = recover() != nil }()
	fn()
	return false
}

// A control given an unknown id, or anything the service would refuse,
// panics, changing nothing: it is a test's mistake.
func TestFakeControlsPanicOnMistakes(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Limits = append(cfg.Limits, Limit{Name: "bytes", Kind: "quantity", Unit: "bytes", Ceiling: 1 << 40})
	f := New(cfg)
	a := f.Account("org")
	p := f.Principal(a, "member", "owner")
	svc := f.Principal(a, "service", "")
	taken := addr(newKey(t))
	k := f.Key(p, taken, "storage")
	compute := f.Key(p, addr(newKey(t)), "compute")
	for name, control := range map[string]func(){
		"an account of kind team":           func() { f.Account("team") },
		"a principal of an unknown account": func() { f.Principal("nope", "member", "owner") },
		"a member without a role":           func() { f.Principal(a, "member", "") },
		"a service with a role":             func() { f.Principal(a, "service", "admin") },
		"a principal of kind robot":         func() { f.Principal(a, "robot", "") },
		"a key of an unknown principal":     func() { f.Key("nope", addr(newKey(t)), "storage") },
		"a key at a taken address":          func() { f.Key(p, taken, "storage") },
		"a key naming no product":           func() { f.Key(p, addr(newKey(t))) },
		"an unknown account's status":       func() { f.SetAccountStatus("nope", "closing") },
		"an account deleted":                func() { f.SetAccountStatus(a, "deleted") },
		"an unknown account's email":        func() { f.SetEmailBound("nope", true) },
		"an unknown principal's role":       func() { f.SetRole("nope", "member") },
		"a role of boss":                    func() { f.SetRole(p, "boss") },
		"a service's role":                  func() { f.SetRole(svc, "admin") },
		"an unknown principal removed":      func() { f.RemovePrincipal("nope") },
		"an unknown key revoked":            func() { f.RevokeKey("nope") },
		"an unknown key expired":            func() { f.ExpireKey("nope", f.now()) },
		"a limit at an unknown account":     func() { f.SetLimit(LevelAccount, "nope", "hot", 0) },
		"a limit at an unknown principal":   func() { f.SetLimit(LevelPrincipal, "nope", "hot", 0) },
		"a limit at an unknown key":         func() { f.SetLimit(LevelKey, "nope", "hot", 0) },
		"a limit at an unknown level":       func() { f.SetLimit("org", a, "hot", 0) },
		"a limit the product lacks":         func() { f.SetLimit(LevelKey, k, "egress", 0) },
		"storage's stored_bytes":            func() { f.SetLimit(LevelKey, k, "stored_bytes", 1) },
		"storage's kv":                      func() { f.SetLimit(LevelKey, k, "kv", 0) }, // RM-29: storage registers none
		"a flag of 2":                       func() { f.SetLimit(LevelKey, k, "hot", 2) },
		"a quantity below 0":                func() { f.SetLimit(LevelKey, k, "bytes", -1) },
		"a quantity past its ceiling":       func() { f.SetLimit(LevelKey, k, "bytes", 1<<40+1) },
		"a rate past its ceiling":           func() { f.SetLimit(LevelKey, k, "hot_tickets_per_minute", 6001) },
		"a limit at another product's key":  func() { f.SetLimit(LevelKey, compute, "hot", 0) },
	} {
		if !panics(control) {
			t.Errorf("%s: no panic", name)
		}
	}
	if head := f.Head(); head != 0 {
		t.Errorf("the controls refused left %d events", head)
	}
}

// Each change a control makes is kept as an event for the feed, at the
// fake's clock: one of kind key, principal or account about what it
// changed, or of kind product about the product, a limit at each level
// taking a flag on, a rate to 0 or a rate to its ceiling. Making an
// account, a principal or a key is none, as at the service.
func TestFakeKeepsAnEventPerChange(t *testing.T) {
	o := newOrg(t)
	if head := o.f.Head(); head != 0 {
		t.Fatalf("making an org, its admin and a key: head %d, want 0", head)
	}
	for _, tc := range []struct {
		change   func()
		kind, id string
	}{
		{func() { o.f.SetAccountStatus(o.a, "closing") }, account.KindAccount, o.a},
		{func() { o.f.SetEmailBound(o.a, true) }, account.KindAccount, o.a},
		{func() { o.f.SetRole(o.p, "member") }, account.KindPrincipal, o.p},
		{func() { o.f.RemovePrincipal(o.p) }, account.KindPrincipal, o.p},
		{func() { o.f.RevokeKey(o.k) }, account.KindKey, o.k},
		{func() { o.f.ExpireKey(o.k, o.f.now()) }, account.KindKey, o.k},
		{func() { o.f.SetLimit(LevelAccount, o.a, "hot", 1) }, account.KindAccount, o.a},
		{func() { o.f.SetLimit(LevelPrincipal, o.p, "hot_tickets_per_minute", 0) }, account.KindPrincipal, o.p},
		{func() { o.f.SetLimit(LevelKey, o.k, "hot_tickets_per_minute", 6000) }, account.KindKey, o.k},
		{func() { o.f.SetProductLimits(nil) }, account.KindProduct, "storage"},
	} {
		head := o.f.Head()
		tc.change()
		o.f.mu.Lock()
		last := o.f.events[len(o.f.events)-1]
		o.f.mu.Unlock()
		want := account.Event{Seq: head + 1, Kind: tc.kind, ID: tc.id, At: 1_800_000_000}
		if got := o.f.Head(); got != head+1 || last != want {
			t.Errorf("head %d, last event %+v; want head %d, %+v", got, last, head+1, want)
		}
	}
}

// A key lookup finds the product's signed key by its address, "0x" and 40
// hex digits in any case, as lookup.KeyByAddress at 49551b2f does: the key,
// its principal and account, their flags and bounds in the product at the
// account, the principal and the key, and the verdict of all three, with
// the cursor read before them. An address without its 0x, an unknown one,
// or a key of another product's is 404 not_found. A service's key has no
// user or role; a billing manager's is revoked, its flags all off.
func TestFakeKeyLookup(t *testing.T) {
	o := newOrg(t)
	o.f.SetLimit(LevelKey, o.k, "upload", 0)
	o.f.SetLimit(LevelPrincipal, o.p, "hot_tickets_per_minute", 60)
	compute := addr(newKey(t))
	o.f.Key(o.p, compute, "compute")
	hex := strings.ToLower(o.user.Hex()[2:])
	for _, address := range []string{"0x" + hex, o.user.Hex(), "0x" + strings.ToUpper(hex), "0X" + strings.ToUpper(hex)} {
		status, got := o.lookupKey(t, address)
		if status != http.StatusOK {
			t.Fatalf("%s: %d, want 200", address, status)
		}
		wantKey := account.KeyInfo{ID: o.k, Type: "signed", Kind: "key", Purpose: "product", Products: []string{"storage"}}
		if got.Key == nil || !reflect.DeepEqual(*got.Key, wantKey) {
			t.Errorf("%s: key %+v, want %+v", address, got.Key, wantKey)
		}
		if !uuidV4.MatchString(got.Principal.UserID) || got.Principal.UserID == o.p {
			t.Errorf("%s: user id %q, want one of its own", address, got.Principal.UserID)
		}
		wantPrincipal := account.Principal{ID: o.p, Kind: "member", UserID: got.Principal.UserID, Role: "admin", Status: "active"}
		wantAccount := account.Account{ID: o.a, Kind: "org", Status: "active"}
		if got.Principal != wantPrincipal || got.Account != wantAccount {
			t.Errorf("%s: %+v of %+v, want %+v of %+v", address, got.Principal, got.Account, wantPrincipal, wantAccount)
		}
		wantFlags := map[string]bool{"upload": false, "delete": true, "hot": true, "read": true, "publish": true}
		wantLimits := map[string]account.Bounds{"hot_tickets_per_minute": {Account: 6000, Principal: 60, Key: 6000}}
		if !maps.Equal(got.Flags, wantFlags) || !maps.Equal(got.Limits, wantLimits) {
			t.Errorf("%s: flags %v, limits %v; want %v, %v", address, got.Flags, got.Limits, wantFlags, wantLimits)
		}
		wantEntry := account.VerdictEntry{AccountID: o.a, PrincipalID: o.p, KeyID: o.k}
		if got.Verdict.VerdictEntry != wantEntry || got.Cursor != o.f.Head() {
			t.Errorf("%s: verdict of %+v, cursor %d; want %+v, %d", address, got.Verdict.VerdictEntry, got.Cursor, wantEntry, o.f.Head())
		}
	}
	for _, address := range []string{strings.ToUpper(hex), strings.ToLower(compute.Hex()), strings.ToLower(addr(newKey(t)).Hex())} {
		if rec := raw(t, o.f, o.layout, http.MethodGet, "/v1/keys/"+address, ""); rec.Code != http.StatusNotFound || errCode(rec) != "not_found" {
			t.Errorf("%s: %d %s, want 404 not_found", address, rec.Code, rec.Body)
		}
	}
	svc, svcAddr := o.f.Principal(o.a, "service", ""), addr(newKey(t))
	svcKey := o.f.Key(svc, svcAddr, "storage")
	if status, got := o.lookupKey(t, svcAddr.Hex()); status != http.StatusOK || got.Key == nil || got.Key.ID != svcKey ||
		got.Key.Revoked || got.Principal != (account.Principal{ID: svc, Kind: "service", Status: "active"}) {
		t.Errorf("a service's key: %d, %+v of %+v; want 200, %s, not revoked, of the service %s", status, got.Key,
			got.Principal, svcKey, svc)
	}
	o.f.SetRole(o.p, "billing")
	o.f.SetEmailBound(o.a, true)
	status, got := o.lookupKey(t, o.user.Hex())
	if status != http.StatusOK || got.Key == nil {
		t.Fatalf("a billing manager's key lookup: %d, key %+v; want 200 and its key", status, got.Key)
	}
	off := map[string]bool{"upload": false, "delete": false, "hot": false, "read": false, "publish": false}
	if !got.Key.Revoked || got.Principal.Role != "billing" || !maps.Equal(got.Flags, off) || !got.Account.EmailBound ||
		got.Cursor != o.f.Head() {
		t.Errorf("a billing manager's key: revoked %v, role %q, flags %v, email bound %v, cursor %d; want true, billing, %v, true, %d",
			got.Key.Revoked, got.Principal.Role, got.Flags, got.Account.EmailBound, got.Cursor, off, o.f.Head())
	}
}

// A key lookup reports the key revoked, as lookup.key at 49551b2f does, when
// it is revoked, or expired at the fake's clock, its principal removed, its
// account no longer active, or its principal one who may not use products
// (a billing manager); not for an expiry still ahead or another role.
func TestFakeRevokedKeys(t *testing.T) {
	type reported struct {
		revoked                              bool
		expiresAt                            int64
		role, principalStatus, accountStatus string
	}
	at := time.Unix(1_800_000_000, 0) // newOrg's clock
	for name, tc := range map[string]struct {
		act  func(o org)
		want reported
	}{
		"nothing done":      {func(o org) {}, reported{false, 0, "admin", "active", "active"}},
		"revoked":           {func(o org) { o.f.RevokeKey(o.k) }, reported{true, 0, "admin", "active", "active"}},
		"expired now":       {func(o org) { o.f.ExpireKey(o.k, at) }, reported{true, 1_800_000_000, "admin", "active", "active"}},
		"expiring later":    {func(o org) { o.f.ExpireKey(o.k, at.Add(time.Second)) }, reported{false, 1_800_000_001, "admin", "active", "active"}},
		"principal removed": {func(o org) { o.f.RemovePrincipal(o.p) }, reported{true, 0, "admin", "removed", "active"}},
		"account closing":   {func(o org) { o.f.SetAccountStatus(o.a, "closing") }, reported{true, 0, "admin", "active", "closing"}},
		"account closed":    {func(o org) { o.f.SetAccountStatus(o.a, "closed") }, reported{true, 0, "admin", "active", "closed"}},
		"billing manager":   {func(o org) { o.f.SetRole(o.p, "billing") }, reported{true, 0, "billing", "active", "active"}},
		"member":            {func(o org) { o.f.SetRole(o.p, "member") }, reported{false, 0, "member", "active", "active"}},
	} {
		b := lookupAfter(t, tc.act)
		got := reported{b.Key.Revoked, b.Key.ExpiresAt, b.Principal.Role, b.Principal.Status, b.Account.Status}
		if got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// ptr is a pointer to v.
func ptr(v int64) *int64 { return &v }

// testLimits are the limits of the service's limits_test product: a flag the
// platform allows, one it turns off, and a rate with level defaults under a
// ceiling of 1000.
func testLimits() []Limit {
	off := false
	return []Limit{
		{Name: "routing", Kind: "flag"},
		{Name: "beta", Kind: "flag", Allowed: &off},
		{Name: "rpm", Kind: "rate", Unit: "requests/minute", Ceiling: 1000, AccountDefault: ptr(300), KeyDefault: ptr(50)},
	}
}

// The service's TestEvaluateFlags at 49551b2f: a flag is on unless the
// platform, the account, the principal or the key turns it off; a billing
// manager's flags are all off.
func TestFakeEvaluatesFlagsAsTheService(t *testing.T) {
	for name, c := range map[string]struct {
		set  levels
		role string
		want bool
	}{
		"nothing set":         {levels{}, "member", true},
		"the account off":     {levels{account: map[string]int64{"routing": 0}}, "member", false},
		"the principal off":   {levels{principal: map[string]int64{"routing": 0}}, "member", false},
		"the key off":         {levels{key: map[string]int64{"routing": 0}}, "member", false},
		"all on":              {levels{account: map[string]int64{"routing": 1}, key: map[string]int64{"routing": 1}}, "admin", true},
		"a billing manager":   {levels{account: map[string]int64{"routing": 1}}, "billing", false},
		"a service principal": {levels{}, "", true},
	} {
		if flags, _ := evaluate(testLimits(), c.set, c.role); flags["routing"] != c.want {
			t.Errorf("%s: routing %v, want %v", name, flags["routing"], c.want)
		}
	}
	if flags, _ := evaluate(testLimits(), levels{account: map[string]int64{"beta": 1}}, "owner"); flags["beta"] {
		t.Error("a flag the platform turns off is on")
	}
}

// The service's TestEvaluateBounds at 49551b2f: a quantity or rate is
// bounded at each level by the value set, else the default, each within the
// ceiling; a level with neither is bounded by the ceiling alone. With no
// key, the key level does not bound.
func TestFakeEvaluatesBoundsAsTheService(t *testing.T) {
	rpm := func(v int64) map[string]int64 { return map[string]int64{"rpm": v} }
	for name, c := range map[string]struct {
		set  levels
		want account.Bounds
	}{
		"defaults":           {levels{key: map[string]int64{}}, account.Bounds{Account: 300, Principal: 1000, Key: 50}},
		"no key":             {levels{}, account.Bounds{Account: 300, Principal: 1000, Key: 1000}},
		"values set":         {levels{account: rpm(5), principal: rpm(20), key: rpm(5)}, account.Bounds{Account: 5, Principal: 20, Key: 5}},
		"past the ceiling":   {levels{account: rpm(5000)}, account.Bounds{Account: 1000, Principal: 1000, Key: 1000}},
		"a lower level more": {levels{account: rpm(100), key: rpm(400)}, account.Bounds{Account: 100, Principal: 1000, Key: 400}},
	} {
		if _, bounds := evaluate(testLimits(), c.set, "member"); bounds["rpm"] != c.want {
			t.Errorf("%s: %+v, want %+v", name, bounds["rpm"], c.want)
		}
	}
}

// The service's TestEvaluateAccount at 49551b2f: at the account level alone,
// a flag is on unless the platform or the account turns it off, by its value
// or its default there; a quantity or rate is bounded as a bundle's account
// level is. A principal's or a key's default counts for nothing: no
// principal acts.
func TestFakeEvaluatesTheAccountAsTheService(t *testing.T) {
	off := false
	limits := []Limit{
		{Name: "read", Kind: "flag", PrincipalDefault: ptr(0), KeyDefault: ptr(0)},
		{Name: "hot", Kind: "flag", AccountDefault: ptr(0)},
		{Name: "beta", Kind: "flag", Allowed: &off},
		{Name: "bytes", Kind: "quantity", Unit: "bytes", Ceiling: 1000, AccountDefault: ptr(300),
			PrincipalDefault: ptr(20), KeyDefault: ptr(5)},
		{Name: "rpm", Kind: "rate", Unit: "requests/minute", Ceiling: 1000},
	}
	flags := func(read, hot bool) map[string]bool { return map[string]bool{"read": read, "hot": hot, "beta": false} }
	bounds := func(bytes, rpm int64) map[string]int64 { return map[string]int64{"bytes": bytes, "rpm": rpm} }
	for name, c := range map[string]struct {
		account map[string]int64
		flags   map[string]bool
		bounds  map[string]int64
	}{
		"nothing set":      {nil, flags(true, false), bounds(300, 1000)},
		"the account off":  {map[string]int64{"read": 0}, flags(false, false), bounds(300, 1000)},
		"the account on":   {map[string]int64{"read": 1, "hot": 1, "beta": 1}, flags(true, true), bounds(300, 1000)},
		"values set":       {map[string]int64{"bytes": 5, "rpm": 0}, flags(true, false), bounds(5, 0)},
		"past the ceiling": {map[string]int64{"bytes": 5000}, flags(true, false), bounds(1000, 1000)},
	} {
		gotFlags, gotBounds := evaluateAccount(limits, c.account)
		if !maps.Equal(gotFlags, c.flags) || !maps.Equal(gotBounds, c.bounds) {
			t.Errorf("%s: flags %v, bounds %v; want %v, %v", name, gotFlags, gotBounds, c.flags, c.bounds)
		}
		_, bundle := evaluate(limits, levels{account: c.account}, "member")
		for limit, b := range bundle {
			if gotBounds[limit] != b.Account {
				t.Errorf("%s: %s is %d, a bundle's account value %d", name, limit, gotBounds[limit], b.Account)
			}
		}
	}
}

// A lookup evaluates the product's limits as they are now, SetProductLimits
// having replaced them: a flag the platform turns off, or one a level's
// default turns off; a value set at the account, else each level's default.
func TestFakeLookupsTakeTheProductsLimits(t *testing.T) {
	o := newOrg(t)
	off := false
	o.f.SetProductLimits([]Limit{
		{Name: "beta", Kind: "flag", Allowed: &off},
		{Name: "read", Kind: "flag", PrincipalDefault: ptr(0)},
		{Name: "rpm", Kind: "rate", Unit: "requests/minute", Ceiling: 1000, AccountDefault: ptr(300), PrincipalDefault: ptr(20),
			KeyDefault: ptr(50)},
	})
	o.f.SetLimit(LevelAccount, o.a, "rpm", 100)
	status, got := o.lookupKey(t, o.user.Hex())
	wantFlags := map[string]bool{"beta": false, "read": false}
	wantLimits := map[string]account.Bounds{"rpm": {Account: 100, Principal: 20, Key: 50}}
	if status != http.StatusOK || !maps.Equal(got.Flags, wantFlags) || !maps.Equal(got.Limits, wantLimits) {
		t.Errorf("the key's bundle: %d, flags %v, limits %v; want 200, %v, %v", status, got.Flags, got.Limits, wantFlags,
			wantLimits)
	}
	var principals principalsAnswer
	status = o.post(t, "/v1/principals:lookup", idsBody(o.p), &principals)
	wantLimits = map[string]account.Bounds{"rpm": {Account: 100, Principal: 20, Key: 1000}}
	if status != http.StatusOK || len(principals.Principals) != 1 || !maps.Equal(principals.Principals[0].Flags, wantFlags) ||
		!maps.Equal(principals.Principals[0].Limits, wantLimits) {
		t.Errorf("the principal's bundle: %d, %+v; want 200, flags %v, limits %v, no key level", status,
			principals.Principals, wantFlags, wantLimits)
	}
	var accounts accountsAnswer
	status = o.post(t, "/v1/accounts:lookup", idsBody(o.a), &accounts)
	wantFlags = map[string]bool{"beta": false, "read": true}
	if status != http.StatusOK || len(accounts.Accounts) != 1 || !maps.Equal(accounts.Accounts[0].Flags, wantFlags) ||
		!maps.Equal(accounts.Accounts[0].Limits, map[string]int64{"rpm": 100}) {
		t.Errorf("the account's entry: %d, %+v; want 200, flags %v, limits rpm 100, no principal's default", status,
			accounts.Accounts, wantFlags)
	}
}

// Principal and account lookups answer each id named once, as
// lookup.Principals and Accounts at 49551b2f do, and leave an unknown one
// out, with the cursor read before them; a removed principal and a closing
// account still answer. A principal's bundle has no key, so no key level
// bounds it; an account's entry is the account by itself, its flags and
// bounds at the account level alone, and its own verdict. More ids than
// [lookup] max_principals or max_accounts (100) is 400 too_many_ids; 100 is
// not.
func TestFakePrincipalAndAccountLookups(t *testing.T) {
	o := newOrg(t)
	svc := o.f.Principal(o.a, "service", "")
	o.f.SetLimit(LevelAccount, o.a, "hot", 0)
	var principals principalsAnswer
	if status := o.post(t, "/v1/principals:lookup", idsBody(svc, "not-one", svc), &principals); status != http.StatusOK {
		t.Fatalf("principals lookup: %d", status)
	}
	if len(principals.Principals) != 1 || principals.Cursor != o.f.Head() {
		t.Fatalf("principals lookup of [svc, not-one, svc]: %+v, want one bundle and cursor %d", principals, o.f.Head())
	}
	b := principals.Principals[0]
	wantPrincipal := account.Principal{ID: svc, Kind: "service", Status: "active"}
	wantFlags := map[string]bool{"upload": true, "delete": true, "hot": false, "read": true, "publish": true}
	wantBounds := map[string]account.Bounds{"hot_tickets_per_minute": {Account: 6000, Principal: 6000, Key: 6000}}
	wantEntry := account.VerdictEntry{AccountID: o.a, PrincipalID: svc}
	if b.Key != nil || b.Principal != wantPrincipal || b.Account.ID != o.a || !maps.Equal(b.Flags, wantFlags) ||
		!maps.Equal(b.Limits, wantBounds) || b.Verdict.VerdictEntry != wantEntry {
		t.Errorf("the service's bundle: %+v; want no key, %+v of %s, flags %v, limits %v, the verdict of %+v",
			b, wantPrincipal, o.a, wantFlags, wantBounds, wantEntry)
	}
	var accounts accountsAnswer
	if status := o.post(t, "/v1/accounts:lookup", idsBody(o.a, "not-one", o.a), &accounts); status != http.StatusOK {
		t.Fatalf("accounts lookup: %d", status)
	}
	if len(accounts.Accounts) != 1 || accounts.Cursor != o.f.Head() {
		t.Fatalf("accounts lookup of [a, not-one, a]: %+v, want one entry and cursor %d", accounts, o.f.Head())
	}
	e := accounts.Accounts[0]
	wantAccount := account.Account{ID: o.a, Kind: "org", Status: "active"}
	wantLimits := map[string]int64{"hot_tickets_per_minute": 6000}
	if e.Account != wantAccount || !maps.Equal(e.Flags, wantFlags) || !maps.Equal(e.Limits, wantLimits) ||
		e.Verdict.VerdictEntry != (account.VerdictEntry{AccountID: o.a}) {
		t.Errorf("the account's entry: %+v; want %+v, flags %v, limits %v, its own verdict", e, wantAccount, wantFlags, wantLimits)
	}
	o.f.RemovePrincipal(svc)
	o.f.SetAccountStatus(o.a, "closing")
	pStatus := o.post(t, "/v1/principals:lookup", idsBody(svc), &principals)
	aStatus := o.post(t, "/v1/accounts:lookup", idsBody(o.a), &accounts)
	if pStatus != http.StatusOK || len(principals.Principals) != 1 || principals.Principals[0].Principal.Status != "removed" ||
		aStatus != http.StatusOK || len(accounts.Accounts) != 1 || accounts.Accounts[0].Account.Status != "closing" {
		t.Errorf("the service removed, the account closing: %d %+v, %d %+v; want 200 and removed, 200 and closing",
			pStatus, principals.Principals, aStatus, accounts.Accounts)
	}
	for _, route := range []struct{ path, list string }{{"/v1/principals:lookup", "principals"}, {"/v1/accounts:lookup", "accounts"}} {
		rec := raw(t, o.f, o.layout, http.MethodPost, route.path, idsBody(manyIDs(101)...))
		if rec.Code != http.StatusBadRequest || errCode(rec) != "too_many_ids" {
			t.Errorf("%s of 101 ids: %d %s, want 400 too_many_ids", route.path, rec.Code, rec.Body)
		}
		rec = raw(t, o.f, o.layout, http.MethodPost, route.path, idsBody(manyIDs(100)...))
		if want := `"` + route.list + `":[]`; rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s of 100 unknown ids: %d %s, want 200 with %s", route.path, rec.Code, rec.Body, want)
		}
	}
}
