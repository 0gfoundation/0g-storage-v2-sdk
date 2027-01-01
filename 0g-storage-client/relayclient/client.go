// Package relayclient speaks a relayer's HTTP API (relayer-design.md §6) for
// one user, whose key signs every request but the open reads: an upload's
// begin, parts and completion, a delete, a hot download's ticket, the
// standing and the listing of the account's files, a visibility change and
// an end of a file's links. The key also signs read grants, locally, which
// share a file by a link (private-reads-design.md §6, §8.2). Files are read
// from hot nodes alone, on tickets the key signs for, or asked for
// anonymously by a client without a key, with a grant or a public file's
// owner; the relayer's own info and prices are open. Requests are signed
// under the client's own domain, the chain's id and StoragePayouts, never
// under what a relayer says. The CLI's relayer mode runs on it; the client
// module never imports the relayer's.
package relayclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/hostport"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/httptransport"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// Defaults for Options fields left at their zero value.
const (
	// DefaultTimeout bounds the wait for a response's headers: past the
	// relayer's part deadline (part_timeout_secs, 600 s by default), since a
	// part answers only once written.
	DefaultTimeout = 15 * time.Minute
	// DefaultRebegin is how long an upload runs before it begins again,
	// which keeps its pending file alive at the layout and renews its
	// permission (relayer-design.md §5.6): the layout reclaims a pending file
	// a day after its last begin or re-token, and parts that do not re-token
	// are no activity.
	DefaultRebegin = 12 * time.Hour
	// DefaultBeginAttempts is how many begins in a row may have their
	// permission refused before a part stores anything. Past it the relayer
	// is misconfigured, not rotating its key, and the upload fails.
	DefaultBeginAttempts = 3
	// DefaultBodyIdle bounds a download's silence: a hot node streams a
	// file chunk by chunk, each from its cache or a storage node, so a
	// stream silent for a minute has stalled, not slowed.
	DefaultBodyIdle = time.Minute
	// DefaultHotHeaderTimeout bounds the wait for a hot node's response
	// headers (hot-storage-design.md §11.1): a node answers a range once it
	// has its first chunk, from its cache or a storage node, so one silent
	// for 30 s is left for the next, not waited on for the 15 minutes a
	// relayed part needs.
	DefaultHotHeaderTimeout = 30 * time.Second
	// pingWait is how long a ping may go unanswered before its connection is
	// dropped. On a slow uplink the ping waits behind the part being sent,
	// and a balancer that buffers the part sends nothing back until it has
	// all of it: httptransport's 5 s would cut such an upload, and each retry
	// of it.
	pingWait = time.Minute
	// DefaultHotProviders is how many hot nodes a hot read tries before it
	// fails (hot-storage-design.md §3.5): the file's home node and the next
	// two in rank.
	DefaultHotProviders = 3
	// DefaultHotWait is how long a hot read waits for a live hot node
	// (private-reads-design.md §12.1): past a restarted layout's first
	// reports, and past [hot] live_secs, for which the layout keeps naming
	// a dead node to an outside reader.
	DefaultHotWait = 3 * time.Minute
	// DefaultShareExpiry is a share's life when neither Share nor
	// Options.ShareExpiry names one (private-reads-design.md §12.1).
	DefaultShareExpiry = 24 * time.Hour
)

// maxAnswer bounds the JSON answers read: a begin's missing ranges are the
// largest, at most 29,127 ranges for a file of 58,254 chunks.
const maxAnswer = 8 << 20

// ErrDomainMismatch marks a relayer whose /v1/info names another signing
// domain than the client's own, found before the client's first signed
// call: each statement the client signs would recover to another address
// there, a key no account holds, and be refused as one.
var ErrDomainMismatch = errors.New("relayclient: the relayer names another signing domain than the client's")

// ErrMalformedAnswer marks an answer of another shape than the API's, or
// naming chunks the file does not have: the relayer's fault, which no retry
// mends.
var ErrMalformedAnswer = errors.New("relayclient: the relayer's answer is malformed")

// Options tunes a Client. The zero value is usable: each unset field takes
// its default.
type Options struct {
	// Timeout bounds the wait for each response's headers. Zero selects
	// DefaultTimeout.
	Timeout time.Duration
	// HotHeaderTimeout bounds the wait for each hot node's response
	// headers. Zero selects DefaultHotHeaderTimeout.
	HotHeaderTimeout time.Duration
	// BodyIdle bounds each read of a download's stream: one silent that long
	// is given up on and resumed, as a cut one is. Zero selects
	// DefaultBodyIdle.
	BodyIdle time.Duration
	// Wait bounds how long a request that may pass when made again (its
	// answer says retry, or a 429 other than a grant's daily cap, a 503, or
	// no answer) is made again: after Backoff, doubling to MaxBackoff, each
	// pause at least the answer's Retry-After. Zeros select transfer's
	// control-plane defaults; a negative Wait makes each request once.
	Wait, Backoff, MaxBackoff time.Duration
	// PartBytes caps an upload's parts below the relayer's maxPartBytes;
	// zero sends parts of maxPartBytes.
	PartBytes int64
	// Rebegin is how long an upload runs before it begins again; zero
	// selects DefaultRebegin.
	Rebegin time.Duration
	// BeginAttempts is how many begins in a row may have their permission
	// refused before a part stores anything; zero selects
	// DefaultBeginAttempts.
	BeginAttempts int
	// CompleteAttempts caps the completions of an upload a replica keeps
	// finding incomplete; zero selects transfer.DefaultCompleteAttempts.
	CompleteAttempts int
	// HotProviders is how many hot nodes a hot read tries, each on its own
	// ticket, before it fails; zero selects DefaultHotProviders.
	HotProviders int
	// HotWait is how long a hot read waits for a live hot node: an ask
	// avoiding no provider answered NO_HOT_NODE is asked again, a node the
	// relayer names again while it gives no answer is waited out uncounted,
	// and a node's 429 is waited out on the same ticket, each until it
	// ends. Zero selects DefaultHotWait.
	HotWait time.Duration
	// Now is the clock statements are signed at, before the correction a
	// relayer's Date makes. Nil selects time.Now.
	Now func() time.Time
	// ShareExpiry is a share's life when Share is given none. Zero selects
	// DefaultShareExpiry.
	ShareExpiry time.Duration
	// Warn is where EndLinks says this clock is behind the deployment's.
	// Nil logs it.
	Warn func(msg string)
}

func (o Options) withDefaults() Options {
	def := func(v *time.Duration, d time.Duration) {
		if *v == 0 {
			*v = d
		}
	}
	def(&o.Timeout, DefaultTimeout)
	def(&o.HotHeaderTimeout, DefaultHotHeaderTimeout)
	def(&o.BodyIdle, DefaultBodyIdle)
	def(&o.Wait, transfer.DefaultControlPlaneWait)
	def(&o.Backoff, transfer.DefaultControlPlaneBackoff)
	def(&o.MaxBackoff, transfer.DefaultControlPlaneMaxBackoff)
	def(&o.Rebegin, DefaultRebegin)
	def(&o.HotWait, DefaultHotWait)
	def(&o.ShareExpiry, DefaultShareExpiry)
	if o.BeginAttempts == 0 {
		o.BeginAttempts = DefaultBeginAttempts
	}
	if o.CompleteAttempts == 0 {
		o.CompleteAttempts = transfer.DefaultCompleteAttempts
	}
	if o.HotProviders == 0 {
		o.HotProviders = DefaultHotProviders
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Warn == nil {
		o.Warn = func(msg string) { log.Printf("relayclient: WARN %s", msg) }
	}
	return o
}

// backoff is the pause before a part is sent again for the tries-th time:
// Backoff, doubling to MaxBackoff. It doubles a step at a time, as Backoff
// shifted by tries would overflow, from the 36th try at 200 ms, to a
// negative pause or none.
func (o Options) backoff(tries int) time.Duration {
	d := o.Backoff
	for i := 0; i < tries && d < o.MaxBackoff; i++ {
		d *= 2
	}
	return min(d, o.MaxBackoff)
}

// Client is a relayer's HTTP API for one user.
type Client struct {
	base *url.URL
	// http asks the relayer, hot the hot nodes its tickets name.
	http   *http.Client
	hot    *http.Client
	key    *ecdsa.PrivateKey
	domain relayauth.Domain
	opts   Options

	mu   sync.Mutex
	skew time.Duration // the relayer's clock ahead of Options.Now
	// seen is the domain the relayer's /v1/info last named, nil before it
	// is asked; sameDomain is set once it is found to be the client's.
	seen       *relaywire.Domain
	sameDomain bool
	// lastSigned is each file's last statement's signedAt, which the next
	// one passes (private-reads-design.md §5.3).
	lastSigned map[[32]byte]uint64
	// cutoffs is each file's grant cutoff from the last EndLinks, which a
	// grant is signed past (§6.4).
	cutoffs map[[32]byte]uint64
}

// errNoKey is a request that changes state, a standing or a listing, from a
// client without a key, whose hot downloads are anonymous.
var errNoKey = errors.New("relayclient: a relayed upload, delete, standing, listing, visibility change or share needs the user's key")

// New returns a client of the relayer at relayer: an https:// URL, or http://
// for a loopback host alone (a local cluster), since whoever sees a signed
// request in the clear could replay it within its window
// (relayer-design.md §7.3). key signs the user's statements under domain;
// nil makes a client of the open reads and anonymous hot downloads only.
func New(relayer string, key *ecdsa.PrivateKey, domain relayauth.Domain, opts Options) (*Client, error) {
	u, err := url.Parse(relayer)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("relayclient: relayer %q is not a URL", relayer)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && hostport.Loopback(u.Hostname())) {
		return nil, fmt.Errorf("relayclient: relayer %q: want an https:// URL, or http:// for a loopback host", relayer)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	opts = opts.withDefaults()
	return &Client{base: u, http: httpClient(opts.Timeout), hot: httpClient(opts.HotHeaderTimeout), key: key, domain: domain, opts: opts}, nil
}

// httpClient is an HTTP client waiting headerTimeout for a response's
// headers, through a transport that replaces a connection that died without a
// word (httptransport). A redirect is answered as it came, never followed:
// following it would send the request's signature and permission, or a hot
// ticket, to wherever it points, maybe over plain HTTP.
func httpClient(headerTimeout time.Duration) *http.Client {
	t := httptransport.New()
	t.HTTP2.PingTimeout = pingWait
	t.ResponseHeaderTimeout = headerTimeout
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &http.Client{Transport: t, CheckRedirect: noRedirect}
}

// Error is a relayer request that did not succeed: its HTTP status and the
// answer {code, reason, message, retry} (relayer-design.md §6.5), with an
// account refusal's account reason, resets_at and console, what a part that
// ended early stored and where chunks moved, and the chunks an INCOMPLETE
// completion found missing. Status 0 is a request no answer came back to.
// Its GRPCStatus rebuilds the layout's refusal the answer passed on, so
// placement.RefusalOf reads it as from a direct call.
type Error struct {
	Status int
	// Code is a gRPC code's name; Reason a RefusalReason name or one of the
	// relayer's own, "" for none.
	Code, Reason, Message string
	Retry                 bool
	// AccountReason, ResetsAt and ConsoleURL are an account refusal's (Reason
	// ACCOUNT, storage-accounts-design.md §6): why, when a verdict's stop
	// resets (unix seconds, 0 for one that lasts), and the console to act in.
	AccountReason string
	ResetsAt      int64
	ConsoleURL    string

	// ChangedAt is a visibility refusal's (AUTHORIZATION_MISMATCH,
	// private-reads-design.md §5.3): the file's changed_at, unix seconds;
	// 0 for none.
	ChangedAt int64

	Stored, Missing relaywire.ChunkRanges
	Moved           relaywire.Moved
	RetryAfter      time.Duration
	// Date is the answer's Date, which corrects the signing clock; zero when
	// absent.
	Date time.Time

	peer string // who was asked, a hot node by its host; "" for the relayer
	err  error  // the transport's failure, for status 0
}

func (e *Error) Error() string {
	if e.Status == 0 {
		who := e.peer
		if who == "" {
			who = "the relayer"
		}
		return "relayclient: " + who + " did not answer: " + e.Message
	}
	what := e.Reason
	if what == "" {
		what = e.Code
	}
	if e.AccountReason != "" {
		what += " " + e.AccountReason
	}
	if e.peer != "" {
		return fmt.Sprintf("relayclient: %s: %d %s: %s", e.peer, e.Status, what, e.Message)
	}
	return fmt.Sprintf("relayclient: %d %s: %s", e.Status, what, e.Message)
}

func (e *Error) Unwrap() error { return e.err }

// GRPCStatus is the answer as a gRPC status: its code, and for a reason the
// layout names (ACCOUNT, PENDING_CAP, …) the layout's Refusal rebuilt from
// the body, with an account refusal's reason, resets_at and console. A body
// naming OK is no success: it stays Unknown.
func (e *Error) GRPCStatus() *status.Status {
	code := codes.Unknown
	for c := codes.Canceled; c <= codes.Unauthenticated; c++ {
		if c.String() == e.Code {
			code = c
		}
	}
	st := status.New(code, e.Message)
	reason, ok := layoutv1.RefusalReason_value["REFUSAL_REASON_"+e.Reason]
	if !ok || e.peer != "" {
		return st
	}
	detailed, err := st.WithDetails(&layoutv1.Refusal{Reason: layoutv1.RefusalReason(reason), Retry: e.Retry,
		AccountReason: e.AccountReason, ResetsAt: e.ResetsAt, ConsoleUrl: e.ConsoleURL})
	if err != nil {
		return st
	}
	return detailed
}

// Transient reports whether the same request may pass when made again: its
// answer says retry, or it was a 503, or a 429 but a grant's daily cap's
// (UPLOAD_GRANT_CAP, not retried, which lifts at its resetsAt, past any
// wait), or no answer came back.
func (e *Error) Transient() bool {
	grantCap := e.Status == http.StatusTooManyRequests && !e.Retry && e.ResetsAt > 0
	return e.Retry || e.Status == 0 || (e.Status == http.StatusTooManyRequests && !grantCap) || e.Status == http.StatusServiceUnavailable
}

// request is one request: statement, when set, is what it is signed with for
// a signedAt; lagging marks a delete or a visibility change, which the
// layout refuses as signed before its file when the signing clock lags;
// file, when set, makes the statement one of a file's, signed on that file's
// clock, one pointer shared by every attempt of a call.
type request struct {
	method, path string
	body         []byte
	header       map[string]string
	statement    func(signedAt uint64) relayauth.Statement
	lagging      bool
	file         *fileStatement
	// date, when set, is set to a successful answer's Date.
	date *time.Time
}

// fileStatement is one call's statement on a file: the signedAt it sends,
// taken once (0 before), and the file's last before it was taken. A retry
// re-sends at, which the relayer never applied, so a retry after a lost
// reply is a replay the layout answers as a success.
type fileStatement struct {
	hash     [32]byte
	at, prev uint64
	// resignedAt is when the call re-signed past a refusal's changedAt,
	// which it does once; zero before.
	resignedAt time.Time
}

const contentJSON = "application/json"

// do makes r and decodes its JSON answer into out, when out is not nil. A
// statement refused as stale corrects the signing clock from the answer's
// Date and, when that changes signedAt, is signed and sent once more, as AWS
// SDKs correct theirs after a skew refusal (relayer-design.md §6.1); so is a
// delete's refused as signed before its file, when the correction moves
// signedAt later (§3.4). A file's statement refused AUTHORIZATION_MISMATCH
// with the file's changedAt is signed once more, at once, past it, and that
// re-sign, refused AUTHORIZATION_EXPIRED as ahead of the window, is sent
// again unchanged, backing off, until accepted or Options.Wait ends
// (private-reads-design.md §5.3, §12.1).
func (c *Client) do(ctx context.Context, r request, out any) error {
	pauses := 0
	for again := false; ; again = true {
		header := map[string]string{}
		for k, v := range r.header {
			header[k] = v
		}
		var signedAt uint64
		if r.statement != nil {
			if c.key == nil {
				return errNoKey
			}
			signedAt = c.signedAt()
			if fs := r.file; fs != nil {
				if fs.at == 0 {
					fs.at, fs.prev = c.fileSignedAt(fs.hash, 0)
				}
				signedAt = fs.at
			}
			sig, err := relayauth.Sign(c.domain, r.statement(signedAt), c.key)
			if err != nil {
				return err
			}
			header["X-0G-Signature"] = "0x" + hex.EncodeToString(sig)
			header["X-0G-Signed-At"] = strconv.FormatUint(signedAt, 10)
		}
		resp, err := c.send(ctx, r.method, r.path, r.body, header)
		if err == nil {
			if r.date != nil {
				*r.date, _ = http.ParseTime(resp.Header.Get("Date"))
			}
			return decode(resp, out, r)
		}
		var e *Error
		if r.statement == nil || !errors.As(err, &e) {
			return err
		}
		if fs := r.file; fs != nil {
			switch {
			case e.Reason == "AUTHORIZATION_MISMATCH" && e.ChangedAt > 0 && fs.resignedAt.IsZero():
				c.correct(e.Date)
				fs.at, fs.prev = c.fileSignedAt(fs.hash, uint64(e.ChangedAt)+1)
				fs.resignedAt = time.Now()
				continue
			case e.Reason == "AUTHORIZATION_EXPIRED" && !fs.resignedAt.IsZero():
				pause := c.opts.backoff(pauses)
				pauses++
				if time.Since(fs.resignedAt)+pause > c.opts.Wait {
					return err
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(pause):
				}
				continue
			case !fs.resignedAt.IsZero():
				return err
			}
		}
		if again || e.Date.IsZero() {
			return err
		}
		stale := e.Reason == "AUTHORIZATION_EXPIRED"
		if !stale && !(e.Reason == "AUTHORIZATION_MISMATCH" && r.lagging) {
			return err
		}
		c.correct(e.Date)
		now := c.signedAt()
		if (stale && now == signedAt) || (!stale && now <= signedAt) {
			return err
		}
		if fs := r.file; fs != nil {
			// The refused signedAt was never applied: the corrected clock,
			// which may be behind it, replaces it on the file's clock.
			s := max(now, fs.prev+1)
			c.fileReSign(fs.hash, fs.at, s)
			fs.at = s
		}
	}
}

// fileSignedAt takes a signedAt for a statement on file: the signing
// clock, past the file's last and at least floor. It answers it and the
// file's last before it, and records it as the last.
func (c *Client) fileSignedAt(file [32]byte, floor uint64) (s, prev uint64) {
	return c.fileSignedFrom(file, c.signedAt(), floor)
}

// fileSignedFrom is fileSignedAt at now, unix seconds, in place of the
// signing clock.
func (c *Client) fileSignedFrom(file [32]byte, now, floor uint64) (s, prev uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastSigned == nil {
		c.lastSigned = map[[32]byte]uint64{}
	}
	prev = c.lastSigned[file]
	s = max(now, prev+1, floor)
	c.lastSigned[file] = s
	return s, prev
}

// fileReSign replaces old, a signedAt on file refused and never applied,
// with s: the file's last becomes s while it is still old, else the later
// of the two, as another call has signed since.
func (c *Client) fileReSign(file [32]byte, old, s uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if last := c.lastSigned[file]; last == old {
		c.lastSigned[file] = s
	} else {
		c.lastSigned[file] = max(last, s)
	}
}

// decode decodes resp's JSON body into out, when out is not nil, and closes
// it.
func decode(resp *http.Response, out any, r request) error {
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(out); err != nil {
		return fmt.Errorf("%w: %s %s: %w", ErrMalformedAnswer, r.method, r.path, err)
	}
	return nil
}

// correct sets the signing clock to an answer's Date, when it has one.
func (c *Client) correct(date time.Time) {
	if date.IsZero() {
		return
	}
	c.mu.Lock()
	c.skew = date.Sub(c.opts.Now())
	c.mu.Unlock()
}

// signedAt is the signing clock's unix seconds.
func (c *Client) signedAt() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return uint64(c.opts.Now().Add(c.skew).Unix())
}

// send sends one request to the relayer and answers a 2xx response, whose
// body the caller closes, or an *Error: a refusal, or status 0 when no
// answer came back.
func (c *Client) send(ctx context.Context, method, path string, body []byte, header map[string]string) (*http.Response, error) {
	return sendVia(ctx, c.http, c.base, "", method, path, body, header)
}

// sendVia is send through hc, path resolved against base: an absolute URL,
// a hot node's, is sent as it is. Its errors name peer as who was asked
// ("" for the relayer), and never a URL's query, which for a hot node
// carries the ticket.
func sendVia(ctx context.Context, hc *http.Client, base *url.URL, peer, method, path string, body []byte, header map[string]string) (*http.Response, error) {
	ref, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, base.ResolveReference(ref).String(), rd)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL, _, _ = strings.Cut(ue.URL, "?")
		}
		return nil, &Error{Code: "Unavailable", Message: err.Error(), Retry: true, peer: peer, err: err}
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 3 {
		return nil, &Error{Status: resp.StatusCode, Code: "Unknown", peer: peer,
			Message: fmt.Sprintf("redirected to %q: not followed, as the request's signature would go with it", resp.Header.Get("Location"))}
	}
	text, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{Code: "Unavailable", Message: err.Error(), Retry: true, peer: peer, err: err}
	}
	e := refusal(resp, text)
	e.peer = peer
	return nil, e
}

// refusal reads a refusal's answer (relayer-design.md §6.5). One that is not
// the API's JSON came from something in front of the relayer, a proxy's 502
// say: a 502, 503 or 504 then may pass when made again.
func refusal(resp *http.Response, text []byte) *Error {
	var a relaywire.Error
	e := &Error{Status: resp.StatusCode}
	if err := json.Unmarshal(text, &a); err != nil {
		passes := resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout
		e.Code, e.Message, e.Retry = "Unknown", fmt.Sprintf("HTTP %d: %.200s", resp.StatusCode, text), passes
		if passes {
			e.Code = "Unavailable"
		}
	} else {
		e.Code, e.Reason, e.Message, e.Retry = a.Code, a.Reason, a.Message, a.Retry
		e.AccountReason, e.ResetsAt, e.ConsoleURL = a.AccountReason, a.ResetsAt, a.ConsoleURL
		e.Stored, e.Moved, e.Missing = a.Stored, a.Moved, a.Missing
		e.ChangedAt = a.ChangedAt
	}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
		e.RetryAfter = time.Duration(s) * time.Second
	}
	if d, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		e.Date = d
	}
	return e
}

// retrying calls call until it succeeds, riding out what may pass when made
// again (Error.Transient): each pause the answer's Retry-After or the
// backoff, the longer, for as long as Options.Wait allows. The last failure
// is returned as it came.
func (c *Client) retrying(ctx context.Context, call func() error) error {
	deadline := time.Now().Add(c.opts.Wait)
	backoff := c.opts.Backoff
	for {
		err := call()
		var e *Error
		if err == nil || !errors.As(err, &e) || !e.Transient() {
			return err
		}
		pause := max(backoff, e.RetryAfter)
		if time.Now().Add(pause).After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
		backoff = min(2*backoff, c.opts.MaxBackoff)
	}
}

// Info is GET /v1/info: what an upload needs, the chunk size, which the
// data hash commits to, and the largest file and part. Requests are signed
// under the client's own domain, never the one the answer names, which is
// kept for the client to compare with its own.
func (c *Client) Info(ctx context.Context) (relaywire.Info, error) {
	var a relaywire.Info
	err := c.retrying(ctx, func() error { return c.do(ctx, request{method: http.MethodGet, path: "v1/info"}, &a) })
	if err == nil && (a.ChunkSize <= 0 || a.ChunkSize > layout.MaxChunkSize) {
		// A chunk size the protocol never uses would size a buffer by it.
		return relaywire.Info{}, fmt.Errorf("%w: info: a %d-byte chunk", ErrMalformedAnswer, a.ChunkSize)
	}
	if err == nil {
		c.mu.Lock()
		c.seen = &a.Domain
		c.mu.Unlock()
	}
	return a, err
}

// signing is what a begin, a delete, a keyed hot ticket or a standing needs
// before it is sent: the user's key, and a relayer naming the client's own
// signing domain (ErrDomainMismatch naming both otherwise). The relayer's domain is
// asked for once, unless Info has just named it, and a match is remembered.
func (c *Client) signing(ctx context.Context) error {
	if c.key == nil {
		return errNoKey
	}
	c.mu.Lock()
	same, seen := c.sameDomain, c.seen
	c.mu.Unlock()
	if same {
		return nil
	}
	if seen == nil {
		info, err := c.Info(ctx)
		if err != nil {
			return err
		}
		seen = &info.Domain
	}
	if !seen.Is(c.domain) {
		return fmt.Errorf("%w: it names %s, the client signs under %s", ErrDomainMismatch, *seen, relaywire.DomainOf(c.domain))
	}
	c.mu.Lock()
	c.sameDomain = true
	c.mu.Unlock()
	return nil
}

// Delete is DeleteFile of the user's unlabelled file with dataHash.
func (c *Client) Delete(ctx context.Context, dataHash []byte) (transfer.Deletion, error) {
	return c.DeleteFile(ctx, nil, dataHash, 0)
}

// DeleteLabelled is DeleteFile answering only whether it failed: no such
// file, or none with the id expected, is done, nil.
func (c *Client) DeleteLabelled(ctx context.Context, label []byte, dataHash []byte, expectedFileID uint64) error {
	_, err := c.DeleteFile(ctx, label, dataHash, expectedFileID)
	if errors.Is(err, transfer.ErrNoSuchFile) {
		return nil
	}
	return err
}

// DeleteFile is DELETE /v1/files/{dataHash}?label=&expectedFileId=: the
// user's file with dataHash under label (nil for none), signed as a Delete
// over both; expectedFileID, when not 0, narrows it to that file, unsigned.
// It answers the file deleted, when, whether this call deleted it, and how
// many of its positions the nodes have yet to erase; made again it reports
// how far that erasure has got. No such file of the user's, or one with
// another id than expected, is transfer.ErrNoSuchFile: the relayer's NotFound
// refusal alone, any other 404 (a proxy's page) the error it is.
func (c *Client) DeleteFile(ctx context.Context, label, dataHash []byte, expectedFileID uint64) (transfer.Deletion, error) {
	if err := c.signing(ctx); err != nil {
		return transfer.Deletion{}, err
	}
	q := url.Values{}
	if len(label) > 0 {
		q.Set("label", hex.EncodeToString(label))
	}
	if expectedFileID > 0 {
		q.Set("expectedFileId", strconv.FormatUint(expectedFileID, 10))
	}
	path := "v1/files/" + hex.EncodeToString(dataHash)
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var a relaywire.Deletion
	r := request{method: http.MethodDelete, path: path, lagging: true,
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.Delete, Label: label, DataHash: [32]byte(dataHash), SignedAt: signedAt}
		}}
	err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) })
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound && e.Code == "NotFound" {
		return transfer.Deletion{}, fmt.Errorf("%w: %w", transfer.ErrNoSuchFile, err)
	}
	if err != nil {
		return transfer.Deletion{}, err
	}
	return transfer.Deletion{FileID: uint64(a.FileID), DeletedAt: time.Unix(a.DeletedAt, 0).UTC(), DeletedNow: a.DeletedNow, Erasing: a.Erasing}, nil
}

// ListFiles is GET /v1/files (storage-accounts-design.md §6, §7;
// relayer-design.md §6.7): the available files of the client's key's
// account, whichever of its keys uploaded them, newest first, at most limit
// of them (0 is the relayer's default, 100), with file ids below before (0:
// from the newest), signed as a List statement. A page's Next passed back as
// before reads the next page, until Next is 0. A client without a key fails
// before any request.
func (c *Client) ListFiles(ctx context.Context, limit uint32, before uint64) (transfer.Listing, error) {
	if err := c.signing(ctx); err != nil {
		return transfer.Listing{}, err
	}
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.FormatUint(uint64(limit), 10))
	}
	if before > 0 {
		q.Set("before", strconv.FormatUint(before, 10))
	}
	path := "v1/files"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	r := request{method: http.MethodGet, path: path,
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.List, SignedAt: signedAt}
		}}
	var a relaywire.Listing
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return transfer.Listing{}, err
	}
	l := transfer.Listing{Files: make([]transfer.ListedFile, len(a.Files)), Next: uint64(a.Next)}
	for i, f := range a.Files {
		l.Files[i] = transfer.ListedFile{FileID: uint64(f.FileID), DataHash: f.DataHash[:], FileSize: f.FileSize, AvailableAt: time.Unix(f.AvailableAt, 0).UTC(),
			Public: f.Public, Object: f.Object, PaidBy: f.PaidBy}
	}
	return l, nil
}
