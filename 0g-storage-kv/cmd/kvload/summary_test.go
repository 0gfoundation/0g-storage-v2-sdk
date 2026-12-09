package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
)

// finish prints the summary as JSON — the tally's counts and the final
// check's finding — and exits 0 only with no violation and no error.
func TestFinishPrintsTheSummary(t *testing.T) {
	i := kvexample.Start(t)
	l, _ := newTestLoad(t, i, "-workers", "2", "-duration", "300ms")
	l.drive(context.Background(), blind(l), nil)
	summarize := func(final any, err error) (int, summary) {
		var out bytes.Buffer
		code := l.finish(&out, "blind", final, err)
		var s summary
		if err := json.Unmarshal(out.Bytes(), &s); err != nil {
			t.Fatalf("the summary is not JSON: %v\n%s", err, &out)
		}
		return code, s
	}
	code, s := summarize(map[string]int{"keys": 10}, nil)
	if code != 0 || !s.OK || s.Workload != "blind" || len(s.Instances) != 2 || s.Commits != l.t.commits || s.Commits == 0 {
		t.Fatalf("exit %d, %+v; want ok, both instances and the %d commits", code, s, l.t.commits)
	}
	if s.Final.(map[string]any)["keys"] != 10.0 || s.Violations == nil || s.LatencyMs["p99"] <= 0 {
		t.Errorf("final %v, violations %v, latency %v", s.Final, s.Violations, s.LatencyMs)
	}
	if code, s = summarize(nil, errors.New("unreachable")); code != 1 || s.OK || s.Error != "unreachable" {
		t.Errorf("a final check that could not run: exit %d, %+v", code, s)
	}
	if code, s = summarize(nil, violated("off by one")); code != 1 || s.OK || !slices.Equal(s.Violations, []string{"off by one"}) {
		t.Errorf("a violation: exit %d, %+v", code, s)
	}
}

// syncPoint is the layout's last commit, which every commit of the run
// precedes.
func TestSyncPointIsTheLayoutsLast(t *testing.T) {
	i := kvexample.Start(t)
	l, _ := newTestLoad(t, i, "-workers", "2", "-duration", "300ms")
	l.drive(context.Background(), blind(l), nil)
	n, err := l.syncPoint([]byte("k0"))
	b, berr := kvinstancev1.NewInstanceClient(i.Conn()).Begin(context.Background(), &kvinstancev1.BeginRequest{Fresh: true})
	if err != nil || berr != nil || n != b.GetSnapshot() || n < l.t.commits {
		t.Fatalf("syncPoint = %d, %v; the layout's last %d (%v), after %d commits", n, err, b.GetSnapshot(), berr, l.t.commits)
	}
}
