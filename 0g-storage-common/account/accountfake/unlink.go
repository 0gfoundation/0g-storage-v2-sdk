package accountfake

import (
	"net/http"
	"slices"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// serveUnlink answers DELETE /v1/me/logins/{kind}/{subject} as
// authapi.unlink does for an email login: the address, normalized as
// emailLogin has it, is removed from the session's user, 204, and every
// session of the user ends. An address the user does not hold is 404
// no_such_login; the user's last login is 409 last_login, as every login
// the fake keeps signs in. One that is no email is 400 bad_login; so is any
// other kind, which the fake does not unlink. An account the address alone
// bound is unbound (unbindAccountsOf).
func (f *Fake) serveUnlink(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("kind") != "email" {
		writeError(w, http.StatusBadRequest, "bad_login", "the fake unlinks email logins alone")
		return
	}
	l, err := emailLogin(r.PathValue("subject"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_login", errBadLogin.Error())
		return
	}
	user := actorFrom(r).user
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.logins[l] != user {
		writeError(w, http.StatusNotFound, "no_such_login", "you hold no such login")
		return
	}
	held := 0
	email := false
	for k, u := range f.logins {
		if u == user && k != l {
			held++
			email = email || k.email
		}
	}
	if held == 0 {
		writeError(w, http.StatusConflict, "last_login", "your last login that signs in cannot be removed")
		return
	}
	delete(f.logins, l)
	u := f.users[user]
	u.email = email
	f.users[user] = u
	for token, s := range f.sessions {
		if s.user == user {
			delete(f.sessions, token)
		}
	}
	f.unbindAccountsOf(user)
	w.WriteHeader(http.StatusNoContent)
}

// unbindAccountsOf marks email_bound no more each active account user owns
// or manages billing of that no active owner or billing manager holding an
// email login binds now, keeping an account event for each, in id order,
// and settles the verdicts asked for. The caller holds the mutex.
func (f *Fake) unbindAccountsOf(user string) {
	binds := func(p principalRow) bool { return p.status == "active" && (p.role == "owner" || p.role == "billing") }
	var unbound []string
	for _, id := range f.joined[user] {
		p := f.principals[id]
		if a := f.accounts[p.account]; !binds(p) || !a.emailBound {
			continue
		}
		still := false
		for _, q := range f.principals {
			still = still || q.account == p.account && q.kind == "member" && binds(q) && f.users[q.userID].email
		}
		if !still {
			a := f.accounts[p.account]
			a.emailBound = false
			f.accounts[p.account] = a
			unbound = append(unbound, p.account)
		}
	}
	slices.Sort(unbound)
	for _, id := range slices.Compact(unbound) {
		f.emit(account.KindAccount, id)
	}
	if len(unbound) > 0 {
		f.settle()
	}
}
