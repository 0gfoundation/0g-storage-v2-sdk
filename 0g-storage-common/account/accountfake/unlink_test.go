package accountfake

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// deleteAs is the fake's answer to a DELETE of uri bearing token as its
// session; none when token is "".
func deleteAs(t *testing.T, f *Fake, token, uri string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodDelete, uri, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	f.ServeHTTP(rec, r)
	return rec
}

// linkEmail links address to the user token is a session of, by its mailed
// code.
func linkEmail(t *testing.T, f *Fake, token, address string) {
	t.Helper()
	postAs(t, f, token, linkStart, `{"address":"`+address+`"}`)
	code, _ := f.EmailCode(address)
	if rec := postAs(t, f, token, linkRoute, emailLinkBody(address, code)); rec.Code != http.StatusNoContent {
		t.Fatalf("link %s: %d %s", address, rec.Code, rec.Body)
	}
}

// A signed-in user unlinks an email login as the service's unlink does: the
// address, in any case, is removed, 204 and no body, so it signs in to the
// user no more; every session of the user ends; and an account the address
// alone bound is unbound, an account event, while one another email of an
// owner's still binds stays bound.
func TestFakeUnlinksAnEmailLogin(t *testing.T) {
	f, _, user, personal, token := linkWorld(t)
	books := f.Account("org")
	f.Member(books, user, "owner")
	cy, _, _ := f.User("cy@example.com")
	f.Member(books, cy, "billing")
	linkEmail(t, f, token, "ada@example.com")
	other := sessionOf(f, user)
	head := f.Head()
	if rec := deleteAs(t, f, token, "/v1/me/logins/email/Ada@Example.COM"); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("unlink: %d %s, want 204 and no body", rec.Code, rec.Body)
	}
	if u, _, _ := f.User("ada@example.com"); u == user {
		t.Error("the address still signs in to the user")
	}
	f.mu.Lock()
	holds := f.users[user].email
	f.mu.Unlock()
	if holds {
		t.Error("the user holds an email login after the unlink")
	}
	for _, s := range []string{token, other} {
		if rec := postAs(t, f, s, linkStart, `{"address":"ada@example.com"}`); errCode(rec) != "invalid_session" {
			t.Errorf("a session of the user after the unlink: %d %s, want 401 invalid_session", rec.Code, rec.Body)
		}
	}
	if f.emailBound(personal) || !f.emailBound(books) {
		t.Errorf("email_bound: personal %v, books %v; want false, true", f.emailBound(personal), f.emailBound(books))
	}
	var got []account.Event
	for _, e := range f.eventsAfter(head) {
		got = append(got, account.Event{Kind: e.Kind, ID: e.ID})
	}
	if want := []account.Event{{Kind: account.KindAccount, ID: personal}}; len(got) != 1 || got[0] != want[0] {
		t.Errorf("the unlink's events %+v, want %+v", got, want)
	}
}

// An address the user does not hold, its own or another user's, is 404
// no_such_login and changes nothing; the user's last login is 409
// last_login; an address that is no email, or a kind the fake does not
// unlink, 400 bad_login. The route takes a session alone, and a failure
// asked of it answers.
func TestFakeUnlinkRefusals(t *testing.T) {
	f, _, user, _, token := linkWorld(t)
	bob, _, _ := f.User("bob@example.com")
	_, _, pp := f.User("cy@example.com")
	mk := f.MgmtKey(pp, "keys:create")
	for _, tc := range []struct {
		name, token, uri string
		status           int
		code             string
	}{
		{"an address no one holds", token, "/v1/me/logins/email/ada@example.com", http.StatusNotFound, "no_such_login"},
		{"another user's address", token, "/v1/me/logins/email/bob@example.com", http.StatusNotFound, "no_such_login"},
		{"not an address", token, "/v1/me/logins/email/nope", http.StatusBadRequest, "bad_login"},
		{"a kind the fake does not unlink", token, "/v1/me/logins/github/123", http.StatusBadRequest, "bad_login"},
		{"without a session", "", "/v1/me/logins/email/ada@example.com", http.StatusUnauthorized, "unauthenticated"},
		{"with a management key", mk, "/v1/me/logins/email/ada@example.com", http.StatusUnauthorized, "invalid_session"},
	} {
		if rec := deleteAs(t, f, tc.token, tc.uri); rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("%s: %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	if u, _, _ := f.User("bob@example.com"); u != bob {
		t.Errorf("bob's address signs in to %s, want bob's %s", u, bob)
	}
	// Bob's address is his one login: it stays.
	if rec := deleteAs(t, f, sessionOf(f, bob), "/v1/me/logins/email/bob@example.com"); rec.Code != http.StatusConflict ||
		errCode(rec) != "last_login" {
		t.Errorf("bob's last login: %d %s, want 409 last_login", rec.Code, rec.Body)
	}
	f.Fail(unlinkRoute, http.StatusServiceUnavailable, "unavailable", 1)
	if rec := deleteAs(t, f, sessionOf(f, user), "/v1/me/logins/email/ada@example.com"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("with a failure asked: %d %s, want 503", rec.Code, rec.Body)
	}
	if n := f.Calls(unlinkRoute); n == 0 {
		t.Errorf("Calls(%s) = 0, want the calls counted", unlinkRoute)
	}
}

const unlinkRoute = "DELETE /v1/me/logins/{kind}/{subject}"
