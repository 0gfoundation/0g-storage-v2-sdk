package accountfake

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// mgmtKeyRow is a bearer management key: its id, the principal it acts as,
// that principal's account, and the scopes it holds. It does not expire.
type mgmtKeyRow struct {
	id, principal, account string
	scopes                 []string
}

// actor is who calls a Bearer route (authz.Actor at 49551b2f): a user by a
// session, or a management key, with its principal's user, none for a
// service principal's.
type actor struct {
	user string
	key  mgmtKeyRow // the zero row for a session
}

// byKey says whether a management key calls.
func (a actor) byKey() bool { return a.key.id != "" }

// id is the id a's nonces are kept under (keys.actorID): a key's id, else
// a user's.
func (a actor) id() string {
	if a.byKey() {
		return a.key.id
	}
	return a.user
}

// allows says whether a may act within scope: a session acts within its
// role, which each route checks; a key within the scopes it holds.
func (a actor) allows(scope string) bool { return !a.byKey() || slices.Contains(a.key.scopes, scope) }

// Member has user join account with role owner, admin, billing or member,
// an active membership after those it holds, and is its new member
// principal's id. An unknown account or user, or a role that is none of
// those, panics: a test's mistake.
func (f *Fake) Member(account, user, role string) string {
	mustBe("a member's role", role, roles...)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustAccount(account)
	mustRow(f.users, "user", user)
	id := newID()
	f.principals[id] = principalRow{account: account, kind: "member", userID: user, role: role, status: "active"}
	f.joined[user] = append(f.joined[user], id)
	return id
}

// MgmtKey is a new live bearer management key of principal holding scopes
// (as "keys:create"), and its token: "mk-" and 32 random bytes in
// base64url. An unknown principal panics: a test's mistake.
func (f *Fake) MgmtKey(principal string, scopes ...string) string {
	var b [32]byte
	rand.Read(b[:]) // never fails: crypto/rand ends the program instead
	token := "mk-" + base64.RawURLEncoding.EncodeToString(b[:])
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.mustPrincipal(principal)
	f.mgmtKeys[token] = mgmtKeyRow{id: newID(), principal: principal, account: p.account, scopes: slices.Clone(scopes)}
	return token
}

// handleBearer registers serve at pattern for a call bearing a credential
// (bearer) that gate lets through, behind the faults asked of the route:
// they come after authentication, as on the product routes.
func (f *Fake) handleBearer(pattern string, gate func(http.Handler) http.Handler, serve http.HandlerFunc) {
	f.mux.Handle(pattern, f.bearer(gate(f.withFaults(pattern, serve))))
}

// bearer runs next for a call bearing Authorization: Bearer <token>, as the
// service's httpapi.Auth.Require does: a token starting "mk-" is a
// management key, any other a session. No credential is 401
// unauthenticated; an unknown key, or an unknown or expired session, 401
// invalid_credential. A call let through carries its actor in its context,
// for actorFrom.
func (f *Fake) bearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "a session or a key is required")
			return
		}
		a, ok := f.actorOf(token)
		if !ok {
			writeError(w, http.StatusUnauthorized, "invalid_credential", "the session, key or signature is invalid or has expired")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, a)))
	})
}

// actorOf is the actor token is, a management key's or a live session's.
func (f *Fake) actorOf(token string) (actor, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(token, "mk-") {
		k, ok := f.mgmtKeys[token]
		return actor{user: f.principals[k.principal].userID, key: k}, ok
	}
	s, ok := f.sessions[token]
	if !ok || f.now().Unix() >= s.expiresAt {
		return actor{}, false
	}
	return actor{user: s.user}, true
}

// actorKey is the context key under which bearer or session hands a route
// its actor.
type actorKey struct{}

// actorFrom is r's actor, as bearer or session found it. A request neither
// saw panics: a route wired without them would otherwise act for no one.
func actorFrom(r *http.Request) actor {
	a, ok := r.Context().Value(actorKey{}).(actor)
	if !ok {
		panic("accountfake: a route reached without bearer or session")
	}
	return a
}

// sessionOnly runs next for a session, as httpapi.SessionOnly does; a
// management key is 403 session_required.
func sessionOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if actorFrom(r).byKey() {
			writeError(w, http.StatusForbidden, "session_required", "only a session may do this")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// listing is a row of GET /v1/accounts (accountsapi's accountBody): the
// fake names no account.
type listing struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Role        string `json:"role"`
	PrincipalID string `json:"principal_id"`
}

// serveAccountList answers GET /v1/accounts, for a session, as
// accountsapi's list does: {"accounts"}, the accounts its user holds an
// active membership in, in the order it joined them, each with its status
// and that membership's role and principal.
func (f *Fake) serveAccountList(w http.ResponseWriter, r *http.Request) {
	user := actorFrom(r).user
	out := []listing{}
	f.mu.Lock()
	for _, id := range f.joined[user] {
		if p := f.principals[id]; p.status == "active" {
			out = append(out, listing{ID: p.account, Kind: f.accounts[p.account].kind, Status: f.accounts[p.account].status,
				Role: p.role, PrincipalID: id})
		}
	}
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string][]listing{"accounts": out})
}

// keyNonceRow is a registration nonce: the actor that asked for it, the
// only one it is good for (a key's id, else a user's), and when it expires,
// in unix seconds; it is good until, not at, then.
type keyNonceRow struct {
	actor     string
	expiresAt int64
}

// requireScope is a gate running next for a session, or a management key
// holding scope, as httpapi.RequireScope does; another key is 403
// missing_scope.
func requireScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !actorFrom(r).allows(scope) {
				writeError(w, http.StatusForbidden, "missing_scope", "the key lacks the "+scope+" scope")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// serveKeyNonce answers POST /v1/keys/nonce as keysapi's nonce does:
// {"nonce"}, 16 random bytes in lowercase hex, single use, good for
// NonceTTLSecs and only to the actor that asked. It reads no body.
func (f *Fake) serveKeyNonce(w http.ResponseWriter, r *http.Request) {
	id := actorFrom(r).id()
	var b [16]byte
	rand.Read(b[:]) // never fails: crypto/rand ends the program instead
	nonce := hex.EncodeToString(b[:])
	f.mu.Lock()
	f.keyNonces[nonce] = keyNonceRow{actor: id, expiresAt: f.now().Unix() + f.cfg.NonceTTLSecs}
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"nonce": nonce})
}

// registerReq is a body of POST /v1/accounts/{id}/keys (keysapi's
// createReq).
type registerReq struct {
	Type        string   `json:"type"`
	PrincipalID string   `json:"principal_id"`
	Purpose     string   `json:"purpose"`
	Name        string   `json:"name"`
	Products    []string `json:"products"`
	Scopes      []string `json:"scopes"`
	ExpiresAt   int64    `json:"expires_at"`
	Address     string   `json:"address"`
	Nonce       string   `json:"nonce"`
	Signature   string   `json:"signature"`
}

// keyBody is a key as keysapi's keyBody answers it, a signed key's: no
// token.
type keyBody struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Address     string   `json:"address,omitempty"`
	AccountID   string   `json:"account_id"`
	PrincipalID string   `json:"principal_id"`
	Kind        string   `json:"kind"`
	Purpose     string   `json:"purpose"`
	Name        string   `json:"name"`
	Products    []string `json:"products"`
	Scopes      []string `json:"scopes"`
	CreatedAt   int64    `json:"created_at"`
	ExpiresAt   int64    `json:"expires_at"`
	LastUsedAt  int64    `json:"last_used_at"`
}

// hexAddress is a key's address as a registration names it (keys.hexAddress).
var hexAddress = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

// serveRegisterKey answers POST /v1/accounts/{id}/keys for a signed product
// key, as keysapi's create and keys.RegisterSigned do: 201 with the key,
// a product key as Key makes one. The fake makes no bearer keys.
func (f *Fake) serveRegisterKey(w http.ResponseWriter, r *http.Request) {
	var req registerReq
	if !decode(w, r, &req) {
		return
	}
	if req.Type != "signed" {
		writeError(w, http.StatusBadRequest, "bad_type", "a key's type is signed or bearer")
		return
	}
	if req.Purpose == "" {
		req.Purpose = "product"
	}
	a, now := actorFrom(r), f.now().Unix()
	k := keyBody{ID: newID(), Type: "signed", Address: strings.ToLower(req.Address), AccountID: r.PathValue("id"),
		PrincipalID: req.PrincipalID, Kind: "key", Purpose: req.Purpose, Name: req.Name, Products: req.Products,
		Scopes: []string{}, CreatedAt: now, ExpiresAt: req.ExpiresAt}
	no := f.checkKey(req, now)
	if no == nil {
		no = proveKey(req, k.AccountID)
	}
	if no != nil {
		no.write(w)
		return
	}
	if no := f.keepKey(a, k, req.Nonce, now); no != nil {
		no.write(w)
		return
	}
	writeJSON(w, http.StatusCreated, k)
}

// refusal is an error answer a check gives: its status, code and message.
type refusal struct {
	status        int
	code, message string
}

// write answers r.
func (r *refusal) write(w http.ResponseWriter) { writeError(w, r.status, r.code, r.message) }

// checkKey checks what req's key is to be, as keys.checkKey does for a
// product key: purpose product, else 400 bad_purpose; products, else
// 400 bad_purpose too, each the fake's and named once, else 400
// unknown_product; no scopes, else 400 bad_purpose; an expiry ahead or
// none, else 400 bad_expiry; a name of at most 100 printable characters,
// else 400 bad_name.
func (f *Fake) checkKey(req registerReq, now int64) *refusal {
	switch {
	case req.Purpose != "product" || len(req.Products) == 0 || len(req.Scopes) > 0:
		return &refusal{http.StatusBadRequest, "bad_purpose", "a product key names products, a management key scopes"}
	}
	for i, p := range req.Products {
		if p != f.cfg.Product || slices.Contains(req.Products[:i], p) {
			return &refusal{http.StatusBadRequest, "unknown_product", "a product key names known products, each once"}
		}
	}
	if req.ExpiresAt != 0 && req.ExpiresAt <= now {
		return &refusal{http.StatusBadRequest, "bad_expiry", "the expiry has passed"}
	}
	if utf8.RuneCountInString(req.Name) > 100 || !utf8.ValidString(req.Name) || strings.ContainsFunc(req.Name, unicode.IsControl) {
		return &refusal{http.StatusBadRequest, "bad_name", "a name is at most 100 printable characters"}
	}
	return nil
}

// proveKey checks that the key at req's address signed the registration
// message for account, req's principal and nonce (keys.prove): an address
// that is not 0x and 40 hex digits is 400 bad_address, another signature
// 400 bad_proof.
func proveKey(req registerReq, acct string) *refusal {
	if !hexAddress.MatchString(req.Address) {
		return &refusal{http.StatusBadRequest, "bad_address", "an address is 0x and 40 hex digits"}
	}
	signer, err := account.Signer(account.RegistrationMessage(acct, req.PrincipalID, req.Nonce), req.Signature)
	if err != nil || !strings.EqualFold(signer.Hex(), req.Address) {
		return &refusal{http.StatusBadRequest, "bad_proof", "the signature is not the key's over the registration message"}
	}
	return nil
}

// keepKey keeps k for a, as keys.create does in one transaction: a's
// nonce, unexpired, else 400 bad_nonce; k authorized (authorize); fewer
// than MaxKeysPerPrincipal live keys of its principal, else 409
// too_many_keys; its address no key's, else 409 key_taken; only then the
// nonce taken and the key kept. A refusal changes nothing.
func (f *Fake) keepKey(a actor, k keyBody, nonce string, now int64) *refusal {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n, ok := f.keyNonces[nonce]; !ok || n.actor != a.id() || n.expiresAt <= now {
		return &refusal{http.StatusBadRequest, "bad_nonce", "the nonce is unknown, used or expired"}
	}
	if no := f.authorize(a, k.AccountID, k.PrincipalID); no != nil {
		return no
	}
	if f.liveKeys(k.PrincipalID, now) >= f.cfg.MaxKeysPerPrincipal {
		return &refusal{http.StatusConflict, "too_many_keys", "too many live keys"}
	}
	for _, kept := range f.keys {
		if kept.address == k.Address {
			return &refusal{http.StatusConflict, "key_taken", "that key is registered already"}
		}
	}
	delete(f.keyNonces, nonce)
	f.keys[k.ID] = keyRow{principal: k.PrincipalID, address: k.Address, products: slices.Clone(k.Products), expiresAt: k.ExpiresAt}
	return nil
}

// hasNonce says whether nonce is a registration nonce not yet taken.
func (f *Fake) hasNonce(nonce string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.keyNonces[nonce]
	return ok
}

// authorize lets a register a product key as principal in acct, as
// keys.authorize and withinRole do: a management key in its own account
// only, else 404 not_found; a user, by its active membership of acct, else
// 404 not_found; acct active, else 409 account_closing; principal active in
// acct, else 404 no_such_principal; and then a's own principal (a member
// principal of a's user, or a management key's own), unless its role is
// billing, or a service principal of acct when a's role is owner or admin;
// else 403 forbidden. The caller holds the mutex.
func (f *Fake) authorize(a actor, acct, principal string) *refusal {
	notFound := &refusal{http.StatusNotFound, "not_found", "no such account"}
	if a.byKey() && a.key.account != acct {
		return notFound
	}
	account, ok := f.accounts[acct]
	var role string
	if ok && a.user != "" {
		ok = false
		for _, id := range f.joined[a.user] {
			if m := f.principals[id]; m.account == acct && m.status == "active" {
				role, ok = m.role, true
			}
		}
	}
	switch {
	case !ok:
		return notFound
	case account.status != "active":
		return &refusal{http.StatusConflict, "account_closing", "the account is closing"}
	}
	p, ok := f.principals[principal]
	if !ok || p.account != acct || p.status != "active" {
		return &refusal{http.StatusNotFound, "no_such_principal", "no such principal in the account"}
	}
	own := p.kind == "member" && p.userID == a.user
	if a.byKey() {
		own = principal == a.key.principal
	}
	manages := p.kind == "service" && (role == "owner" || role == "admin")
	if !own && !manages || p.kind == "member" && role == "billing" {
		return &refusal{http.StatusForbidden, "forbidden", "your role does not allow that"}
	}
	return nil
}

// liveKeys is how many live long-lived keys principal holds now: its
// signed keys neither revoked nor expired, and its management keys. The
// caller holds the mutex.
func (f *Fake) liveKeys(principal string, now int64) int {
	n := 0
	for _, k := range f.keys {
		if k.principal == principal && !k.revoked && (k.expiresAt == 0 || k.expiresAt > now) {
			n++
		}
	}
	for _, k := range f.mgmtKeys {
		if k.principal == principal {
			n++
		}
	}
	return n
}

// idemKey is a call made with an Idempotency-Key, as the service keeps it:
// its actor ("u:" and a user's id, or "k:" and a key's), and its method,
// path and query with the key.
type idemKey struct{ who, request string }

// idemRow is the record of such a call: its body, and once it has answered,
// its status and body; status 0 while it runs.
type idemRow struct {
	body   string
	status int
	answer []byte
}

// idempotent runs next once per actor, call and Idempotency-Key, as the
// service's httpapi.Idempotency.Wrap does: a repeat with the same body gets
// the first answer with Idempotent-Replayed: true; another body is 409
// idempotency_conflict, and a repeat while the first runs 409
// idempotency_in_progress. A 5xx answer is not kept, so a repeat runs
// again. A key over 255 bytes is 400 bad_request, a body past
// BodyLimitBytes 413 body_too_large. A call without a key runs as it is.
func (f *Fake) idempotent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "the request body is too large")
			return
		case err != nil || len(key) > 255:
			writeError(w, http.StatusBadRequest, "bad_request", "the body could not be read, or the Idempotency-Key is over 255 bytes")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		at := idemKey{who: "u:" + actorFrom(r).user, request: r.Method + " " + r.URL.RequestURI() + "\n" + key}
		if a := actorFrom(r); a.byKey() {
			at.who = "k:" + a.key.id
		}
		f.mu.Lock()
		kept, seen := f.idem[at]
		if !seen {
			f.idem[at] = idemRow{body: string(body)}
		}
		f.mu.Unlock()
		if seen {
			replay(w, kept, string(body))
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		f.mu.Lock()
		if rec.Code >= http.StatusInternalServerError {
			delete(f.idem, at)
		} else {
			f.idem[at] = idemRow{body: string(body), status: rec.Code, answer: rec.Body.Bytes()}
		}
		f.mu.Unlock()
		maps.Copy(w.Header(), rec.Header())
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
}

// replay answers a repeat of the call kept records, made with body.
func replay(w http.ResponseWriter, kept idemRow, body string) {
	switch {
	case kept.body != body:
		writeError(w, http.StatusConflict, "idempotency_conflict", "this Idempotency-Key was used with another body")
	case kept.status == 0:
		writeError(w, http.StatusConflict, "idempotency_in_progress", "a call with this Idempotency-Key is still running")
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Idempotent-Replayed", "true")
		w.WriteHeader(kept.status)
		_, _ = w.Write(kept.answer)
	}
}
