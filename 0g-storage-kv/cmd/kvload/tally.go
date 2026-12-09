package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// errSkip is a transaction a worker had nothing to do in (a transfer
// between two empty accounts): no commit, no error.
var errSkip = errors.New("kvload: nothing to do")

// violation is a check that did not hold: the run stops and exits 1.
type violation struct{ msg string }

func (v *violation) Error() string { return v.msg }

func violated(format string, a ...any) error { return &violation{fmt.Sprintf(format, a...)} }

// unknownCounts is what became of the unknown outcomes: each settled as a
// commit or an abort, or still unknown once the resolve window passed.
type unknownCounts struct {
	Seen       uint64 `json:"seen"`
	Committed  uint64 `json:"committed"`
	Aborted    uint64 `json:"aborted"`
	Unresolved uint64 `json:"unresolved"`
}

// tally counts a run's outcomes; its methods are safe for the workers and
// the reporter at once.
type tally struct {
	mu         sync.Mutex
	commits    uint64
	reruns     uint64 // RunTxn's re-runs after CONFLICT, SNAPSHOT_TOO_OLD or NEW_SEQUENCER
	skipped    uint64
	aborted    map[string]uint64 // outcome: still aborting after the last attempt
	unknown    unknownCounts
	refused    map[string]uint64 // the layout's reason
	errors     map[string]uint64 // the call's gRPC code
	run, win   hist              // committed transactions' latency: the run's and this window's
	violations []string
}

func newTally() *tally {
	return &tally{aborted: map[string]uint64{}, refused: map[string]uint64{}, errors: map[string]uint64{}}
}

// record counts what RunTxn returned after attempts runs of its function,
// started at start. An unknown outcome is settled first, with timeout on
// each call and window in all: never re-run. It returns whether the
// transaction committed and, for a violation, its error.
func (t *tally) record(err error, attempts int, start time.Time, timeout, window time.Duration) (bool, error) {
	var unknown *sdk.UnknownOutcomeError
	settled := false
	if errors.As(err, &unknown) {
		_, err = settle(unknown, timeout, window)
		settled = true
	}
	took := time.Since(start)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reruns += uint64(max(attempts-1, 0))
	if settled {
		t.unknown.Seen++
	}
	var abort *sdk.AbortError
	var v *violation
	refusal, refused := sdk.RefusalOf(err)
	switch {
	case err == nil:
		t.commits++
		t.run.add(took)
		t.win.add(took)
		if settled {
			t.unknown.Committed++
		}
		return true, nil
	case errors.As(err, &v):
		t.violations = append(t.violations, v.msg)
		return false, err
	case errors.Is(err, errSkip):
		t.skipped++
		return false, nil
	case settled && (refused || errors.As(err, &abort)):
		t.unknown.Aborted++
	case settled:
		t.unknown.Unresolved++
		return false, nil
	}
	switch {
	case refused:
		t.refused[strings.TrimPrefix(refusal.GetReason().String(), "REFUSAL_REASON_")]++
	case errors.As(err, &abort):
		t.aborted[strings.TrimPrefix(abort.Outcome.String(), "OUTCOME_")]++
	default:
		t.errors[status.Code(err).String()]++
	}
	return false, nil
}

// brief is the run's counts but its commits, for a report line.
func (t *tally) brief() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return fmt.Sprintf("%d re-runs, %d aborted, %d unknown (%d unresolved), %d refused, %d errors",
		t.reruns, sum(t.aborted), t.unknown.Seen, t.unknown.Unresolved, sum(t.refused), sum(t.errors))
}

func sum(m map[string]uint64) (n uint64) {
	for _, v := range m {
		n += v
	}
	return n
}

// violate records a violation a check found, once: the final check may
// find what a report line's did.
func (t *tally) violate(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !slices.Contains(t.violations, err.Error()) {
		t.violations = append(t.violations, err.Error())
	}
}

// window is the commits so far and this window's latencies, which it
// starts afresh.
func (t *tally) window() (uint64, hist) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.win
	t.win = hist{}
	return t.commits, w
}
