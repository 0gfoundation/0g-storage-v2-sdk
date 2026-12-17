package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// newTestLoad is a load parsed from args after -instances (i's address,
// twice: two connections) and -stream (a stream the operator writes); its
// report lines go to the returned buffer.
func newTestLoad(t *testing.T, i *kvexample.Instance, args ...string) (*load, *bytes.Buffer) {
	t.Helper()
	var log bytes.Buffer
	fs := flag.NewFlagSet("kvload test", flag.ContinueOnError)
	fs.SetOutput(&log)
	l := newLoad(fs)
	args = append([]string{"-insecure", "-instances", i.Addr() + "," + i.Addr(), "-stream", stream(t, i, t.Name())}, args...)
	done, code := l.target.parse(args, l.valid)
	if code != exitOK {
		t.Fatalf("parse %v: exit %d\n%s", args, code, &log)
	}
	t.Cleanup(done)
	return l, &log
}

// blind is a job of blind puts, which never conflict.
func blind(l *load) job {
	return func(_ context.Context, r *rand.Rand) func(*sdk.Txn) error {
		return func(tx *sdk.Txn) error { return tx.Put(l.s, []byte(fmt.Sprintf("k%d", r.IntN(10))), []byte("v")) }
	}
}

// The workers run for the duration across both connections, a line every
// report interval carrying the check's finding, and the last line once
// they stopped.
func TestDriveRunsWorkersAndReports(t *testing.T) {
	i := kvexample.Start(t)
	l, log := newTestLoad(t, i, "-workers", "3", "-duration", "1200ms", "-report", "300ms")
	start := time.Now()
	l.drive(context.Background(), blind(l), func(context.Context) (string, error) { return "all fine", nil })
	if took := time.Since(start); took < time.Second || took > 5*time.Second {
		t.Errorf("the run took %v, want about its 1.2s", took)
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if l.t.commits == 0 || len(lines) < 3 || l.checks < 2 || !strings.Contains(lines[0], "all fine") {
		t.Fatalf("%d commits, %d checks; the lines:\n%s", l.t.commits, l.checks, log)
	}
	if !strings.Contains(lines[len(lines)-1], fmt.Sprintf("%d commits", l.t.commits)) {
		t.Errorf("the last line does not count every commit, %d:\n%s", l.t.commits, log)
	}
	if b := l.t.brief(); b != "0 re-runs, 0 aborted, 0 unknown (0 unresolved), 0 refused, 0 errors" {
		t.Errorf("blind puts: %s", b)
	}
}

// A violation a check finds stops the run long before its duration, and
// is recorded.
func TestDriveStopsOnAViolation(t *testing.T) {
	i := kvexample.Start(t)
	l, log := newTestLoad(t, i, "-workers", "2", "-duration", "1m", "-report", "200ms")
	start := time.Now()
	l.drive(context.Background(), blind(l), func(context.Context) (string, error) { return "", violated("the sum is off") })
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the run went on %v after a violation", took)
	}
	if len(l.t.violations) != 1 || !strings.Contains(log.String(), "VIOLATION: the sum is off") {
		t.Fatalf("violations %q; the lines:\n%s", l.t.violations, log)
	}
}

// A cancelled context — Ctrl-C — stops the run.
func TestDriveStopsWhenCancelled(t *testing.T) {
	i := kvexample.Start(t)
	l, _ := newTestLoad(t, i, "-workers", "2", "-duration", "1m", "-report", "200ms")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	l.drive(ctx, blind(l), nil)
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the run went on %v after its context ended", took)
	}
}

// The final line reports the run's average: its window, after the last
// tick, can be a moment long, and the commits finished in it over that
// moment read as hundreds of thousands a second.
func TestTheFinalLineReportsTheRunsRate(t *testing.T) {
	if got := lineRate(1000, 984, 40*time.Microsecond, 50*time.Second, true); got != 20 {
		t.Fatalf("final rate = %v, want 20 (1000 commits over 50 s)", got)
	}
	if got := lineRate(1000, 400, 30*time.Second, 50*time.Second, false); got != 20 {
		t.Fatalf("window rate = %v, want 20 (600 commits over 30 s)", got)
	}
}
