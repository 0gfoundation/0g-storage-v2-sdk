package account

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A feedAnswer answers one poll of a feedScript.
type feedAnswer func(w http.ResponseWriter, r *http.Request)

// page answers 200 with body, a feed answer.
func page(body string) feedAnswer {
	return func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, body) }
}

// status answers code with the service's error unavailable.
func status(code int) feedAnswer {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, code, `{"error":{"code":"unavailable","message":"try again"}}`)
	}
}

// gone answers the service's 410 cursor_gone, carrying head.
func gone(head Cursor) feedAnswer {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusGone, fmt.Sprintf(`{"error":{"code":"cursor_gone",`+
			`"message":"the events after that cursor are gone; read on from the head"},"head":%d}`, head))
	}
}

// hang never answers: it holds the poll until the poller hangs up.
func hang() feedAnswer {
	return func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
}

// feedServer is a feed answering its polls from a script, and a Feeder
// polling it through a client.
type feedServer struct {
	*httptest.Server
	client *Client
	mu     sync.Mutex
	uris   []string    // each poll's RequestURI, in order
	times  []time.Time // when each poll arrived
}

// feedScript is a feed answering its polls with answers in turn, then
// holding every later poll as hang does.
func feedScript(t *testing.T, answers ...feedAnswer) *feedServer {
	t.Helper()
	s := &feedServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		n := len(s.uris)
		s.uris, s.times = append(s.uris, r.URL.RequestURI()), append(s.times, time.Now())
		s.mu.Unlock()
		if n < len(answers) {
			answers[n](w, r)
		} else {
			hang()(w, r)
		}
	}))
	t.Cleanup(s.Close)
	s.client = clientOf(t, s.Server)
	return s
}

// Feed polls the feed through a client of it.
func (s *feedServer) Feed(ctx context.Context, after Cursor, wait time.Duration) ([]Event, Cursor, error) {
	return s.client.Feed(ctx, after, wait)
}

// asked is the RequestURI of each poll so far, in order.
func (s *feedServer) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.uris)
}

// arrived is when poll i arrived.
func (s *feedServer) arrived(i int) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.times[i]
}

// askAfter is the RequestURI of a poll after the cursor with the default
// wait, 25 s.
func askAfter(after Cursor) string { return fmt.Sprintf("/v1/feed?after=%d&wait_ms=25000", after) }

// stubAnswer is one answer of a stubFeeder: events and the cursor, or err.
type stubAnswer struct {
	events []Event
	cursor Cursor
	err    error
}

// stub is a Feeder with no HTTP.
type stub struct {
	answers []stubAnswer
	mu      sync.Mutex
	afters  []Cursor // the cursor each call asked after, in order
}

// stubFeeder is a Feeder with no HTTP answering answers in turn, then holding
// every later call until its context ends.
func stubFeeder(answers ...stubAnswer) *stub { return &stub{answers: answers} }

func (s *stub) Feed(ctx context.Context, after Cursor, _ time.Duration) ([]Event, Cursor, error) {
	s.mu.Lock()
	n := len(s.afters)
	s.afters = append(s.afters, after)
	s.mu.Unlock()
	if n < len(s.answers) {
		return s.answers[n].events, s.answers[n].cursor, s.answers[n].err
	}
	<-ctx.Done()
	return nil, 0, ctx.Err()
}

// saw is the cursor each call asked after, in order.
func (s *stub) saw() []Cursor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.afters)
}

// loopLog is what a test loop's hooks did, in order.
type loopLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *loopLog) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// read is the lines so far.
func (l *loopLog) read() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// countPrefix is how many of lines start with prefix.
func countPrefix(lines []string, prefix string) int {
	n := 0
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

// testLoop is a loop over f from cursor, pausing a millisecond after a first
// failure, whose hooks log "apply <seq>" per event ("apply none" for none),
// "save <c>", "gone <head> <restored>" and "polled <err>" to log.
func testLoop(f Feeder, cursor Cursor, log *loopLog) *FeedLoop {
	return &FeedLoop{
		Client:  f,
		Backoff: time.Millisecond,
		Load:    func(context.Context) (Cursor, error) { return cursor, nil },
		Save: func(_ context.Context, c Cursor) error {
			log.add("save %d", c)
			return nil
		},
		Apply: func(_ context.Context, events []Event) error {
			if len(events) == 0 {
				log.add("apply none")
			}
			for _, e := range events {
				log.add("apply %d", e.Seq)
			}
			return nil
		},
		Gone: func(_ context.Context, head Cursor, restored bool) error {
			log.add("gone %d %t", head, restored)
			return nil
		},
		Polled: func(err error) { log.add("polled %v", err) },
	}
}

// failApplyOnce makes loop's first Apply fail once it has run.
func failApplyOnce(loop *FeedLoop) {
	apply, failed := loop.Apply, false
	loop.Apply = func(ctx context.Context, events []Event) error {
		if err := apply(ctx, events); err != nil || failed {
			return err
		}
		failed = true
		return errors.New("apply failed")
	}
}

// failSaveOnce makes loop's first Save fail once it has run.
func failSaveOnce(loop *FeedLoop) {
	save, failed := loop.Save, false
	loop.Save = func(ctx context.Context, c Cursor) error {
		if err := save(ctx, c); err != nil || failed {
			return err
		}
		failed = true
		return errors.New("save failed")
	}
}

// failGoneOnce makes loop's first Gone fail once it has run.
func failGoneOnce(loop *FeedLoop) {
	hook, failed := loop.Gone, false
	loop.Gone = func(ctx context.Context, head Cursor, restored bool) error {
		if err := hook(ctx, head, restored); err != nil || failed {
			return err
		}
		failed = true
		return errors.New("gone failed")
	}
}

// watchPauses has loop record each pause it takes in the slice returned,
// read once Run has returned.
func watchPauses(loop *FeedLoop) *[]time.Duration {
	pauses := new([]time.Duration)
	loop.sleep = func(ctx context.Context, d time.Duration) bool {
		*pauses = append(*pauses, d)
		return sleep(ctx, d)
	}
	return pauses
}

// runUntil runs loop until cond holds, then cancels its context. It fails
// the test if Run returns before cond holds, if cond does not hold within
// 5 s, or unless Run then returns context.Canceled within 5 s.
func runUntil(t *testing.T, loop *FeedLoop, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	timeout := time.After(5 * time.Second)
	for !cond() {
		select {
		case err := <-done:
			t.Fatalf("Run returned %v before the condition held", err)
		case <-timeout:
			t.Fatal("the condition did not hold within 5 s")
		case <-tick.C:
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("Run = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return within 5 s of its context's cancel")
	}
}

// A page's events are applied before its cursor is saved, Polled hearing of
// the answer first, and the next poll asks after that cursor with the
// default wait. An empty page at the cursor applies and saves nothing; one
// whose cursor passed events this key does not read saves that cursor, with
// nothing to apply.
func TestFeedLoopAppliesThenSaves(t *testing.T) {
	srv := feedScript(t, page(feedPage(11, 11)), page(feedPage(11)), page(feedPage(14)))
	var log loopLog
	runUntil(t, testLoop(srv, 10, &log), func() bool { return len(srv.asked()) == 4 })
	want := []string{"polled <nil>", "apply 11", "save 11", "polled <nil>", "polled <nil>", "save 14"}
	if got := log.read(); !slices.Equal(got, want) {
		t.Errorf("the hooks ran %q, want %q", got, want)
	}
	wantAsked := []string{askAfter(10), askAfter(11), askAfter(11), askAfter(14)}
	if got := srv.asked(); !slices.Equal(got, wantAsked) {
		t.Errorf("the polls asked %q, want %q", got, wantAsked)
	}
}

// A failed poll is asked again from the same cursor after a pause of
// Backoff, doubling up to MaxBackoff (10 ms, then 15 ms), and Polled hears
// of each failure.
func TestFeedLoopBacksOffAndRetriesTheSameCursor(t *testing.T) {
	srv := feedScript(t, status(http.StatusServiceUnavailable), status(http.StatusServiceUnavailable),
		page(feedPage(12)))
	var log loopLog
	loop := testLoop(srv, 12, &log)
	loop.Backoff, loop.MaxBackoff = 10*time.Millisecond, 15*time.Millisecond
	pauses := watchPauses(loop)
	runUntil(t, loop, func() bool { return len(srv.asked()) == 4 })
	if d := srv.arrived(2).Sub(srv.arrived(0)); d < 25*time.Millisecond {
		t.Errorf("the third poll came %v after the first, want at least 25 ms", d)
	}
	if want := []time.Duration{10 * time.Millisecond, 15 * time.Millisecond}; !slices.Equal(*pauses, want) {
		t.Errorf("the pauses were %v, want %v", *pauses, want)
	}
	for i, uri := range srv.asked() {
		if uri != askAfter(12) {
			t.Errorf("poll %d asked %s, want %s", i, uri, askAfter(12))
		}
	}
	failed := "polled account service: 503 unavailable: try again"
	if got, want := log.read(), []string{failed, failed, "polled <nil>"}; !slices.Equal(got, want) {
		t.Errorf("the hooks ran %q, want %q", got, want)
	}
}

// A failed Apply keeps the cursor and pauses: the page is fetched and
// applied again, and its cursor saved once it applies. So does a failed
// Save, which is why Apply must be idempotent.
func TestFeedLoopReappliesAfterAFailedApply(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(*FeedLoop)
		want []string
	}{
		{"Apply fails once", failApplyOnce, []string{"polled <nil>", "apply 11", "polled <nil>", "apply 11", "save 11"}},
		{"Save fails once", failSaveOnce,
			[]string{"polled <nil>", "apply 11", "save 11", "polled <nil>", "apply 11", "save 11"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := feedScript(t, page(feedPage(11, 11)), page(feedPage(11, 11)))
			var log loopLog
			loop := testLoop(srv, 10, &log)
			tc.fail(loop)
			pauses := watchPauses(loop)
			runUntil(t, loop, func() bool { return len(srv.asked()) == 3 })
			if got := log.read(); !slices.Equal(got, tc.want) {
				t.Errorf("the hooks ran %q, want %q", got, tc.want)
			}
			wantAsked := []string{askAfter(10), askAfter(10), askAfter(11)}
			if got := srv.asked(); !slices.Equal(got, wantAsked) {
				t.Errorf("the polls asked %q, want %q", got, wantAsked)
			}
			if want := []time.Duration{time.Millisecond}; !slices.Equal(*pauses, want) {
				t.Errorf("the pauses were %v, want %v", *pauses, want)
			}
		})
	}
}

// Run ends with its context and returns context.Canceled (runUntil checks
// it): from a poll never answered, which Polled does not hear of, and from a
// pause after a failed poll or a failed Load, however long the pause.
func TestFeedLoopStopsWithItsContext(t *testing.T) {
	t.Run("in a poll never answered", func(t *testing.T) {
		srv := feedScript(t, hang())
		var log loopLog
		runUntil(t, testLoop(srv, 10, &log), func() bool { return len(srv.asked()) == 1 })
		if got := log.read(); len(got) != 0 {
			t.Errorf("the hooks ran %q, want none", got)
		}
	})
	t.Run("in a pause after a failed poll", func(t *testing.T) {
		var log loopLog
		loop := testLoop(feedScript(t, status(http.StatusServiceUnavailable)), 10, &log)
		loop.Backoff, loop.MaxBackoff = time.Hour, time.Hour
		pauses := watchPauses(loop)
		// Run looks at its context between Polled and the pause, so the
		// cancel waits for the pause to begin.
		var pausing atomic.Bool
		watched := loop.sleep
		loop.sleep = func(ctx context.Context, d time.Duration) bool {
			pausing.Store(true)
			return watched(ctx, d)
		}
		runUntil(t, loop, pausing.Load)
		if got := log.read(); countPrefix(got, "polled account service: 503") != 1 {
			t.Errorf("the hooks ran %q, want one failed poll", got)
		}
		if want := []time.Duration{time.Hour}; !slices.Equal(*pauses, want) {
			t.Errorf("the pauses were %v, want %v", *pauses, want)
		}
	})
	t.Run("in a pause after a failed Load", func(t *testing.T) {
		var log loopLog
		loop := testLoop(feedScript(t), 10, &log)
		loop.Backoff, loop.MaxBackoff = time.Hour, time.Hour
		pauses := watchPauses(loop)
		var loads atomic.Int32
		loop.Load = func(context.Context) (Cursor, error) {
			loads.Add(1)
			return 0, errors.New("the database is down")
		}
		runUntil(t, loop, func() bool { return loads.Load() == 1 })
		if want := []time.Duration{time.Hour}; !slices.Equal(*pauses, want) {
			t.Errorf("the pauses were %v, want %v", *pauses, want)
		}
	})
}

// A failed Load is tried again after the backoff while Run goes on, and the
// first poll asks after the cursor the Load that answers gives. Polled hears
// of polls only, not of the failed Loads.
func TestFeedLoopRetriesAFailedLoad(t *testing.T) {
	srv := feedScript(t)
	var log loopLog
	loop := testLoop(srv, 0, &log)
	loop.Backoff = 10 * time.Millisecond
	pauses := watchPauses(loop)
	var loads atomic.Int32
	loop.Load = func(context.Context) (Cursor, error) {
		if loads.Add(1) <= 2 {
			return 0, errors.New("the database is down")
		}
		return 10, nil
	}
	start := time.Now()
	runUntil(t, loop, func() bool { return len(srv.asked()) == 1 })
	if d := srv.arrived(0).Sub(start); d < 20*time.Millisecond {
		t.Errorf("the first poll came %v after Run started, want at least 20 ms", d)
	}
	if want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}; !slices.Equal(*pauses, want) {
		t.Errorf("the pauses were %v, want %v", *pauses, want)
	}
	if got := srv.asked()[0]; got != askAfter(10) {
		t.Errorf("the first poll asked %s, want %s", got, askAfter(10))
	}
	if n := loads.Load(); n != 3 {
		t.Errorf("Load ran %d times, want 3", n)
	}
	if n := countPrefix(log.read(), "polled"); n != 0 {
		t.Errorf("Polled heard of %d polls, want none", n)
	}
}

// After a success, a Load that answers or a poll answered, the next pause is
// Backoff again, not the doubled one: 10 ms after each, where 20 ms had come
// next.
func TestFeedLoopBackoffStartsOverAfterASuccess(t *testing.T) {
	srv := feedScript(t, status(http.StatusServiceUnavailable), page(feedPage(12)),
		status(http.StatusServiceUnavailable))
	var log loopLog
	loop := testLoop(srv, 12, &log)
	loop.Backoff, loop.MaxBackoff = 10*time.Millisecond, time.Second
	pauses := watchPauses(loop)
	load := loop.Load
	var loads atomic.Int32
	loop.Load = func(ctx context.Context) (Cursor, error) {
		if loads.Add(1) == 1 {
			return 0, errors.New("the database is down")
		}
		return load(ctx)
	}
	runUntil(t, loop, func() bool { return len(srv.asked()) == 4 })
	ms10 := 10 * time.Millisecond
	if want := []time.Duration{ms10, ms10, ms10}; !slices.Equal(*pauses, want) {
		t.Errorf("the pauses were %v, want %v", *pauses, want)
	}
}

// After a 410 cursor_gone, Gone hears the head, not restored when the head
// is past the cursor sent; then the head is saved, and the next poll asks
// after it at once, with no pause. A failed Gone keeps the cursor and
// pauses: the next poll is gone again, and Gone runs again. A failed save of
// the head pauses and saves the head again, alone, before a poll asks after
// it: Gone does not run again.
func TestFeedLoopTakesTheHeadOn410(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fail    func(*FeedLoop)
		answers []feedAnswer
		want    []string // what the hooks did
		asked   []Cursor // what each poll asked after
		pauses  int
	}{
		{"Gone and Save pass", func(*FeedLoop) {}, []feedAnswer{gone(50)},
			[]string{"polled <nil>", "gone 50 false", "save 50"}, []Cursor{10, 50}, 0},
		{"Gone fails once", failGoneOnce, []feedAnswer{gone(50), gone(50)},
			[]string{"polled <nil>", "gone 50 false", "polled <nil>", "gone 50 false", "save 50"}, []Cursor{10, 10, 50}, 1},
		{"Save fails once", failSaveOnce, []feedAnswer{gone(50)},
			[]string{"polled <nil>", "gone 50 false", "save 50", "save 50"}, []Cursor{10, 50}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := feedScript(t, tc.answers...)
			var log loopLog
			loop := testLoop(srv, 10, &log)
			tc.fail(loop)
			pauses := watchPauses(loop)
			runUntil(t, loop, func() bool { return len(srv.asked()) == len(tc.asked) })
			if got := log.read(); !slices.Equal(got, tc.want) {
				t.Errorf("the hooks ran %q, want %q", got, tc.want)
			}
			var wantAsked []string
			for _, after := range tc.asked {
				wantAsked = append(wantAsked, askAfter(after))
			}
			if got := srv.asked(); !slices.Equal(got, wantAsked) {
				t.Errorf("the polls asked %q, want %q", got, wantAsked)
			}
			if len(*pauses) != tc.pauses {
				t.Errorf("the loop paused %v, want %d pauses", *pauses, tc.pauses)
			}
		})
	}
}

// A 410 whose head is the cursor sent, which the service never answers (no
// event after the cursor can be gone), is a failed poll: Polled hears of it,
// neither Gone nor Save runs, and the cursor is asked again after a pause,
// never at once and over again.
func TestFeedLoopPausesAfterA410AtTheCursor(t *testing.T) {
	srv := feedScript(t, gone(10), page(feedPage(10)))
	var log loopLog
	loop := testLoop(srv, 10, &log)
	pauses := watchPauses(loop)
	runUntil(t, loop, func() bool { return len(srv.asked()) == 3 })
	want := []string{"polled account: the feed's events after that cursor are gone; the head is 10", "polled <nil>"}
	if got := log.read(); !slices.Equal(got, want) {
		t.Errorf("the hooks ran %q, want %q", got, want)
	}
	if got, want := srv.asked(), []string{askAfter(10), askAfter(10), askAfter(10)}; !slices.Equal(got, want) {
		t.Errorf("the polls asked %q, want %q", got, want)
	}
	if want := []time.Duration{time.Millisecond}; !slices.Equal(*pauses, want) {
		t.Errorf("the pauses were %v, want %v", *pauses, want)
	}
}

// A 410 whose head is below the cursor sent is the service's database
// restored from a backup behind it: Gone hears restored, then the head is
// saved and read on from.
func TestFeedLoopReportsARestore(t *testing.T) {
	srv := feedScript(t, gone(70))
	var log loopLog
	runUntil(t, testLoop(srv, 90, &log), func() bool { return len(srv.asked()) == 2 })
	if got, want := log.read(), []string{"polled <nil>", "gone 70 true", "save 70"}; !slices.Equal(got, want) {
		t.Errorf("the hooks ran %q, want %q", got, want)
	}
	if got, want := srv.asked(), []string{askAfter(90), askAfter(70)}; !slices.Equal(got, want) {
		t.Errorf("the polls asked %q, want %q", got, want)
	}
}

// A failed save of a restore's head is tried again alone, after a pause:
// Gone does not run again, and no poll asks after the old cursor, which a
// restored feed whose head passed it during the pause would answer with the
// events after it, skipping its new events up to it.
func TestFeedLoopSavesARestoresHeadAgainAlone(t *testing.T) {
	srv := feedScript(t, gone(70))
	var log loopLog
	loop := testLoop(srv, 90, &log)
	failSaveOnce(loop)
	pauses := watchPauses(loop)
	runUntil(t, loop, func() bool { return len(srv.asked()) == 2 })
	if got, want := log.read(), []string{"polled <nil>", "gone 70 true", "save 70", "save 70"}; !slices.Equal(got, want) {
		t.Errorf("the hooks ran %q, want %q", got, want)
	}
	if got, want := srv.asked(), []string{askAfter(90), askAfter(70)}; !slices.Equal(got, want) {
		t.Errorf("the polls asked %q, want %q", got, want)
	}
	if want := []time.Duration{time.Millisecond}; !slices.Equal(*pauses, want) {
		t.Errorf("the pauses were %v, want %v", *pauses, want)
	}
}

// FeedLoop runs over any Feeder, not only *Client: here a stub with no HTTP,
// as a cache passes its own lookup, answering two events and then a gone
// cursor, wrapped as such a Feeder may wrap it. Polled hears of each answer
// before it is taken.
func TestFeedLoopRunsOverAnyFeeder(t *testing.T) {
	stub := stubFeeder(stubAnswer{events: []Event{{Seq: 11, Kind: KindKey}, {Seq: 12, Kind: KindKey}}, cursor: 12},
		stubAnswer{err: fmt.Errorf("a cache's lookup: %w", &CursorGoneError{Head: 5})})
	var log loopLog
	runUntil(t, testLoop(stub, 10, &log), func() bool { return len(stub.saw()) == 3 })
	want := []string{"polled <nil>", "apply 11", "apply 12", "save 12", "polled <nil>", "gone 5 true", "save 5"}
	if got := log.read(); !slices.Equal(got, want) {
		t.Errorf("the hooks ran %q, want %q", got, want)
	}
	if got, want := stub.saw(), []Cursor{10, 12, 5}; !slices.Equal(got, want) {
		t.Errorf("the stub was asked after %v, want %v", got, want)
	}
}
