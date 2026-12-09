package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// load is a workload's run: its flags beside the target's, the tally, and
// the report lines' writer.
type load struct {
	*target
	workers  *int
	duration *time.Duration
	report   *time.Duration
	attempts *int
	t        *tally
	log      io.Writer
	start    time.Time
	took     time.Duration // how long the workers ran
	last     uint64        // the commits at the last report line
	lastAt   time.Time     // and its time
	checks   uint64        // checks that held
	failed   uint64        // checks that could not read an instance
}

func newLoad(fs *flag.FlagSet) *load {
	l := &load{target: newTarget(fs, true, true), t: newTally(), log: fs.Output()}
	l.workers = fs.Int("workers", 8, "concurrent transactions, spread across the instances")
	l.duration = fs.Duration("duration", time.Minute, "how long the workers run; Ctrl-C stops them sooner")
	l.report = fs.Duration("report", 10*time.Second, "how often a line is printed and the check runs")
	l.attempts = fs.Int("max-attempts", 8, "RunTxn's attempts at a transaction that conflicts")
	return l
}

// valid checks the load's flags.
func (l *load) valid() error {
	if *l.workers < 1 || *l.attempts < 1 || *l.duration <= 0 || *l.report <= 0 {
		return errors.New("-workers and -max-attempts are at least 1, -duration and -report above 0")
	}
	return nil
}

// job is a worker's next transaction: the function RunTxn runs, its reads
// bound by ctx, the call's.
type job func(ctx context.Context, r *rand.Rand) func(*sdk.Txn) error

// checker reads the instances and says what it found; a *violation stops
// the run.
type checker func(ctx context.Context) (string, error)

// drive runs the workers until ctx ends, the duration passes or a check
// fails, with a report line and a check every interval. A transaction in
// flight when the run stops completes, its unknown outcome settled, so the
// final check sees every commit.
func (l *load) drive(ctx context.Context, next job, check checker) {
	ctx, stop := context.WithTimeout(ctx, *l.duration)
	defer stop()
	l.start = time.Now()
	l.lastAt = l.start
	var wg sync.WaitGroup
	for w := range *l.workers {
		c := l.clients[w%len(l.clients)]
		r := rand.New(rand.NewPCG(uint64(l.start.UnixNano()), uint64(w)))
		wg.Go(func() { l.work(ctx, stop, c, r, next) })
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	tick := time.NewTicker(*l.report)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			l.line(check, stop, false)
		case <-done:
			l.took = time.Since(l.start)
			l.line(nil, stop, true)
			return
		}
	}
}

// lineRate is a report line's commits a second: those since the last line
// over its window, or, on the final line, the run's over the run, as the
// window after the last tick can be a moment long.
func lineRate(commits, last uint64, window, run time.Duration, final bool) float64 {
	if final {
		return float64(commits) / run.Seconds()
	}
	return float64(commits-last) / window.Seconds()
}

// work runs a worker's transactions on c until ctx ends; a violation
// stops the run.
func (l *load) work(ctx context.Context, stop func(), c *sdk.Client, r *rand.Rand, next job) {
	for ctx.Err() == nil {
		call, cancel := context.WithTimeout(context.Background(), *l.timeout)
		fn := next(call, r)
		attempts := 0
		start := time.Now()
		_, err := c.RunTxn(call, func(tx *sdk.Txn) error { attempts++; return fn(tx) }, sdk.MaxAttempts(*l.attempts))
		cancel()
		committed, bad := l.t.record(err, attempts, start, *l.timeout, *l.window)
		if bad != nil {
			stop()
			return
		}
		if !committed && !errors.Is(err, errSkip) {
			select { // a refusal or a failing instance: no busy loop
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
}

// line prints the run's counts, this window's rate (the whole run's on the
// final line) and latencies, and, given check, what it found; a violation
// stops the run.
func (l *load) line(check checker, stop func(), final bool) {
	commits, w := l.t.window()
	found := ""
	if check != nil {
		ctx, cancel := context.WithTimeout(context.Background(), *l.timeout)
		s, err := check(ctx)
		cancel()
		var v *violation
		switch {
		case errors.As(err, &v):
			l.t.violate(err)
			found = " | VIOLATION: " + err.Error()
			stop()
		case err != nil:
			l.failed++
			found = " | check failed: " + err.Error()
		default:
			l.checks++
			found = " | " + s
		}
	}
	now := time.Now()
	rate := lineRate(commits, l.last, now.Sub(l.lastAt), now.Sub(l.start), final)
	l.last, l.lastAt = commits, now
	ms := func(q float64) time.Duration { return w.quantile(q).Round(100 * time.Microsecond) }
	fmt.Fprintf(l.log, "%s %v: %d commits (%.1f/s) | %s | p50 %v p95 %v p99 %v%s\n",
		now.UTC().Format(time.TimeOnly), now.Sub(l.start).Round(time.Second), commits, rate, l.t.brief(),
		ms(0.5), ms(0.95), ms(0.99), found)
}
