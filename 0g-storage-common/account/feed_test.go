package account

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// feedPage is a feed answer of a key event per seq, in order, and cursor.
func feedPage(cursor Cursor, seqs ...Cursor) string {
	events := make([]string, len(seqs))
	for i, seq := range seqs {
		events[i] = fmt.Sprintf(`{"seq":%d,"kind":"key","id":"0193a8f0-6c1e-7a00-8000-00000000000b","at":1800000001}`, seq)
	}
	return fmt.Sprintf(`{"events":[%s],"cursor":%d}`, strings.Join(events, ","), cursor)
}

// A feed call asks for the events after the cursor, with its wait in
// milliseconds, and answers them in order with the cursor to read on from,
// a verdict or a suspension event carrying its detail.
func TestFeedAsksAfterTheCursor(t *testing.T) {
	srv, seen := fixtureServer(t, http.StatusOK, "feed.json")
	events, cursor, err := clientOf(t, srv).Feed(ctx, 4700, 25*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const uri = "/v1/feed?after=4700&wait_ms=25000"
	if method, got := seen(); method != http.MethodGet || got != uri {
		t.Errorf("asked %s %s, want GET %s", method, got, uri)
	}
	if cursor != 4706 || len(events) != 6 {
		t.Fatalf("cursor %d, %d events; want cursor 4706 and 6 events", cursor, len(events))
	}
	if v := events[4].Verdict; v == nil || v.Reason != ReasonNoFunds {
		t.Errorf("the fifth event's verdict %+v, want reason no_funds", v)
	}
	if s := events[5].Suspension; s == nil || s.ReclaimAt != 1_802_592_000 {
		t.Errorf("the sixth event's suspension %+v, want reclaimable at 1802592000", s)
	}
}

// A 200 is taken only when its cursor is at or past the cursor sent and its
// events run strictly ascending after the cursor sent, up to its own; any
// other is ErrMalformedAnswer, with no events: taken, it would move the
// cursor back, skip events or apply one twice.
func TestFeedRefusesAMalformedAnswer(t *testing.T) {
	for _, tc := range []struct{ name, answer string }{
		{"a cursor behind the one sent", feedPage(4699)},
		{"an event at the cursor sent", feedPage(4700, 4700)},
		{"an event past the answer's cursor", feedPage(4701, 4702)},
		{"events out of order", feedPage(4702, 4702, 4701)},
		{"an event twice", feedPage(4701, 4701, 4701)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events, cursor, err := clientOf(t, scriptedJSON(t, http.StatusOK, tc.answer)).Feed(ctx, 4700, time.Second)
			if !errors.Is(err, ErrMalformedAnswer) || events != nil || cursor != 0 {
				t.Errorf("Feed = %v, %d, %v; want nil, 0, ErrMalformedAnswer", events, cursor, err)
			}
		})
	}
}

// A 200 without the cursor, {} or null among them, is ErrMalformedAnswer,
// with no events: the service always answers the cursor. Taken after 0, it
// would be a page of no events at cursor 0, an answered poll that a feed
// loop follows with the next at once.
func TestFeedRefusesAnAnswerWithoutTheCursor(t *testing.T) {
	for _, answer := range []string{`{}`, `null`, `{"events":[]}`} {
		events, cursor, err := clientOf(t, scriptedJSON(t, http.StatusOK, answer)).Feed(ctx, 0, time.Second)
		if !errors.Is(err, ErrMalformedAnswer) || events != nil || cursor != 0 {
			t.Errorf("200 %s after 0: Feed = %v, %d, %v; want nil, 0, ErrMalformedAnswer", answer, events, cursor, err)
		}
	}
}

// The cursor passes the events this key does not read, so a 200's cursor may
// run past its last event, or move with none: the answer is taken. With no
// events at all, the cursor stays where it was.
func TestFeedTakesACursorPastItsEvents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer string
		seqs   []Cursor
		cursor Cursor
	}{
		{"no events, the cursor where it was", feedPage(4700), nil, 4700},
		{"no events, the cursor past events not read", feedPage(4705), nil, 4705},
		{"an event, the cursor past it", feedPage(4705, 4702), []Cursor{4702}, 4705},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events, cursor, err := clientOf(t, scriptedJSON(t, http.StatusOK, tc.answer)).Feed(ctx, 4700, time.Second)
			var seqs []Cursor
			for _, e := range events {
				seqs = append(seqs, e.Seq)
			}
			if err != nil || cursor != tc.cursor || !slices.Equal(seqs, tc.seqs) {
				t.Errorf("Feed = events %v, cursor %d, %v; want events %v and cursor %d", seqs, cursor, err, tc.seqs,
					tc.cursor)
			}
		})
	}
}

// A wait not under the HTTP client's timeout is ErrWaitTooLong, and nothing
// is sent: the client would give up on the long-poll before the service
// answered it. A wait under it is sent.
func TestFeedWaitUnderTheHTTPTimeout(t *testing.T) {
	sent := new(counting)
	c, err := New(Config{URL: scriptedJSON(t, http.StatusOK, feedPage(0)).URL, Key: mustKey(t),
		HTTP: &http.Client{Transport: sent, Timeout: 10 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	events, cursor, err := c.Feed(ctx, 0, 10*time.Second)
	if !errors.Is(err, ErrWaitTooLong) || events != nil || cursor != 0 {
		t.Errorf("Feed(0, 10 s) = %v, %d, %v; want nil, 0, ErrWaitTooLong", events, cursor, err)
	}
	if n := sent.n.Load(); n != 0 {
		t.Errorf("Feed(0, 10 s) sent %d requests, want none", n)
	}
	if _, _, err := c.Feed(ctx, 0, 10*time.Second-time.Millisecond); err != nil || sent.n.Load() != 1 {
		t.Errorf("Feed(0, 9.999 s) = %v, %d requests sent; want it sent once and answered", err, sent.n.Load())
	}
}

// A 410 carrying the head, the service's cursor_gone, is a *CursorGoneError
// with the head to read on from. A 410 without a head (a proxy's) stays the
// *Error it is: never a gone cursor whose head reads as 0, which a feed loop
// would take for the service restored behind its cursor. Another status
// stays its *Error whatever its body carries.
func TestFeedGoneCarriesTheHead(t *testing.T) {
	srv, _ := fixtureServer(t, http.StatusGone, "gone.json")
	events, cursor, err := clientOf(t, srv).Feed(ctx, 4800, time.Second)
	var gone *CursorGoneError
	if !errors.As(err, &gone) || gone.Head != 4700 || events != nil || cursor != 0 {
		t.Fatalf("Feed = %v, %d, %v; want nil, 0, *CursorGoneError{Head: 4700}", events, cursor, err)
	}
	if want := "account: the feed's events after that cursor are gone; the head is 4700"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}

	for _, tc := range []struct {
		status int
		body   string
	}{
		{http.StatusGone, "<html>410 Gone</html>"},
		{http.StatusGone, `{"error":{"code":"cursor_gone","message":"the events after that cursor are gone"}}`},
		{http.StatusServiceUnavailable, `{"error":{"code":"unavailable","message":"try again"},"head":4700}`},
	} {
		events, cursor, err := clientOf(t, scriptedJSON(t, tc.status, tc.body)).Feed(ctx, 4800, time.Second)
		var e *Error
		if errors.As(err, new(*CursorGoneError)) || !errors.As(err, &e) || e.Status != tc.status || events != nil ||
			cursor != 0 {
			t.Errorf("a %d of %s: Feed = %v, %d, %v; want its *Error, no gone cursor", tc.status, tc.body, events,
				cursor, err)
		}
	}
}
