package accountfake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// postAs is the fake's answer to a POST of body to uri bearing token as its
// session; none when token is "".
func postAs(t *testing.T, f *Fake, token, uri, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, uri, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	f.ServeHTTP(rec, r)
	return rec
}

// sessionOf is a new session of user.
func sessionOf(f *Fake, user string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	token, _ := f.issueSession(user)
	return token
}

// emailLinkBody is a link's body for an email login.
func emailLinkBody(address, code string) string {
	b, _ := json.Marshal(map[string]string{"kind": "email", "address": address, "code": code})
	return string(b)
}

// eventsAfter are the events kept after head.
func (f *Fake) eventsAfter(head account.Cursor) []account.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []account.Event
	for _, e := range f.events {
		if e.Seq > head {
			out = append(out, e)
		}
	}
	return out
}

// emailBound is whether account is email_bound.
func (f *Fake) emailBound(account string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accounts[account].emailBound
}

// linkWorld is a fake whose clock stands at 1 800 000 000, settable, a
// wallet's user and its personal account, and a session of that user.
func linkWorld(t *testing.T) (f *Fake, clock *atomic.Int64, user, personal, token string) {
	t.Helper()
	clock = new(atomic.Int64)
	clock.Store(1_800_000_000)
	f, _ = fakeWithLayoutKeyCfg(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(clock.Load(), 0) } })
	user, personal, _ = f.User(addr(newKey(t)).Hex())
	return f, clock, user, personal, sessionOf(f, user)
}

const linkStart, linkRoute = "/v1/me/logins/email/start", "/v1/me/logins"

// A signed-in user links an email address by the code mailed to it, as the
// service's link does: a wrong code is 401 bad_code and leaves the code;
// the right one is used up and links the address, 204, so it signs in to
// that user, who now holds an email login, and binds each account the user
// owns or manages billing of, an account event each; one it is a plain
// member of stays unbound.
func TestFakeLinksAnEmailLogin(t *testing.T) {
	f, _, user, personal, token := linkWorld(t)
	books, club := f.Account("org"), f.Account("org")
	f.Member(books, user, "billing")
	f.Member(club, user, "member")
	if rec := postAs(t, f, token, linkStart, `{"address":"Ada@Example.com"}`); rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("start: %d %s, want 202 and no body", rec.Code, rec.Body)
	}
	code, ok := f.EmailCode("ada@example.com")
	if !ok {
		t.Fatal("start mailed no code")
	}
	if rec := postAs(t, f, token, linkRoute, emailLinkBody("ada@example.com", otherCode(code))); rec.Code != http.StatusUnauthorized ||
		errCode(rec) != "bad_code" {
		t.Errorf("a wrong code: %d %s, want 401 bad_code", rec.Code, rec.Body)
	}
	head := f.Head()
	if rec := postAs(t, f, token, linkRoute, emailLinkBody(" ada@example.com", code)); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("link: %d %s, want 204 and no body", rec.Code, rec.Body)
	}
	if again, ok := f.EmailCode("ada@example.com"); ok {
		t.Errorf("after the link, EmailCode = %q; want none", again)
	}
	if u, _, _ := f.User("ada@example.com"); u != user {
		t.Errorf("the address signs in to %s, want the linking user %s", u, user)
	}
	f.mu.Lock()
	holds := f.users[user].email
	f.mu.Unlock()
	if !holds {
		t.Error("the user holds no email login after the link")
	}
	for name, c := range map[string]struct {
		account string
		bound   bool
	}{"the personal account": {personal, true}, "the org it bills": {books, true}, "the org it is a member of": {club, false}} {
		if got := f.emailBound(c.account); got != c.bound {
			t.Errorf("%s: email_bound %v, want %v", name, got, c.bound)
		}
	}
	var got []string
	for _, e := range f.eventsAfter(head) {
		got = append(got, e.Kind+" "+e.ID)
	}
	if want := []string{account.KindAccount + " " + min(personal, books), account.KindAccount + " " + max(personal, books)}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("the link's events %v, want %v", got, want)
	}
}

// Linking an address the user holds already answers 204 and changes
// nothing; one another user holds is 409 login_taken, its code used up all
// the same; a code 601 s old is 401 bad_code.
func TestFakeLinkRefusals(t *testing.T) {
	f, clock, user, _, token := linkWorld(t)
	link := func(address string) *httptest.ResponseRecorder {
		t.Helper()
		postAs(t, f, token, linkStart, `{"address":"`+address+`"}`)
		code, ok := f.EmailCode(address)
		if !ok {
			t.Fatalf("no code was mailed to %s", address)
		}
		return postAs(t, f, token, linkRoute, emailLinkBody(address, code))
	}
	if rec := link("ada@example.com"); rec.Code != http.StatusNoContent {
		t.Fatalf("link: %d %s", rec.Code, rec.Body)
	}
	head := f.Head()
	if rec := link("ada@example.com"); rec.Code != http.StatusNoContent {
		t.Errorf("the address again: %d %s, want 204", rec.Code, rec.Body)
	}
	if events := f.eventsAfter(head); len(events) != 0 {
		t.Errorf("the address again kept events %+v, want none", events)
	}
	bob, _, _ := f.User("bob@example.com")
	if rec := link("bob@example.com"); rec.Code != http.StatusConflict || errCode(rec) != "login_taken" {
		t.Errorf("bob's address: %d %s, want 409 login_taken", rec.Code, rec.Body)
	}
	if u, _, _ := f.User("bob@example.com"); u != bob || u == user {
		t.Errorf("bob's address signs in to %s, want bob's %s", u, bob)
	}
	if code, ok := f.EmailCode("bob@example.com"); ok {
		t.Errorf("a refused link left the code %q, want it used up", code)
	}
	postAs(t, f, token, linkStart, `{"address":"cy@example.com"}`)
	code, _ := f.EmailCode("cy@example.com")
	clock.Add(601)
	if rec := postAs(t, f, token, linkRoute, emailLinkBody("cy@example.com", code)); rec.Code != http.StatusUnauthorized || errCode(rec) != "bad_code" {
		t.Errorf("a code 601 s old: %d %s, want 401 bad_code", rec.Code, rec.Body)
	}
}

// The routes take a session alone, as the service's RequireSession does: no
// credential is 401 unauthenticated; an unknown or expired session, or a
// management key, 401 invalid_session. A body that is not the route's is
// 400 invalid_json, an address with no "@" 400 bad_login, a kind the fake
// does not link 400 bad_login; a failure asked of a route answers.
func TestFakeLinkRoutesTakeASession(t *testing.T) {
	f, clock, _, _, token := linkWorld(t)
	_, _, pp := f.User("bob@example.com")
	mk := f.MgmtKey(pp, "keys:create")
	for _, tc := range []struct {
		name, token, uri, body string
		status                 int
		code                   string
	}{
		{"start without a session", "", linkStart, `{"address":"ada@example.com"}`, http.StatusUnauthorized, "unauthenticated"},
		{"link without a session", "", linkRoute, emailLinkBody("ada@example.com", "123456"), http.StatusUnauthorized, "unauthenticated"},
		{"start with an unknown session", "nope", linkStart, `{"address":"ada@example.com"}`, http.StatusUnauthorized, "invalid_session"},
		{"link with a management key", mk, linkRoute, emailLinkBody("ada@example.com", "123456"), http.StatusUnauthorized, "invalid_session"},
		{"start not an address", token, linkStart, `{"address":"nope"}`, http.StatusBadRequest, "bad_login"},
		{"start with an extra field", token, linkStart, `{"address":"ada@example.com","x":1}`, http.StatusBadRequest, "invalid_json"},
		{"link not an address", token, linkRoute, emailLinkBody("nope", "123456"), http.StatusBadRequest, "bad_login"},
		{"link a kind the fake does not", token, linkRoute, `{"kind":"wallet","message":"m","signature":"s"}`, http.StatusBadRequest, "bad_login"},
		{"link with an extra field", token, linkRoute, `{"kind":"email","x":1}`, http.StatusBadRequest, "invalid_json"},
	} {
		if rec := postAs(t, f, tc.token, tc.uri, tc.body); rec.Code != tc.status || errCode(rec) != tc.code {
			t.Errorf("%s: %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	calls := f.Calls("POST " + linkRoute)
	f.Fail("POST "+linkRoute, http.StatusTooManyRequests, "locked_out", 1)
	if rec := postAs(t, f, token, linkRoute, emailLinkBody("ada@example.com", "123456")); rec.Code != http.StatusTooManyRequests ||
		errCode(rec) != "locked_out" {
		t.Errorf("link with a failure asked: %d %s, want 429 locked_out", rec.Code, rec.Body)
	}
	if n := f.Calls("POST " + linkRoute); n != calls+1 {
		t.Errorf("Calls = %d, want %d", n, calls+1)
	}
	clock.Add(DefaultConfig().SessionTTLSecs)
	if rec := postAs(t, f, token, linkStart, `{"address":"ada@example.com"}`); rec.Code != http.StatusUnauthorized ||
		errCode(rec) != "invalid_session" {
		t.Errorf("start with an expired session: %d %s, want 401 invalid_session", rec.Code, rec.Body)
	}
}
