package accountfake

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// handleSession registers serve at pattern for a call bearing a live session
// (session), behind the faults asked of the route: they come after the
// session check, as on the account routes.
func (f *Fake) handleSession(pattern string, serve http.HandlerFunc) {
	f.mux.Handle(pattern, f.session(f.withFaults(pattern, serve)))
}

// session runs next for a call bearing Authorization: Bearer <session>, as
// the service's httpapi.RequireSession does: no credential is 401
// unauthenticated; an unknown or expired session, a management key among
// them, 401 invalid_session. A call let through carries its user's actor in
// its context, for actorFrom.
func (f *Fake) session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "a session is required")
			return
		}
		a, ok := f.actorOf(token)
		if !ok || a.byKey() {
			writeError(w, http.StatusUnauthorized, "invalid_session", "the session is invalid or has expired")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, a)))
	})
}

// serveLinkStart answers POST /v1/me/logins/email/start {"address"} as
// authapi.linkStart does for an email: a code mailed to the address, as
// serveEmailStart mails one; 202 and no body. An address that is no email
// is 400 bad_login. The fake keeps no rate limits.
func (f *Fake) serveLinkStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
	}
	if !decode(w, r, &req) {
		return
	}
	l, err := emailLogin(req.Address)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_login", errBadLogin.Error())
		return
	}
	f.mailCode(l)
	w.WriteHeader(http.StatusAccepted)
}

// serveLink answers POST /v1/me/logins as authapi.link does for an email
// login, {"kind":"email","address","code"}: the address's pending code is
// used up as serveEmailVerify uses it (a wrong one is 401 bad_code and left
// pending), then the login is linked to the session's user, 204. A login
// the user holds already is kept as it is; one another user holds is 409
// login_taken. A link makes the user hold an email login, which binds each
// active account it owns or manages billing of: an account event for each
// that was not bound, in id order. An address that is no email is 400
// bad_login; so is any other kind, which the fake does not link. The fake
// keeps no lockouts.
func (f *Fake) serveLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind      string `json:"kind"`
		Address   string `json:"address,omitempty"`
		Code      string `json:"code,omitempty"`
		State     string `json:"state,omitempty"`
		Message   string `json:"message,omitempty"`
		Signature string `json:"signature,omitempty"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Kind != "email" {
		writeError(w, http.StatusBadRequest, "bad_login", "the fake links email logins alone")
		return
	}
	l, err := emailLogin(req.Address)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_login", errBadLogin.Error())
		return
	}
	if !f.useCode(l, req.Code) {
		writeError(w, http.StatusUnauthorized, "bad_code", "the code is wrong or has expired")
		return
	}
	user := actorFrom(r).user
	f.mu.Lock()
	defer f.mu.Unlock()
	if holder, ok := f.logins[l]; ok {
		if holder != user {
			writeError(w, http.StatusConflict, "login_taken", "another user holds that login")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f.logins[l] = user
	u := f.users[user]
	u.email = true
	f.users[user] = u
	f.bindAccountsOf(user)
	w.WriteHeader(http.StatusNoContent)
}

// bindAccountsOf marks email_bound each active account user owns or manages
// billing of that was not, keeping an account event for each, in id order,
// and settles the verdicts asked for. The caller holds the mutex.
func (f *Fake) bindAccountsOf(user string) {
	var bound []string
	for _, id := range f.joined[user] {
		p := f.principals[id]
		if a := f.accounts[p.account]; p.status == "active" && (p.role == "owner" || p.role == "billing") && !a.emailBound {
			a.emailBound = true
			f.accounts[p.account] = a
			bound = append(bound, p.account)
		}
	}
	slices.Sort(bound)
	for _, id := range slices.Compact(bound) {
		f.emit(account.KindAccount, id)
	}
	if len(bound) > 0 {
		f.settle()
	}
}
