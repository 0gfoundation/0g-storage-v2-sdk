package main

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
)

// counterRun runs counter on i (twice over: two connections) with args
// after -instances and -stream, and returns its exit status, its summary
// and its report lines.
func counterRun(t *testing.T, i *kvexample.Instance, id string, args ...string) (int, counterSummary, string) {
	t.Helper()
	args = append([]string{"counter", "-insecure", "-instances", i.Addr() + "," + i.Addr(), "-stream", id, "-key", "c"}, args...)
	code, out, log := kvload(t, args...)
	var s counterSummary
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("kvload %v: exit %d, no summary: %v\n%s%s", args, code, err, out, log)
	}
	return code, s, log
}

type counterSummary struct {
	summary
	Final counterFinal `json:"final"`
}

// Concurrent increments through two connections: the value every instance
// reads at the end is the commits counted, and a second run counts on from
// it.
func TestCounterEqualsItsCommits(t *testing.T) {
	i := kvexample.Start(t)
	id := stream(t, i, "counter")
	var before uint64
	for run := range 2 {
		code, s, log := counterRun(t, i, id, "-workers", "4", "-duration", "1500ms", "-report", "500ms")
		if code != 0 || !s.OK || s.Commits == 0 {
			t.Fatalf("run %d: exit %d, %+v\n%s", run, code, s, log)
		}
		if f := s.Final; f.Initial != before || f.Value != before+s.Commits || f.Want != f.Value {
			t.Fatalf("run %d: final %+v after %d commits, want %d + %d", run, f, s.Commits, before, s.Commits)
		}
		if !strings.Contains(log, "value ") {
			t.Errorf("run %d: no report line carries the value:\n%s", run, log)
		}
		before = s.Final.Value
	}
}

// A commit whose reply never comes within -timeout is settled with its
// record and counted once; a refused one is counted by its reason and
// never committed. The value still equals the commits.
func TestCounterSettlesUnknownsAndCountsRefusals(t *testing.T) {
	i := kvexample.Start(t)
	id := stream(t, i, "counter")
	i.HangReply()
	code, s, log := counterRun(t, i, id, "-workers", "1", "-duration", "3s", "-timeout", "2s")
	if code != 0 || s.Unknown.Seen != 1 || s.Unknown.Committed != 1 || s.Final.Value != s.Commits {
		t.Fatalf("a hung reply: exit %d, unknown %+v, final %+v after %d commits\n%s", code, s.Unknown, s.Final, s.Commits, log)
	}
	i.FailCommit(codes.FailedPrecondition, layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER)
	code, s, log = counterRun(t, i, id, "-workers", "1", "-duration", "1s")
	if code != 0 || s.Refused["NOT_A_WRITER"] != 1 || s.Final.Value != s.Final.Initial+s.Commits {
		t.Fatalf("a refusal: exit %d, refused %v, final %+v after %d commits\n%s", code, s.Refused, s.Final, s.Commits, log)
	}
}
