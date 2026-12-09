package main

import (
	"errors"
	"maps"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// record sorts what RunTxn returned: a commit and its re-runs, an abort
// after the last attempt by outcome, a refusal by the layout's reason —
// a REFUSED abort's or an upload's status — a failed call by its code, an
// unknown outcome settled (here one with no transaction, unresolved), a
// skip, and a violation, which it returns.
func TestTallyRecordSortsOutcomes(t *testing.T) {
	tl := newTally()
	dropped := &sdk.AbortError{Outcome: kvv1.Outcome_OUTCOME_REFUSED, Refusal: &layoutv1.Refusal{Reason: layoutv1.RefusalReason_REFUSAL_REASON_STREAM_DROPPED}}
	for _, c := range []struct {
		err       error
		attempts  int
		committed bool
	}{
		{nil, 3, true},
		{&sdk.AbortError{Outcome: kvv1.Outcome_OUTCOME_CONFLICT}, 8, false},
		{dropped, 1, false},
		{placement.Refuse(codes.PermissionDenied, layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER, "revoked"), 1, false},
		{status.Error(codes.Unavailable, "down"), 1, false},
		{&sdk.UnknownOutcomeError{Record: 7}, 1, false},
		{errSkip, 1, false},
		{violated("the sum is %d", 9), 1, false},
	} {
		committed, err := tl.record(c.err, c.attempts, time.Now(), time.Second, 0)
		var v *violation
		if committed != c.committed || (err != nil) != errors.As(c.err, &v) {
			t.Errorf("record(%v) = %v, %v; want committed %v, and its error only for a violation", c.err, committed, err, c.committed)
		}
	}
	if tl.commits != 1 || tl.reruns != 2+7 || tl.skipped != 1 || tl.run.n != 1 {
		t.Errorf("commits %d, re-runs %d, skipped %d, latencies %d; want 1, 9, 1, 1", tl.commits, tl.reruns, tl.skipped, tl.run.n)
	}
	for name, c := range map[string]struct{ got, want map[string]uint64 }{
		"aborted": {tl.aborted, map[string]uint64{"CONFLICT": 1}},
		"refused": {tl.refused, map[string]uint64{"STREAM_DROPPED": 1, "NOT_A_WRITER": 1}},
		"errors":  {tl.errors, map[string]uint64{"Unavailable": 1}},
	} {
		if !maps.Equal(c.got, c.want) {
			t.Errorf("%s = %v, want %v", name, c.got, c.want)
		}
	}
	if tl.unknown != (unknownCounts{Seen: 1, Unresolved: 1}) {
		t.Errorf("unknown = %+v, want one seen, unresolved", tl.unknown)
	}
	if len(tl.violations) != 1 || tl.violations[0] != "the sum is 9" {
		t.Errorf("violations = %q", tl.violations)
	}
	if n, w := tl.window(); n != 1 || w.n != 1 {
		t.Errorf("window = %d commits, %d latencies; want 1, 1", n, w.n)
	}
	if _, w := tl.window(); w.n != 0 {
		t.Errorf("a second window holds %d latencies, want none", w.n)
	}
}
