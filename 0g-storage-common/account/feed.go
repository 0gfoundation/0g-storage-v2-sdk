package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// CursorGoneError is a feed call answered 410 cursor_gone: the events after
// the cursor sent are no longer all kept, as it is older than the oldest the
// service keeps ([feed] retention_secs) or past its head (its database
// restored from a backup behind it). Read on from Head once whatever was
// cached from the feed is dropped; a Head below the cursor sent is such a
// restore.
type CursorGoneError struct{ Head Cursor }

// Error is "account: the feed's events after that cursor are gone; the head
// is <head>".
func (e *CursorGoneError) Error() string {
	return fmt.Sprintf("account: the feed's events after that cursor are gone; the head is %d", e.Head)
}

// ErrWaitTooLong is a feed call whose wait is not under the HTTP client's
// timeout, which would end the long-poll before the service answers it.
var ErrWaitTooLong = errors.New("account: the feed's wait is not under the HTTP client's timeout")

// Feed long-polls the events after the cursor after (GET /v1/feed): up to
// [feed] max_events (1000) of them, in order, or, with none yet, the first
// to come within wait (which the service caps at [feed] max_wait_ms, 30 s);
// and the cursor to read on from. The cursor passes the events this key does
// not read (another product's; without lookup, its own product's), so it may
// run past the last event, or move with none. A 200 without the cursor,
// which the service always answers, or whose cursor is behind after, or
// whose events are not strictly ascending, each past after and at most its
// cursor, is ErrMalformedAnswer. A wait not under the HTTP client's
// timeout, when it has one, is ErrWaitTooLong, and nothing is sent. A 410
// carrying the head, the service's cursor_gone, is a *CursorGoneError.
func (c *Client) Feed(ctx context.Context, after Cursor, wait time.Duration) ([]Event, Cursor, error) {
	if t := c.http.Timeout; t > 0 && wait >= t {
		return nil, 0, fmt.Errorf("%w: wait %v, timeout %v", ErrWaitTooLong, wait, t)
	}
	query := url.Values{
		"after":   {strconv.FormatInt(int64(after), 10)},
		"wait_ms": {strconv.FormatInt(wait.Milliseconds(), 10)},
	}
	var answer struct {
		Events []Event `json:"events"`
		Cursor *Cursor `json:"cursor"` // nil: not answered, never read as 0
	}
	err := c.call(ctx, http.MethodGet, "/v1/feed", query, nil, &answer)
	if head, ok := goneHead(err); ok {
		return nil, 0, &CursorGoneError{Head: head}
	}
	if err != nil {
		return nil, 0, err
	}
	if answer.Cursor == nil {
		return nil, 0, fmt.Errorf("%w: GET /v1/feed after %d answered no cursor", ErrMalformedAnswer, after)
	}
	cursor := *answer.Cursor
	if cursor < after {
		return nil, 0, fmt.Errorf("%w: GET /v1/feed after %d answered the cursor %d, behind it", ErrMalformedAnswer,
			after, cursor)
	}
	last := after
	for i, e := range answer.Events {
		if e.Seq <= last || e.Seq > cursor {
			return nil, 0, fmt.Errorf("%w: GET /v1/feed after %d answered seq %d at index %d, not in (%d, %d]",
				ErrMalformedAnswer, after, e.Seq, i, last, cursor)
		}
		last = e.Seq
	}
	return answer.Events, cursor, nil
}

// goneHead is the head a 410 carries: the service's cursor_gone,
// {"error":{"code":"cursor_gone",…},"head"}. Any other error has none, a 410
// without a head (a proxy's) included: it stays the *Error it is, never a
// gone cursor whose head reads as 0.
func goneHead(err error) (Cursor, bool) {
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusGone {
		return 0, false
	}
	var answer struct {
		Head *Cursor `json:"head"`
	}
	if json.Unmarshal(e.body, &answer) != nil || answer.Head == nil {
		return 0, false
	}
	return *answer.Head, true
}

// The feed loop's defaults, for a FeedLoop that sets none.
const (
	DefaultFeedWait       = 25 * time.Second       // under the service's [feed] max_wait_ms, 30 s
	DefaultFeedBackoff    = 500 * time.Millisecond // the first pause after a failure
	DefaultFeedMaxBackoff = 30 * time.Second       // where the doubling pause stops
)

// Feeder long-polls the feed as Client.Feed does: *Client is one; so is any
// type with its Feed method (a cache's lookup, a test's stub).
type Feeder interface {
	Feed(ctx context.Context, after Cursor, wait time.Duration) ([]Event, Cursor, error)
}

var _ Feeder = (*Client)(nil)

// FeedLoop is the one loop over the feed (spec §6). From the cursor Load
// gives, it long-polls Client, applies each page's events and then saves the
// page's cursor, so that a restart resumes where it stopped and every event
// is applied at least once. A page with no events saves its cursor when it
// moved (past events this key does not read). After a 410 cursor_gone it
// calls Gone with the head, restored when the head is below the cursor sent
// (the service's database restored from a backup), then saves the head and
// reads on from it at once; a 410 whose head is the cursor sent, which the
// service never answers, is a failed poll. A failed Load, poll, Apply, Gone
// or Save keeps the cursor and is tried again after a pause of Backoff,
// doubling up to MaxBackoff, and back to Backoff after a success; but a
// failed Save of the head Gone took is tried again alone, as polling from
// the old cursor would skip a restored feed's new events up to it. Every
// hook must be set; a zero or negative duration takes its default.
type FeedLoop struct {
	Client              Feeder
	Wait                time.Duration // each long-poll's wait; 0: DefaultFeedWait
	Backoff, MaxBackoff time.Duration // the pause after a failure, doubling; 0: the defaults

	// Load is the persisted cursor, 0 before any.
	Load func(ctx context.Context) (Cursor, error)
	// Save persists c: after Apply, and after Gone with the head.
	Save func(ctx context.Context, c Cursor) error
	// Apply takes a page's events, in order. It must be idempotent: a failed
	// Save re-applies.
	Apply func(ctx context.Context, events []Event) error
	// Gone drops caches; restored when head < the cursor sent. It must be
	// idempotent: a failed Gone, or a restart before the head is saved, runs
	// it again.
	Gone func(ctx context.Context, head Cursor, restored bool) error
	// Polled is called after every poll (the layout's max_stale clock): nil
	// when the service answered, 200 or a 410 whose head is not the cursor
	// sent, else Feed's error, a 410 whose head is the cursor sent included
	// (its *CursorGoneError). A poll that ctx cut short is not reported.
	Polled func(err error)

	sleep func(ctx context.Context, d time.Duration) bool // takes each pause, false if ctx ended first; nil: sleep
}

// Run runs the loop until ctx ends, then returns ctx.Err(): nothing else
// ends it, and a call or a pause under way ends with ctx.
func (l *FeedLoop) Run(ctx context.Context) error {
	wait := orDefault(l.Wait, DefaultFeedWait)
	b := &backoff{first: orDefault(l.Backoff, DefaultFeedBackoff), max: orDefault(l.MaxBackoff, DefaultFeedMaxBackoff),
		sleep: l.sleep}
	b.reset()
	cursor, err := l.Load(ctx)
	for ; err != nil; cursor, err = l.Load(ctx) {
		if !b.wait(ctx) {
			return ctx.Err()
		}
	}
	b.reset()
	unsaved := false // cursor is the head Gone took, not yet saved
	for {
		var err error
		if unsaved {
			err = l.Save(ctx, cursor)
			unsaved = err != nil
		} else {
			cursor, unsaved, err = l.poll(ctx, cursor, wait)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			b.reset()
		} else if !b.wait(ctx) {
			return ctx.Err()
		}
	}
}

// poll asks for the events after cursor and takes the answer, returning the
// cursor to read on from: cursor itself when anything failed (err), but the
// head once Gone took it, unsaved (true) while its Save failed.
func (l *FeedLoop) poll(ctx context.Context, cursor Cursor, wait time.Duration) (Cursor, bool, error) {
	events, next, err := l.Client.Feed(ctx, cursor, wait)
	var gone *CursorGoneError
	switch {
	case ctx.Err() != nil:
		return cursor, false, ctx.Err()
	case errors.As(err, &gone) && gone.Head != cursor:
		l.Polled(nil)
		if err := l.Gone(ctx, gone.Head, gone.Head < cursor); err != nil {
			return cursor, false, err
		}
		err = l.Save(ctx, gone.Head)
		return gone.Head, err != nil, err
	case err != nil:
		l.Polled(err)
		return cursor, false, err
	}
	l.Polled(nil)
	if len(events) > 0 {
		if err := l.Apply(ctx, events); err != nil {
			return cursor, false, err
		}
	}
	if next != cursor {
		if err := l.Save(ctx, next); err != nil {
			return cursor, false, err
		}
	}
	return next, false, nil
}

// backoff is the pause after a failure: first, doubling up to max, and first
// again after a success, taken by sleep (nil: the package's sleep).
type backoff struct {
	first, max, next time.Duration
	sleep            func(ctx context.Context, d time.Duration) bool
}

// reset makes the next pause the first.
func (b *backoff) reset() { b.next = min(b.first, b.max) }

// wait takes the next pause, doubling the one after it: false when ctx ended
// first.
func (b *backoff) wait(ctx context.Context) bool {
	d := b.next
	b.next = min(2*d, b.max)
	if b.sleep == nil {
		return sleep(ctx, d)
	}
	return b.sleep(ctx, d)
}

// sleep waits d, or until ctx ends: false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// orDefault is d, or def when d is zero or negative.
func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}
