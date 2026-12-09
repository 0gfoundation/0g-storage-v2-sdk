package accountfake

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// routeRow is what the controls ask of a route's calls, and what the route
// has taken: the next fails calls answered status with code, unhandled
// (Fail); the next loses handled, then answered 500 internal
// (LoseAnswers); how long each call waits first (Delay); and its calls
// (Calls).
type routeRow struct {
	status       int
	code         string
	fails, loses int
	delay        time.Duration
	calls        int
}

// Fail has the next times calls to route, its method and pattern as the
// route table registers it ("POST /v1/usage", "GET /v1/keys/{address}"),
// answer status with the service's error body of code, unhandled: what
// they ask is not done. A later Fail of route replaces it, so times 0
// clears it. A route the fake does not serve, times below 0, or, for times
// above 0, a status that is no error's (400 to 599) or no code panics: a
// test's mistake.
func (f *Fake) Fail(route string, status int, code string, times int) {
	if times < 0 || times > 0 && (status < 400 || status > 599 || code == "") {
		panic(fmt.Sprintf("accountfake: %d calls failed with %d %q", times, status, code))
	}
	f.changeRoute(route, func(r *routeRow) { r.status, r.code, r.fails = status, code, times })
}

// LoseAnswers has the next times calls to route, as Fail names it, handled,
// then answered 500 internal, as answers lost on their way back: what they
// ask is done. A call a pending failure answers is not one of them. A
// later LoseAnswers of route replaces it, so times 0 clears it. A route
// the fake does not serve, or times below 0, panics: a test's mistake.
func (f *Fake) LoseAnswers(route string, times int) {
	if times < 0 {
		panic(fmt.Sprintf("accountfake: %d answers lost", times))
	}
	f.changeRoute(route, func(r *routeRow) { r.loses = times })
}

// Delay has each call to route, as Fail names it, wait d before it is
// failed or handled, or until its request ends, as when its caller gives
// up: it then goes on at once, so what a call delayed past its caller's
// timeout asks is still done, unless a failure answers it. A later Delay of
// route replaces it, so 0 clears it. A route the fake does not serve, or d
// below 0, panics: a test's mistake.
func (f *Fake) Delay(route string, d time.Duration) {
	if d < 0 {
		panic(fmt.Sprintf("accountfake: a delay of %v", d))
	}
	f.changeRoute(route, func(r *routeRow) { r.delay = d })
}

// Calls is how many calls route, as Fail names it, has taken since New:
// each call authentication, where the route has it, let through, however
// it was answered, failed or lost too. Neither it nor the faults asked are
// the database's, so a Restore leaves them. A route the fake does not serve
// panics: a test's mistake.
func (f *Fake) Calls(route string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return mustRow(f.routes, "route", route).calls
}

// withFaults is serve, the handler of route as the route table registers
// it, behind the faults the controls ask of route, which they know from
// then on, in this order: each call it takes is one of route's Calls, and
// waits its Delay, ended early by the request's context; then a pending
// failure answers it unhandled, or else serve handles it, its answer
// replaced by 500 internal while a lost answer is pending. It runs behind
// authenticate on a product route, so a call refused there is none of
// route's, and it hands serve the request authenticate built, carrying the
// signer; a sign-in route has no authenticate.
func (f *Fake) withFaults(route string, serve http.Handler) http.Handler {
	f.mu.Lock()
	f.routes[route] = routeRow{}
	f.mu.Unlock()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var delay time.Duration
		f.changeRoute(route, func(rr *routeRow) { rr.calls, delay = rr.calls+1, rr.delay })
		pause(r.Context(), delay)
		switch status, code, lost := f.take(route); {
		case status != 0:
			writeError(w, status, code, "a failure on demand")
		case lost:
			serve.ServeHTTP(discarded{http.Header{}}, r)
			writeError(w, http.StatusInternalServerError, "internal", "the answer was lost")
		default:
			serve.ServeHTTP(w, r)
		}
	})
}

// take takes the fault a call to route meets once it has waited: a pending
// failure, its status and code; else a pending lost answer, lost; with
// none, status 0 and not lost.
func (f *Fake) take(route string) (status int, code string, lost bool) {
	f.changeRoute(route, func(r *routeRow) {
		switch {
		case r.fails > 0:
			r.fails--
			status, code = r.status, r.code
		case r.loses > 0:
			r.loses--
			lost = true
		}
	})
	return status, code, lost
}

// changeRoute changes route's row by change, under the mutex. A route the
// fake does not serve panics, changing nothing: a test's mistake.
func (f *Fake) changeRoute(route string, change func(*routeRow)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := mustRow(f.routes, "route", route)
	change(&r)
	f.routes[route] = r
}

// pause waits d, or until ctx ends, whichever comes first.
func pause(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// discarded is where a lost answer goes: a ResponseWriter keeping nothing
// written to it.
type discarded struct{ header http.Header }

func (d discarded) Header() http.Header         { return d.header }
func (d discarded) Write(b []byte) (int, error) { return len(b), nil }
func (d discarded) WriteHeader(int)             {}
