package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// summary is the JSON a workload prints at its end.
type summary struct {
	Workload    string             `json:"workload"`
	Instances   []string           `json:"instances"`
	Stream      string             `json:"stream"`
	Workers     int                `json:"workers"`
	Seconds     float64            `json:"seconds"`
	Commits     uint64             `json:"commits"`
	PerSecond   float64            `json:"commits_per_second"`
	Reruns      uint64             `json:"reruns"`
	Aborted     map[string]uint64  `json:"aborted"`
	Unknown     unknownCounts      `json:"unknown"`
	Refused     map[string]uint64  `json:"refused"`
	Errors      map[string]uint64  `json:"errors"`
	Skipped     uint64             `json:"skipped"`
	LatencyMs   map[string]float64 `json:"latency_ms"`
	Checks      uint64             `json:"checks"`
	CheckFailed uint64             `json:"checks_failed"`
	Final       any                `json:"final"`
	Violations  []string           `json:"violations"`
	Error       string             `json:"error,omitempty"`
	OK          bool               `json:"ok"`
}

// finish prints the run's summary with the workload's final check, what
// it found and how it ended, and returns the exit status: 1 for a
// violation, or a final check that could not run.
func (l *load) finish(stdout io.Writer, workload string, final any, err error) int {
	var v *violation
	if errors.As(err, &v) {
		l.t.violate(err)
		err = nil
	}
	t := l.t
	t.mu.Lock()
	defer t.mu.Unlock()
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	s := summary{
		Workload: workload, Instances: l.addrs, Stream: fmt.Sprintf("%x", l.s), Workers: *l.workers,
		Seconds: l.took.Seconds(), Commits: t.commits, PerSecond: float64(t.commits) / l.took.Seconds(),
		Reruns: t.reruns, Aborted: t.aborted, Unknown: t.unknown, Refused: t.refused, Errors: t.errors,
		Skipped: t.skipped, Checks: l.checks, CheckFailed: l.failed, Final: final, Violations: t.violations,
		LatencyMs: map[string]float64{"p50": ms(t.run.quantile(0.5)), "p95": ms(t.run.quantile(0.95)),
			"p99": ms(t.run.quantile(0.99)), "max": ms(t.run.max)},
	}
	if s.Violations == nil {
		s.Violations = []string{}
	}
	if err != nil {
		s.Error = err.Error()
	}
	s.OK = len(t.violations) == 0 && err == nil
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(s)
	if !s.OK {
		for _, v := range t.violations {
			fmt.Fprintf(l.log, "VIOLATION: %s\n", v)
		}
		why := fmt.Sprintf("%d violations", len(t.violations))
		if s.Error != "" {
			why += "; " + s.Error
		}
		fmt.Fprintf(l.log, "%s: FAILED: %s\n", l.fs.Name(), why)
		return exitFailed
	}
	return exitOK
}

// syncPoint is the commit every instance syncs to for the final check:
// the layout's last, the highest a fresh read of key on any instance
// reflects, so it holds every commit the run made.
func (l *load) syncPoint(key []byte) (uint64, error) {
	var n uint64
	for i, c := range l.clients {
		ctx, cancel := context.WithTimeout(context.Background(), *l.timeout)
		v, err := c.Get(ctx, l.s, key, sdk.Fresh())
		cancel()
		if err != nil {
			return 0, fmt.Errorf("instance %s: a fresh read: %w", l.addrs[i], err)
		}
		n = max(n, v.At)
	}
	return n, nil
}
