// Package accountfake is the 0G account service's product API in memory, for
// tests: an http.Handler answering a product's calls as the service at
// 0gfoundation/0g-account@49551b2f does (docs/api/products.md), each call
// signed by one of the product's keys holding the route's scope. It is test
// infrastructure in a non-test package, so the tests of every module can run
// it in process; no service's main imports it.
package accountfake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// ProductKey is one of the product's own keys ([[products.keys]]): a label,
// the address that signs its calls, and the scopes it holds
// (account.ScopeLookup, ScopeUsage or ScopeSessions).
type ProductKey struct {
	Name    string
	Address common.Address
	Scopes  []string
}

// Limit is a limit the product enforces ([[products.limits]]): a quantity or
// a rate has a unit and the platform's bound, its ceiling; a flag has
// neither.
type Limit struct {
	Name, Kind, Unit string // Kind "flag" | "quantity" | "rate"
	Ceiling          int64
	Allowed          *bool // a flag's platform value; nil: on
	// The values at each level where none is set; nil: none.
	AccountDefault, PrincipalDefault, KeyDefault *int64
}

// SKU is something the product bills ([[products.skus]]); Recurring marks
// held data, billed per unit of time.
type SKU struct {
	Name, Unit string
	Recurring  bool
}

// Level is where a limit or a budget is set.
type Level string

// The levels.
const (
	LevelAccount   Level = "account"
	LevelPrincipal Level = "principal"
	LevelKey       Level = "key"
)

// Config is what the fake serves: the one product whose keys may call it, and
// the service's settings its answers follow, each named by its key in the
// service's configuration. Build it from DefaultConfig: New keeps it, so it
// must not change afterwards.
type Config struct {
	Product string       // [[products]] name
	Keys    []ProductKey // [[products.keys]]
	Limits  []Limit      // [[products.limits]]
	SKUs    []SKU        // [[products.skus]]
	// [[products]] allowance_share, the part of a payer's live balance a
	// verdict allows; max_item_micros and max_window_secs, one item's largest
	// amount and span.
	AllowanceShare               float64
	MaxItemMicros, MaxWindowSecs int64
	// [billing] max_items_per_report; max_item_age_secs, how long ago a new
	// item's window may end, and max_clock_skew_secs, how far ahead any
	// item's may.
	MaxItemsPerReport                int
	MaxItemAgeSecs, MaxClockSkewSecs int64
	// [lookup] max_principals, max_accounts and max_verdicts: the ids or the
	// entries one call names.
	MaxPrincipals, MaxAccounts, MaxVerdicts int
	// [keys] signature_skew_secs, how far a call's timestamp may be off
	// either way; [billing] grace_secs, from unpaid to reclaimable.
	SignatureSkewSecs, GraceSecs int64
	// [billing] first_read_wait_ms: how long a call waits, in all, for the
	// first balance reads of the payers it needs.
	FirstReadWait time.Duration
	// [feed] max_events, the events one read answers, and max_wait_ms, the
	// longest long-poll; retention_secs, how long a verdict that serves
	// stays asked for, getting events, once nothing asks for it (the events
	// themselves go by Prune alone).
	FeedMaxEvents  int
	FeedMaxWait    time.Duration
	FeedRetention  time.Duration
	BodyLimitBytes int64            // [server] body_limit_bytes
	Now            func() time.Time // the fake's clock; nil: time.Now
	SessionTTLSecs int64            // [session] session_ttl_secs, a session's life
	CodeTTLSecs    int64            // [auth.email] code_ttl_secs, how long a mailed code is good for
	// [auth.wallet] domain, where the console runs, which a sign-in message
	// names, a host with its port when it has one; and max_clock_skew_secs,
	// how far ahead the message's Issued At may be.
	SignInDomain   string
	SignInSkewSecs int64
	// [auth.wallet] and [keys] nonce_ttl_secs: how long a wallet's or a
	// key's nonce is good for.
	NonceTTLSecs        int64
	MaxKeysPerPrincipal int // [keys] max_keys_per_principal, a principal's live keys
}

// DefaultConfig is the service's defaults at 49551b2f for [server] (a body of
// at most 1 MiB), [keys] (signature skew 300 s), [billing] (1000 items a
// report; an item's window ending at most 300 s ahead, a new one's at most
// 604800 s ago; grace 2592000 s; a first read waited for 2 s), [lookup] (100
// ids or entries a call) and [feed] (1000 events a read, a wait of up to
// 30 s, a serving verdict nothing asks for kept 86400 s), with storage
// registered as spec §8.1, §10.3 and §16 require, not as
// config.example.toml's example storage entry: no keys, which a test lists;
// the flags upload, delete, hot and kv, on; stored_bytes, a quantity in bytes
// up to 1099511627776 (1 TiB, the ceiling storage's deployment registers);
// hot_tickets_per_minute, a rate in tickets up to 600; the SKUs storage
// (tib-hours, recurring) and hot (gib); allowance_share 1.0; max_item_micros
// 100000000; and max_window_secs 86400, at least the billing worker's
// report_window_secs. Sign-in follows the service's defaults for [session]
// (a session of 604800 s), [auth.email] (a code good for 600 s),
// [auth.wallet] (an Issued At at most 60 s ahead, a nonce good for 300 s)
// and [keys] (a nonce good for 300 s, 50 live keys a principal), the console
// at console.example. Its clock is time.Now.
func DefaultConfig() Config {
	flag := func(name string) Limit { return Limit{Name: name, Kind: "flag"} }
	return Config{
		Product: "storage",
		Limits: []Limit{flag("upload"), flag("delete"), flag("hot"), flag("kv"),
			{Name: "stored_bytes", Kind: "quantity", Unit: "bytes", Ceiling: 1 << 40},
			{Name: "hot_tickets_per_minute", Kind: "rate", Unit: "tickets", Ceiling: 600}},
		SKUs:              []SKU{{Name: "storage", Unit: "tib-hours", Recurring: true}, {Name: "hot", Unit: "gib"}},
		AllowanceShare:    1.0,
		MaxItemMicros:     100_000_000,
		MaxWindowSecs:     86_400,
		MaxItemsPerReport: 1000,
		MaxItemAgeSecs:    604_800,
		MaxClockSkewSecs:  300,
		MaxPrincipals:     100,
		MaxAccounts:       100,
		MaxVerdicts:       100,
		SignatureSkewSecs: 300,
		GraceSecs:         2_592_000,
		FirstReadWait:     2 * time.Second,
		FeedMaxEvents:     1000,
		FeedMaxWait:       30 * time.Second,
		FeedRetention:     86_400 * time.Second,
		BodyLimitBytes:    1 << 20,
		Now:               time.Now,
		SessionTTLSecs:    604_800,
		CodeTTLSecs:       600,

		SignInDomain:        "console.example",
		SignInSkewSecs:      60,
		NonceTTLSecs:        300,
		MaxKeysPerPrincipal: 50,
	}
}

// Fake is the account service in memory, serving one product. Its config and
// routes are fixed by New; its state is under one mutex, so each call and
// each control runs whole, as a transaction does at the service.
type Fake struct {
	cfg Config
	mux *http.ServeMux

	mu    sync.Mutex // guards the state and what follows it, which the routes and the controls share
	state            // what the service's database holds
	// news is closed, and replaced, as an event is kept or the state is
	// restored: the feed's waiting reads wake on it.
	news chan struct{}
	// delays are how long each payer's first balance read takes at Pay, by
	// account id (SetReadDelay); reading, the first reads under way, by
	// payer, each closed as it lands; reclaims, the answers SetReclaim set,
	// by account id; routes, the faults the controls ask of each route and
	// the calls it has taken, by its method and pattern (withFaults). None
	// is the database's, so no Snapshot holds them.
	delays   map[string]time.Duration
	reading  map[string]chan struct{}
	reclaims map[string]account.Reclaim
	routes   map[string]routeRow
}

// state is the fake's state, as the service's database holds it: what a
// Snapshot copies and Restore puts back.
type state struct {
	// The accounts, principals and keys, by id.
	accounts   map[string]accountRow
	principals map[string]principalRow
	keys       map[string]keyRow
	// The product's limits, cfg.Limits until SetProductLimits replaces them,
	// and the values set under them at each scope, by name.
	limits []Limit
	values map[scope]map[string]int64
	// The events kept for the feed, in order, and the last one's seq.
	events []account.Event
	head   account.Cursor
	// Each payer's money, by account id; the budgets set, by scope; the
	// sponsorships, by id; the entries whose verdicts were given; and the
	// reclaim clocks of the accounts they name, by id.
	payers       map[string]payerRow
	budgets      map[scope]budgetRow
	sponsorships map[string]sponsorshipRow
	asked        map[account.VerdictEntry]askedRow
	clocks       map[string]clockRow
	// The usage items kept, by event id in lower case, and those ids in
	// arrival order; the ids held or rejected on demand, in lower case, each
	// rejected with its reason; the applications of usage to spend, numbered
	// from 1: the last one's number; and the open charge window, numbered
	// from 0.
	items       map[string]itemRow
	arrived     []string
	holds       map[string]bool
	rejects     map[string]string
	seq, window int64
	// The users, by id, and by each login (signin.go); the sessions, by
	// token; the codes mailed, by email address; and the wallet nonces
	// issued, each with when it expires, in unix seconds.
	users    map[string]userRow
	logins   map[login]string
	sessions map[string]sessionRow
	codes    map[string]codeRow
	nonces   map[string]int64
	// Each user's member principals, by user id, in the order it joined
	// their accounts; the management keys, by token; and the registration
	// nonces issued, each with its actor; and the calls made with an
	// Idempotency-Key, with their answers (keys.go).
	joined    map[string][]string
	mgmtKeys  map[string]mgmtKeyRow
	keyNonces map[string]keyNonceRow
	idem      map[idemKey]idemRow
}

// New is a fake serving cfg; a nil cfg.Now is time.Now.
func New(cfg Config) *Fake {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	f := &Fake{cfg: cfg, mux: http.NewServeMux(), news: make(chan struct{}), state: state{accounts: map[string]accountRow{},
		principals: map[string]principalRow{}, keys: map[string]keyRow{}, limits: slices.Clone(cfg.Limits),
		values: map[scope]map[string]int64{}, payers: map[string]payerRow{}, budgets: map[scope]budgetRow{},
		sponsorships: map[string]sponsorshipRow{}, asked: map[account.VerdictEntry]askedRow{}, clocks: map[string]clockRow{},
		items: map[string]itemRow{}, holds: map[string]bool{}, rejects: map[string]string{}, users: map[string]userRow{},
		logins: map[login]string{}, sessions: map[string]sessionRow{},
		codes: map[string]codeRow{}, nonces: map[string]int64{}, joined: map[string][]string{}, mgmtKeys: map[string]mgmtKeyRow{},
		keyNonces: map[string]keyNonceRow{}, idem: map[idemKey]idemRow{}},
		delays: map[string]time.Duration{}, reading: map[string]chan struct{}{}, reclaims: map[string]account.Reclaim{},
		routes: map[string]routeRow{}}
	f.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such route")
	})
	lookup, usage := []string{account.ScopeLookup}, []string{account.ScopeUsage}
	for _, rt := range []struct {
		pattern string   // its method and path, as the service registers it
		scopes  []string // the calling key holds one of them
		serve   http.HandlerFunc
	}{
		{"GET /v1/feed", []string{account.ScopeLookup, account.ScopeSessions}, f.serveFeed},
		{"GET /v1/keys/{address}", lookup, f.serveKey},
		{"POST /v1/principals:lookup", lookup, f.servePrincipals},
		{"POST /v1/accounts:lookup", lookup, f.serveAccounts},
		{"POST /v1/verdicts", lookup, f.serveVerdicts},
		{"POST /v1/reclaim:check", lookup, f.serveReclaim},
		{"POST /v1/usage", usage, f.serveReport},
		{"POST /v1/usage:void", usage, f.serveVoid},
	} {
		f.mux.Handle(rt.pattern, f.authenticate(rt.scopes, f.withFaults(rt.pattern, rt.serve)))
	}
	// The sign-in routes, which no product calls: unauthenticated, as at the
	// service.
	for _, rt := range []struct {
		pattern string
		serve   http.HandlerFunc
	}{
		{"POST /v1/auth/email/start", f.serveEmailStart},
		{"POST /v1/auth/email/verify", f.serveEmailVerify},
		{"POST /v1/auth/wallet/nonce", f.serveWalletNonce},
		{"POST /v1/auth/wallet/verify", f.serveWalletVerify},
	} {
		f.mux.Handle(rt.pattern, f.withFaults(rt.pattern, rt.serve))
	}
	// The account routes, which no product calls: for a session or a
	// management key, as at the service.
	f.handleBearer("GET /v1/accounts", sessionOnly, f.serveAccountList)
	f.handleBearer("POST /v1/keys/nonce", requireScope("keys:create"), f.serveKeyNonce)
	f.handleBearer("POST /v1/accounts/{id}/keys", requireScope("keys:create"), f.idempotent(http.HandlerFunc(f.serveRegisterKey)).ServeHTTP)
	// The signed-in user's routes: for a session alone, as at the service.
	f.handleSession("POST /v1/me/logins/email/start", f.serveLinkStart)
	f.handleSession("POST /v1/me/logins", f.serveLink)
	f.handleSession("DELETE /v1/me/logins/{kind}/{subject}", f.serveUnlink)
	return f
}

// ServeHTTP answers the product API, sign-in, the account routes and the
// signed-in user's: a product route for a call signed by a key holding its
// scope, a sign-in route for any call, an account route for a call bearing a
// credential, a signed-in user's for a session, the body read up to
// BodyLimitBytes, behind the faults asked of the route (withFaults); a path
// the service does not route is 404 not_found.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, f.cfg.BodyLimitBytes)
	f.mux.ServeHTTP(w, r)
}

// now is the fake's clock.
func (f *Fake) now() time.Time { return f.cfg.Now() }

// authenticate runs next for a call signed by a key holding any of scopes, as
// the service's httpapi.ProductAuth.RequireAny does: no signature is 401
// unauthenticated; a body past the limit 413 body_too_large; a timestamp more
// than SignatureSkewSecs off the fake's clock, a malformed signature or a
// signer that is none of the keys 401 invalid_credential; a key holding none
// of scopes 403 missing_scope, whatever the other keys hold. A call let
// through carries its key in its context, for signer. A call is not
// recorded as used: the same signed call is taken again.
func (f *Fake) authenticate(scopes []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(account.SignatureHeader) == "" {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "a product's signature is required")
			return
		}
		signer, _, err := account.VerifyRequest(r, f.now(), time.Duration(f.cfg.SignatureSkewSecs)*time.Second)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "the request body is too large")
			return
		}
		k, ok := f.productKey(signer)
		switch {
		case err != nil, !ok:
			writeError(w, http.StatusUnauthorized, "invalid_credential", "the signature is not a product's, or has expired")
			return
		case !k.holds(scopes...):
			writeError(w, http.StatusForbidden, "missing_scope", "the product's key lacks the "+strings.Join(scopes, " or ")+" scope")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), signerKey{}, k)))
	})
}

// signerKey is the context key under which authenticate hands a route the
// product key that signed its call.
type signerKey struct{}

// signer is the product key that signed r, as authenticate found it
// (httpapi.ProductKeyFrom at 49551b2f). A request authenticate never saw
// panics: a route wired without it would otherwise act for a key of no
// scope.
func signer(r *http.Request) ProductKey {
	k, ok := r.Context().Value(signerKey{}).(ProductKey)
	if !ok {
		panic("accountfake: a route reached without authenticate")
	}
	return k
}

// productKey is the product's key at signer.
func (f *Fake) productKey(signer common.Address) (ProductKey, bool) {
	i := slices.IndexFunc(f.cfg.Keys, func(k ProductKey) bool { return k.Address == signer })
	if i < 0 {
		return ProductKey{}, false
	}
	return f.cfg.Keys[i], true
}

// holds says whether k holds any of scopes.
func (k ProductKey) holds(scopes ...string) bool {
	return slices.ContainsFunc(scopes, func(s string) bool { return slices.Contains(k.Scopes, s) })
}

// decode decodes r's body into v as the service's httpapi.Decode does. On
// failure it answers 413 body_too_large for a body past the limit, else 400
// invalid_json, and reports false. Only the routes authenticate does not
// guard meet the 413 here, the sign-in, account and signed-in user's
// routes: authenticate reads a product route's body whole first and answers
// that 413 itself, and the control endpoint sets no limit.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	err := decodeJSON(r.Body, v)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "the request body is too large")
	case err != nil:
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
	}
	return err == nil
}

// decodeJSON decodes body into v as httpapi.DecodeJSON does: exactly one JSON
// value, with no field v lacks. The rest of the body is read too, so a body
// past the limit fails though a whole value fits within it.
func decodeJSON(body io.Reader, v any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	rest, err := io.ReadAll(io.MultiReader(dec.Buffered(), body))
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

// errorBody is every error answer, as the service writes it:
// {"error":{"code","message"}}.
type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeError answers status with the service's error body: a stable code and
// a human message.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{errorDetail{code, message}})
}

// writeJSON answers status with v as its JSON body.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
