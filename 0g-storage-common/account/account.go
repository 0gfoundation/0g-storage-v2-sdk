// Package account is a client of the 0G account service's product API (spec
// §6; the service's docs/api/products.md at 49551b2f). A Client signs each
// call with its component's product key as the service verifies it, and
// decodes the answers into types that mirror the service's JSON field for
// field. Each call is one attempt: callers own their retries.
package account

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/hostport"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/httptransport"
)

// Config is a Client's configuration.
type Config struct {
	URL            string            // the service's base URL: https://host[:port] (http: loopback only), no path, query or fragment
	Key            *ecdsa.PrivateKey // this component's product key
	HTTP           *http.Client      // nil: http.DefaultClient; New uses a copy that never follows a redirect, sending through httptransport's transport when it names none
	Now            func() time.Time  // X-0G-Timestamp; nil: time.Now
	MaxAnswerBytes int64             // 0: DefaultMaxAnswerBytes
}

// DefaultMaxAnswerBytes bounds a 2xx answer's body when Config sets no bound.
const DefaultMaxAnswerBytes = 16 << 20

// Client calls the account service's product API, signing with one product
// key. It is safe for concurrent use.
type Client struct {
	base      url.URL // the service's scheme and host
	key       *ecdsa.PrivateKey
	http      *http.Client
	now       func() time.Time
	maxAnswer int64
}

// New is a client of the account service at cfg.URL. The URL must be the
// service's root: the service checks a signature over the URI it receives,
// so a path prefix that a balancer strips would fail every call. It is https,
// or http for a loopback host alone (a local cluster): whoever sees a signed
// call in the clear could replay it within its window, or forge its answer.
// No error echoes the URL, which may carry credentials. Calls go through a
// copy of cfg.HTTP (http.DefaultClient when nil) that never follows a
// redirect and, with no transport of its own, sends through httptransport's,
// so a connection that died without a word is replaced.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.URL)
	switch {
	case err != nil, u.Scheme != "http" && u.Scheme != "https", u.Host == "", u.User != nil,
		u.Path != "" && u.Path != "/", u.RawQuery != "", u.Fragment != "":
		return nil, errors.New("account: the account service's URL must be http(s)://host[:port], with no path, query or fragment")
	case u.Scheme == "http" && !hostport.Loopback(u.Hostname()):
		return nil, errors.New("account: the account service's URL must be https, or http for a loopback host alone")
	case cfg.Key == nil:
		return nil, errors.New("account: no product key")
	case cfg.MaxAnswerBytes < 0:
		return nil, errors.New("account: MaxAnswerBytes is negative")
	}
	hc := *http.DefaultClient
	if cfg.HTTP != nil {
		hc = *cfg.HTTP
	}
	if hc.Transport == nil {
		hc.Transport = httptransport.New()
	}
	hc.CheckRedirect = noRedirect
	c := &Client{base: url.URL{Scheme: u.Scheme, Host: u.Host}, key: cfg.Key, http: &hc, now: cfg.Now,
		maxAnswer: cfg.MaxAnswerBytes}
	if c.now == nil {
		c.now = time.Now
	}
	if c.maxAnswer == 0 {
		c.maxAnswer = DefaultMaxAnswerBytes
	}
	return c, nil
}

// noRedirect keeps a redirect as the answer, an *Error. Following it would
// be a second request, handing the call's signature, and a 307's or 308's
// body, to wherever it points, plain http included, from where the call
// replays at the service within its signature window.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// ErrMalformedAnswer is a 2xx answer that is not what was asked: past
// MaxAnswerBytes, not the route's JSON, or not matching the request.
var ErrMalformedAnswer = errors.New("account: the account service's answer is malformed")

// ErrUnknownKey is a key lookup answered the service's 404 not_found: no key
// of that address for this product.
var ErrUnknownKey = errors.New("account: no such key for this product")

// ErrUnknownAccount is a call about an account answered the service's 404
// not_found: the service knows no such account.
var ErrUnknownAccount = errors.New("account: no such account")

// notFound says whether err is the service's 404 not_found, its answer for a
// key or an account it does not know. A proxy's 404 carries no such code, so
// it stays the *Error it is. (The service's own route miss is not_found too,
// but the routes asked are the service's.)
func notFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound && e.Code == "not_found"
}

// Error is an answer other than 2xx, from the service or a proxy before it:
// its status, and the service's error code and message; for a body that is
// not the service's error, Code is "" and Message the body's first 200 bytes.
type Error struct {
	Status        int
	Code, Message string
	body          []byte // the body as read, up to 64 KiB: an answer may carry more (a 410's head)
	cut           error  // what cut the body short, nil when it was read whole
}

// Error is "account service: <status> <code>: <message>", without what is
// empty, then what cut the body short, if anything did.
func (e *Error) Error() string {
	s := "account service: " + strconv.Itoa(e.Status)
	if e.Code != "" {
		s += " " + e.Code
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.cut != nil {
		s += " (the body was cut short: " + e.cut.Error() + ")"
	}
	return s
}

// Unwrap is what cut the answer's body short (a reset, ctx's deadline), nil
// when the body was read whole.
func (e *Error) Unwrap() error { return e.cut }

// Transient says whether the same call may pass later: a 429, or a 5xx (the
// service's or a proxy's).
func (e *Error) Transient() bool {
	return e.Status == http.StatusTooManyRequests || e.Status >= 500
}

// call makes one call: method on path, with query as its raw query and in,
// unless nil, as its JSON body, signed with the client's key at its clock.
// A 2xx answer decodes into out; one past maxAnswer bytes, or not out's
// JSON, is ErrMalformedAnswer. Any other answer, a redirect included, is an
// *Error. A call that gets no answer returns the transport's error, wrapped,
// never an *Error.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body []byte
	var rd io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("account: encode the body of %s %s: %w", method, path, err)
		}
		body, rd = b, bytes.NewReader(b)
	}
	u := c.base
	u.Path, u.RawQuery = path, query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return fmt.Errorf("account: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := SignRequest(req, c.key, body, c.now()); err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("account: no answer from the account service: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return ReadError(resp)
	}
	// A byte past the bound tells an answer over it from one that fits; none
	// is past math.MaxInt64, where that byte would wrap the limit negative.
	data, err := io.ReadAll(io.LimitReader(resp.Body, min(c.maxAnswer, math.MaxInt64-1)+1))
	if err != nil {
		return fmt.Errorf("account: read the account service's answer: %w", err)
	}
	if int64(len(data)) > c.maxAnswer {
		return fmt.Errorf("%w: %s %s answered over %d bytes", ErrMalformedAnswer, method, path, c.maxAnswer)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%w: %s %s: %w", ErrMalformedAnswer, method, path, err)
	}
	return nil
}

// An error answer's body is read up to maxErrorBytes; one that is not the
// service's error gives its first maxErrorText bytes as the Error's Message.
const (
	maxErrorBytes = 64 << 10
	maxErrorText  = 200
)

// ReadError is the error answer resp carries, as an *Error: its body read up
// to 64 KiB; the service's {"error":{"code","message"}} object when it is one,
// else Code "" and the body's first 200 bytes as Message. call uses it for
// every non-2xx answer, and a client of a route beyond the product API (one
// call does not make) reads its error answers with it. The status is the
// answer, so a body cut short leaves what was read of it, and the Error keeps
// what cut it. It does not close resp.Body.
func ReadError(resp *http.Response) *Error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	e := &Error{Status: resp.StatusCode, body: body, cut: err}
	var answer struct {
		Error *errorBody `json:"error"`
	}
	if json.Unmarshal(body, &answer) == nil && answer.Error != nil && answer.Error.Code != "" {
		e.Code, e.Message = answer.Error.Code, answer.Error.Message
	} else {
		e.Message = string(body[:min(len(body), maxErrorText)])
	}
	return e
}
