package register

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
)

// The fake's routes as Fail names them.
const (
	createRoute = "POST /v1/accounts/{id}/keys"
	listRoute   = "GET /v1/accounts"
	startRoute  = "POST /v1/auth/email/start"
	verifyRoute = "POST /v1/auth/email/verify"
)

func TestKeyRetriesWhatIsSafe(t *testing.T) {
	f, url := serveFake(t)
	_, acct, pp := f.User("ada@example.com")
	byKey := Config{AccountService: url, Account: acct, Principal: pp, Backoff: time.Millisecond}
	mk := SignIn{MgmtKey: f.MgmtKey(pp, "keys:create")}

	f.Fail(string(nonceRoute), http.StatusServiceUnavailable, "unavailable", 2)
	f.Fail(createRoute, http.StatusTooManyRequests, "rate_limited", 2)
	if _, err := Key(context.Background(), byKey, mk, newKey(t)); err != nil {
		t.Fatalf("a nonce failing 503 twice and a creation 429 twice: %v", err)
	}
	if n, c := f.Calls(string(nonceRoute)), f.Calls(createRoute); n != 3 || c != 3 {
		t.Errorf("%d nonce and %d creation calls, want 3 each", n, c)
	}

	f.Fail(string(nonceRoute), http.StatusServiceUnavailable, "unavailable", 3)
	_, err := Key(context.Background(), byKey, mk, newKey(t))
	if !isCode(err, http.StatusServiceUnavailable, "unavailable") || errors.Is(err, ErrUnknownOutcome) {
		t.Errorf("a nonce failing three times: %v, want 503 unavailable, a known outcome", err)
	}

	byEmail := Config{AccountService: url, Backoff: time.Millisecond}
	in := SignIn{Email: "ada@example.com", Code: codeFrom(f, "ada@example.com")}
	f.Fail(verifyRoute, http.StatusServiceUnavailable, "unavailable", 1)
	_, err = Key(context.Background(), byEmail, in, newKey(t))
	if !isCode(err, http.StatusServiceUnavailable, "unavailable") {
		t.Errorf("a sign-in failing 503 once: %v, want 503 unavailable", err)
	}
	if s, v := f.Calls(startRoute), f.Calls(verifyRoute); s != 1 || v != 1 {
		t.Errorf("start called %d and verify %d times, want once each: a sign-in is tried once", s, v)
	}

	f.Fail(listRoute, http.StatusBadGateway, "unavailable", 1)
	if _, err := Key(context.Background(), byEmail, in, newKey(t)); err != nil {
		t.Fatalf("the account list failing 502 once: %v", err)
	}
	if n := f.Calls(listRoute); n != 2 {
		t.Errorf("%d account list calls, want 2", n)
	}

	f.Fail(createRoute, http.StatusForbidden, "forbidden", 1)
	_, err = Key(context.Background(), byKey, mk, newKey(t))
	if !isCode(err, http.StatusForbidden, "forbidden") {
		t.Errorf("a creation refused 403: %v, want 403 forbidden", err)
	}
	if c := f.Calls(createRoute); c != 5 {
		t.Errorf("%d creation calls in all, want 5: a 403 is not retried", c)
	}
}

func TestKeyReplaysALostCreation(t *testing.T) {
	f, url := serveFake(t)
	_, acct, pp := f.User("ada@example.com")
	f.LoseAnswers(createRoute, 1)
	key := newKey(t)
	cfg := Config{AccountService: url, Account: acct, Principal: pp, Backoff: time.Millisecond}
	got, err := Key(context.Background(), cfg, SignIn{MgmtKey: f.MgmtKey(pp, "keys:create")}, key)
	if err != nil {
		t.Fatalf("a creation registered, then answered 500: %v", err)
	}
	if want := crypto.PubkeyToAddress(key.PublicKey).Hex(); got.Address != want {
		t.Errorf("registered %s, want %s", got.Address, want)
	}
	if c := f.Calls(createRoute); c != 2 {
		t.Errorf("%d creation calls, want 2", c)
	}
}

// scriptedSeq is a service answering every key nonce with nonce and the
// creations in exampleAcct with creations in order, status 0 closing the
// connection unanswered; a creation past them, or one whose body or
// Idempotency-Key is not the first's, fails the test. Each answer closes
// its connection, so the transport never replays a request on its own.
func scriptedSeq(t *testing.T, nonce answer, creations []answer) string {
	t.Helper()
	var mu sync.Mutex
	var firstBody, firstKey string
	next := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		a := nonce
		if route(r.Method+" "+r.URL.Path) == exampleCreate {
			mu.Lock()
			if next == 0 {
				firstBody, firstKey = string(body), r.Header.Get("Idempotency-Key")
			} else if string(body) != firstBody || r.Header.Get("Idempotency-Key") != firstKey {
				t.Errorf("creation %d: another body or Idempotency-Key than the first's", next+1)
			}
			if next < len(creations) {
				a = creations[next]
			} else {
				t.Errorf("creation %d: unscripted", next+1)
				a = answer{http.StatusNotFound, `{"error":{"code":"not_found","message":"unscripted"}}`}
			}
			next++
			mu.Unlock()
		}
		if a.status == 0 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		w.Header().Set("Connection", "close")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		io.WriteString(w, a.body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// refusal is an error answer of status and code.
func refusal(status int, code string) answer {
	return answer{status, `{"error":{"code":"` + code + `","message":"scripted"}}`}
}

func TestKeyUnknownOutcomes(t *testing.T) {
	cut := answer{}
	for _, c := range []struct {
		name      string
		creations []answer
		unknown   bool
		status    int
		code      string
	}{
		{"502, then 409 key_taken", []answer{refusal(502, "unavailable"), refusal(409, "key_taken")}, true, 409, "key_taken"},
		{"500, then 400 bad_nonce", []answer{refusal(500, "internal"), refusal(400, "bad_nonce")}, true, 400, "bad_nonce"},
		{"cut three times", []answer{cut, cut, cut}, true, 0, ""},
		{"503 three times", []answer{refusal(503, "unavailable"), refusal(503, "unavailable"), refusal(503, "unavailable")}, true, 503, "unavailable"},
		{"409 idempotency_in_progress three times", []answer{refusal(409, "idempotency_in_progress"),
			refusal(409, "idempotency_in_progress"), refusal(409, "idempotency_in_progress")}, true, 409, "idempotency_in_progress"},
		{"cut, then 429 twice", []answer{cut, refusal(429, "rate_limited"), refusal(429, "rate_limited")}, true, 429, "rate_limited"},
		{"409 key_taken first", []answer{refusal(409, "key_taken")}, false, 409, "key_taken"},
		{"429 three times", []answer{refusal(429, "rate_limited"), refusal(429, "rate_limited"), refusal(429, "rate_limited")}, false, 429, "rate_limited"},
	} {
		url := scriptedSeq(t, nonceAnswer(exampleNonce), c.creations)
		cfg := Config{AccountService: url, Account: exampleAcct, Principal: examplePrinc, Backoff: time.Millisecond}
		_, err := Key(context.Background(), cfg, SignIn{MgmtKey: exampleMgmtKey}, exampleKey(t))
		if errors.Is(err, ErrUnknownOutcome) != c.unknown {
			t.Errorf("%s: %v, want an unknown outcome %v", c.name, err, c.unknown)
		}
		if c.code != "" && !isCode(err, c.status, c.code) {
			t.Errorf("%s: %v does not carry %d %s", c.name, err, c.status, c.code)
		}
	}

	f, url := serveFake(t)
	_, acct, pp := f.User("ada@example.com")
	f.Delay(createRoute, 200*time.Millisecond)
	cfg := Config{AccountService: url, Account: acct, Principal: pp, Backoff: time.Millisecond,
		HTTP: &http.Client{Timeout: 50 * time.Millisecond}}
	if _, err := Key(context.Background(), cfg, SignIn{MgmtKey: f.MgmtKey(pp, "keys:create")}, newKey(t)); !errors.Is(err, ErrUnknownOutcome) {
		t.Errorf("a creation outlasting the client's timeout: %v, want ErrUnknownOutcome", err)
	}
}
