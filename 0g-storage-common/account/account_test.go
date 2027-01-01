package account

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/httptransport"
)

// mustKey is a fresh product key.
func mustKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// scripted is a server answering every request with status and body.
func scripted(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// readFixtureString is the golden answer testdata/contract/<name> as a
// string.
func readFixtureString(t *testing.T, name string) string {
	t.Helper()
	return string(readFixture(t, name))
}

// counting is an http.RoundTripper that counts the requests it sends over
// http.DefaultTransport.
type counting struct{ n atomic.Int32 }

func (c *counting) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

// The base URL is the service's root, http(s)://host[:port]: a path prefix
// (one a balancer strips) would make the URI signed unlike the URI the
// service checks.
func TestNewRefusesABaseURLWithAPath(t *testing.T) {
	key := mustKey(t)
	for _, u := range []string{"https://acct.example/prefix", "acct.example", "ftp://acct.example",
		"https://acct.example/?a=1", "https://acct.example/#f", "https://user@acct.example", "https://",
		"https://acct.example:x"} {
		if _, err := New(Config{URL: u, Key: key}); err == nil {
			t.Errorf("New(%q) accepted it", u)
		}
	}
	if _, err := New(Config{URL: "https://acct.example"}); err == nil {
		t.Error("New without a key accepted it")
	}
	if _, err := New(Config{URL: "https://acct.example", Key: key, MaxAnswerBytes: -1}); err == nil {
		t.Error("New with a negative MaxAnswerBytes accepted it")
	}
	for _, u := range []string{"https://acct.example", "https://acct.example/", "http://127.0.0.1:8080"} {
		if _, err := New(Config{URL: u, Key: key}); err != nil {
			t.Errorf("New(%q) = %v", u, err)
		}
	}
}

// Whoever sees a signed call in the clear can replay it at the service
// within its window, and forge the answer: the base URL is https, or http
// for a loopback host alone (a local cluster), as relayclient's rule.
func TestNewTakesPlainHTTPForALoopbackHostAlone(t *testing.T) {
	key := mustKey(t)
	for _, u := range []string{"http://acct.example", "http://10.0.0.7:8080", "http://127.0.0.1.example"} {
		if _, err := New(Config{URL: u, Key: key}); err == nil {
			t.Errorf("New(%q) accepted plain http to a host other than this machine", u)
		}
	}
	for _, u := range []string{"http://localhost:8080", "http://127.0.0.2:8080", "http://[::1]:8080",
		"https://10.0.0.7:8443"} {
		if _, err := New(Config{URL: u, Key: key}); err != nil {
			t.Errorf("New(%q) = %v", u, err)
		}
	}
}

// No error of New echoes the URL it refused, which may carry credentials:
// not its host, its user info or its query.
func TestNewErrorsNeverEchoTheURL(t *testing.T) {
	key := mustKey(t)
	for _, u := range []string{"https://user:secret@acct.example", "https://acct.example/prefix?token=secret",
		"http://acct.example", "ftp://acct.example", "https://acct.example:x"} {
		_, err := New(Config{URL: u, Key: key})
		if err == nil {
			t.Errorf("New(%q) accepted it", u)
			continue
		}
		for _, part := range []string{"acct.example", "user", "secret"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("New(%q) = %q, echoing %q", u, err, part)
			}
		}
	}
}

// A call reaches the service signed as the service verifies it, at the
// client's clock: the URI it is sent with (the base URL's trailing slash
// adds none), the query as query.Encode() writes it, and the JSON body with
// its Content-Type; a call without a body sends none.
func TestCallSignsItsRequests(t *testing.T) {
	key := mustKey(t)
	now := time.Unix(1_800_000_000, 0)
	type seen struct {
		method, uri, contentType, stamp, body string
		signer                                common.Address
		err                                   error
	}
	got := make(chan seen, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signer, body, err := VerifyRequest(r, now, 300*time.Second)
		got <- seen{r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), r.Header.Get(TimestampHeader),
			string(body), signer, err}
		io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{URL: srv.URL + "/", Key: key, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	addr := crypto.PubkeyToAddress(key.PublicKey)

	var out struct {
		OK bool `json:"ok"`
	}
	if err := c.call(context.Background(), http.MethodPost, "/v1/principals:lookup", nil,
		map[string][]string{"ids": {"a"}}, &out); err != nil || !out.OK {
		t.Fatalf("call = %v, out %+v; want the answer decoded", err, out)
	}
	want := seen{http.MethodPost, "/v1/principals:lookup", "application/json", "1800000000", `{"ids":["a"]}`, addr, nil}
	if s := <-got; s != want {
		t.Errorf("the service saw %+v, want %+v", s, want)
	}

	out.OK = false
	query := url.Values{"wait_ms": {"25000"}, "after": {"5"}}
	if err := c.call(context.Background(), http.MethodGet, "/v1/feed", query, nil, &out); err != nil || !out.OK {
		t.Fatalf("call = %v, out %+v; want the answer decoded", err, out)
	}
	want = seen{http.MethodGet, "/v1/feed?after=5&wait_ms=25000", "", "1800000000", "", addr, nil}
	if s := <-got; s != want {
		t.Errorf("the service saw %+v, want %+v", s, want)
	}
}

// TestReadErrorReadsTheServiceErrorAndAnythingElse: ReadError takes the
// service's error object when the body is one, and otherwise the body's first
// 200 bytes as the Message, with no Code.
func TestReadErrorReadsTheServiceErrorAndAnythingElse(t *testing.T) {
	x := strings.Repeat("x", 300)
	for _, c := range []struct {
		status        int
		body          string
		code, message string
	}{
		{409, `{"error":{"code":"key_taken","message":"that key is registered already"}}`, "key_taken", "that key is registered already"},
		{502, "<html>bad gateway</html>", "", "<html>bad gateway</html>"},
		{500, x, "", x[:200]},
		{503, "", "", ""},
	} {
		resp := &http.Response{StatusCode: c.status, Body: io.NopCloser(strings.NewReader(c.body))}
		e := ReadError(resp)
		if e.Status != c.status || e.Code != c.code || e.Message != c.message {
			t.Errorf("%d %.40q: *Error{%d, %q, %.40q}; want {%d, %q, %.40q}", c.status, c.body,
				e.Status, e.Code, e.Message, c.status, c.code, c.message)
		}
	}
}

// Whatever answers, the service or a proxy before it, a call returns a typed
// error, never a silent zero. A non-2xx answer is an *Error: the service's
// code and message, else the status and the body's first 200 bytes; it keeps
// the body as read (up to 64 KiB), and is transient for a 429 or a 5xx. A
// redirect is such an answer too, sent by the default client or the
// caller's, and never followed. A 2xx answer that is not JSON, or runs past
// MaxAnswerBytes, is ErrMalformedAnswer. No answer at all is the transport's
// error.
func TestCallMapsErrors(t *testing.T) {
	call := func(srv *httptest.Server, maxAnswer int64, out any) error {
		t.Helper()
		c, err := New(Config{URL: srv.URL, Key: mustKey(t), MaxAnswerBytes: maxAnswer})
		if err != nil {
			t.Fatal(err)
		}
		return c.call(context.Background(), http.MethodGet, "/v1/feed", nil, nil, out)
	}
	page := strings.Repeat("x", 70<<10)
	for _, c := range []struct {
		status        int
		body          string
		code, message string
		transient     bool
		text          string // its Error(); "": not checked
	}{
		{403, readFixtureString(t, "error.json"), "missing_scope", "the product's key lacks the usage scope", false,
			"account service: 403 missing_scope: the product's key lacks the usage scope"},
		{502, "<html>bad gateway</html>", "", "<html>bad gateway</html>", true, "account service: 502: <html>bad gateway</html>"},
		{503, "", "", "", true, "account service: 503"},
		{429, `{"error":{"code":"rate_limited","message":"try again later"}}`, "rate_limited", "try again later", true, ""},
		{500, `{"message":"internal"}`, "", `{"message":"internal"}`, true, ""},
		{400, `{"error":{"message":"no code"}}`, "", `{"error":{"message":"no code"}}`, false, ""},
		{500, page, "", page[:200], true, ""},
	} {
		var e *Error
		if err := call(scripted(t, c.status, c.body), 0, new(any)); !errors.As(err, &e) {
			t.Errorf("%d %.40q: %v, want an *Error", c.status, c.body, err)
			continue
		}
		if e.Status != c.status || e.Code != c.code || e.Message != c.message || e.Transient() != c.transient {
			t.Errorf("%d %.40q: *Error{%d, %q, %.40q}, transient %v; want {%d, %q, %.40q}, transient %v", c.status, c.body,
				e.Status, e.Code, e.Message, e.Transient(), c.status, c.code, c.message, c.transient)
		}
		if c.text != "" && e.Error() != c.text {
			t.Errorf("%d %.40q: Error() = %q, want %q", c.status, c.body, e.Error(), c.text)
		}
		if read := c.body[:min(len(c.body), 64<<10)]; string(e.body) != read {
			t.Errorf("%d %.40q: kept %d bytes of the body, want its first %d", c.status, c.body, len(e.body), len(read))
		}
	}

	ok := strings.Repeat("x", 23) // {"ok":"…"} is then 32 bytes
	for _, c := range []struct {
		body      string
		maxAnswer int64
		want      error // nil: decoded
	}{
		{"nope", 0, ErrMalformedAnswer},
		{"", 0, ErrMalformedAnswer},
		{`{"ok":"` + strings.Repeat("x", 64) + `"}`, 32, ErrMalformedAnswer},
		{`{"ok":"` + ok + `"}` + strings.Repeat(" ", 8), 32, ErrMalformedAnswer},
		{`{"ok":"` + ok + `"}`, 32, nil},
		{`{"ok":"` + ok + `"}`, math.MaxInt64, nil}, // no bound at all: one byte past it would wrap
	} {
		var out struct {
			OK string `json:"ok"`
		}
		err := call(scripted(t, http.StatusOK, c.body), c.maxAnswer, &out)
		if !errors.Is(err, c.want) || errors.As(err, new(*Error)) || (c.want == nil && out.OK != ok) {
			t.Errorf("200 %.40q, MaxAnswerBytes %d: %v, out %.40q; want %v", c.body, c.maxAnswer, err, out.OK, c.want)
		}
	}

	// Following a 307 would hand its target the signed call and its body.
	var reached atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		io.WriteString(w, `{}`)
	}))
	t.Cleanup(target.Close)
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", target.URL+r.URL.RequestURI())
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(moved.Close)
	sent := new(counting)
	own := &http.Client{Transport: sent}
	for _, hc := range []*http.Client{nil, own} {
		c, err := New(Config{URL: moved.URL, Key: mustKey(t), HTTP: hc})
		if err != nil {
			t.Fatal(err)
		}
		var e *Error
		err = c.call(context.Background(), http.MethodPost, "/v1/usage", nil, map[string][]int{"items": {}}, new(any))
		if !errors.As(err, &e) || e.Status != http.StatusTemporaryRedirect || e.Code != "" || e.Transient() {
			t.Errorf("a 307, the caller's client %t: %v; want *Error{307}, not transient", hc != nil, err)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("the redirect's target was asked %d times, want never", n)
	}
	if n := sent.n.Load(); n != 1 {
		t.Errorf("the caller's client sent %d requests, want 1", n)
	}
	if own.CheckRedirect != nil {
		t.Error("New changed the caller's client")
	}

	srv := scripted(t, http.StatusOK, `{}`)
	srv.Close()
	if err := call(srv, 0, new(any)); err == nil || errors.As(err, new(*Error)) || errors.Is(err, ErrMalformedAnswer) {
		t.Errorf("a closed server: %v, want the transport's error", err)
	}
}

// cutShort is a server answering status and a body it declares 64 bytes
// longer than the body it sends before hanging up.
func cutShort(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)+64))
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// An answer whose body is cut short keeps what cut it: a 2xx is the
// transport's error, as no answer is; any other is still its *Error, from
// the bytes read, and errors.Is finds the cut through it.
func TestCallKeepsWhatCutAnAnswerShort(t *testing.T) {
	call := func(srv *httptest.Server) error {
		t.Helper()
		return clientOf(t, srv).call(ctx, http.MethodGet, "/v1/feed", nil, nil, new(any))
	}
	err := call(cutShort(t, http.StatusOK, `{"events":[`))
	if !errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, new(*Error)) || errors.Is(err, ErrMalformedAnswer) {
		t.Errorf("a 200 cut short: %v; want the transport's error, unexpected EOF", err)
	}
	const cut = `{"error":{"code":"unavailable"`
	err = call(cutShort(t, http.StatusServiceUnavailable, cut))
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusServiceUnavailable || e.Code != "" || e.Message != cut ||
		!errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a 503 cut short: %v; want *Error{503, \"\", %q}, and errors.Is unexpected EOF", err, cut)
	}
}

// A Client given no transport sends through httptransport's, so a connection
// that died without a word is replaced; one given its own keeps it.
func TestNewPingsItsConnection(t *testing.T) {
	for name, hc := range map[string]*http.Client{"no client": nil, "a client without a transport": {Timeout: time.Second}} {
		c, err := New(Config{URL: "https://acct.example", Key: mustKey(t), HTTP: hc})
		if err != nil {
			t.Fatal(err)
		}
		if tr, ok := c.http.Transport.(*http.Transport); !ok || tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout != httptransport.PingAfter {
			t.Errorf("%s: sends through a transport that does not ping", name)
		}
	}
	own := &counting{}
	c, err := New(Config{URL: "https://acct.example", Key: mustKey(t), HTTP: &http.Client{Transport: own}})
	if err != nil {
		t.Fatal(err)
	}
	if c.http.Transport != own {
		t.Errorf("sends through %T, want the caller's own transport", c.http.Transport)
	}
}
