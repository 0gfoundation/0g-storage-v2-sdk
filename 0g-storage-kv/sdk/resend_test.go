package sdk_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvrecord"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

const (
	conflict  = kvinstancev1.OutcomeKind_OUTCOME_KIND_CONFLICT
	committed = kvinstancev1.OutcomeKind_OUTCOME_KIND_COMMITTED
	none      = kvinstancev1.OutcomeKind_OUTCOME_KIND_NONE
)

// Script is a node's answers to a write's records, by the order of its
// Write calls.
type Script struct {
	Positions []uint64                   // Write i uploads at Positions[i]; 0: a pre-check CONFLICT
	Applied   []uint64                   // a Get answers k = "v" at Applied[i] while Write i is next
	Outcomes  []kvinstancev1.OutcomeKind // the outcome at Positions[i]
	Reason    kvinstancev1.Reason        // every denied or invalid outcome's
	Streams   []stream                   // Stream call j answers Streams[j]
	Status    []error                    // Status call j fails with Status[j]; nil (or none listed): it answers
}

// stream is a Stream answer, or err.
type stream struct {
	exists           bool
	created, applied uint64
	err              error
}

// at is xs[i], or xs' last element past its end.
func at[T any](xs []T, i int) T { return xs[min(i, len(xs)-1)] }

// scripted is a node answering sc.
func scripted(t *testing.T, sc Script) *fakenode.Node {
	t.Helper()
	n := &fakenode.Node{}
	n.Write = func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error) {
		p := at(sc.Positions, len(n.Calls("Write"))-1)
		if p == 0 {
			return &kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_CONFLICT}, nil
		}
		return &kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_UPLOADED, Position: p}, nil
	}
	n.Get = func(*kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error) {
		a := at(sc.Applied, len(n.Calls("Write")))
		return []*kvinstancev1.GetPart{{Found: true, Version: 1, Applied: a, Size: 1, Data: []byte("v")}}, nil
	}
	n.Outcome = func(q *kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
		for i, p := range sc.Positions {
			if p == q.GetPosition() {
				return &kvinstancev1.OutcomeReply{Kind: at(sc.Outcomes, i), Reason: sc.Reason, Applied: p + 20}, nil
			}
		}
		t.Errorf("outcome asked at %d", q.GetPosition())
		return nil, errors.New("no such record")
	}
	n.Stream = func(*kvinstancev1.StreamRequest) (*kvinstancev1.StreamReply, error) {
		a := at(sc.Streams, len(n.Calls("Stream"))-1)
		if a.err != nil {
			return nil, a.err
		}
		return &kvinstancev1.StreamReply{Exists: a.exists, CreatedAt: a.created, Applied: a.applied}, nil
	}
	n.Status = func(*kvinstancev1.StatusRequest) (*kvinstancev1.StatusReply, error) {
		if len(sc.Status) > 0 {
			if err := at(sc.Status, len(n.Calls("Status"))-1); err != nil {
				return nil, err
			}
		}
		return &kvinstancev1.StatusReply{Applied: 120}, nil
	}
	return n
}

// parseAll is each record parsed.
func parseAll(t *testing.T, records [][]byte) []kvrecord.Record {
	t.Helper()
	out := make([]kvrecord.Record, len(records))
	for i, b := range records {
		r, err := kvrecord.Parse(b)
		must(t, err)
		out[i] = r
	}
	return out
}

// appendX reads k and writes it back with an x appended: a transaction
// that conflicts with any concurrent write of k.
func appendX(calls *int) func(tx *sdk.Txn) error {
	return func(tx *sdk.Txn) error {
		*calls++
		v, err := tx.Get([]byte("k"))
		if err != nil {
			return err
		}
		tx.Put([]byte("k"), append(v.Value, 'x'))
		return nil
	}
}

// GO-19: a conflict re-runs fn from new reads; the new record carries the
// new snapshot.
func TestConflictReRunsFromNewReads(t *testing.T) {
	n := scripted(t, Script{Positions: []uint64{100, 130, 160}, Applied: []uint64{90, 120, 150},
		Outcomes: []kvinstancev1.OutcomeKind{conflict, conflict, committed}})
	calls := 0
	r, err := dial(t, n).Run(ctx, s, appendX(&calls))
	recs := parseAll(t, n.Records())
	if err != nil || r.Position != 160 || r.Outcome.Kind != sdk.KindCommitted || calls != 3 || len(recs) != 3 ||
		recs[0].Snapshot != 90 || recs[1].Snapshot != 120 || recs[2].Snapshot != 150 {
		t.Fatalf("%+v %v calls %d records %d", r, err, calls, len(recs))
	}
}

// GO-20: conflict re-runs, hole re-sends and pre-check conflicts share one
// budget: at most 1 + MaxResends records. A spent budget is refused with the
// last record's kind, at its position.
func TestResendBudget(t *testing.T) {
	spent := func(t *testing.T, maxResends int, records int) {
		n := scripted(t, Script{Positions: []uint64{100, 110, 120, 130, 140}, Applied: []uint64{90},
			Outcomes: []kvinstancev1.OutcomeKind{conflict}})
		c := dialWith(t, n, sdk.Options{Insecure: true, OutcomePoll: 10 * time.Millisecond, MaxResends: maxResends})
		calls := 0
		r, err := c.Run(ctx, s, appendX(&calls))
		var ref *sdk.Refused
		last := 100 + 10*uint64(records-1)
		if !errors.As(err, &ref) || *ref != (sdk.Refused{Kind: sdk.KindConflict}) || r.Position != last ||
			r.Outcome.Kind != sdk.KindConflict || len(n.Records()) != records || calls != records {
			t.Fatalf("%+v %v: %d records, %d calls", r, err, len(n.Records()), calls)
		}
	}
	t.Run("MaxResends 3", func(t *testing.T) { spent(t, 3, 4) })
	t.Run("MaxResends 1", func(t *testing.T) { spent(t, 1, 2) })
	// A budget that holes do not spend would re-send forever: bounded ends
	// it with a failure instead of a hung test.
	hole := []stream{{exists: true, created: 50, applied: 1000}}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	t.Run("holes spend it", func(t *testing.T) {
		n := scripted(t, Script{Positions: []uint64{100, 130, 160, 190, 220}, Outcomes: []kvinstancev1.OutcomeKind{none}, Streams: hole})
		r, err := dial(t, n).Put(bounded, s, []byte("k"), []byte("v"))
		var ref *sdk.Refused
		if !errors.As(err, &ref) || *ref != (sdk.Refused{Kind: sdk.KindNone}) || r.Position != 190 || len(n.Records()) != 4 {
			t.Fatalf("%+v %v: %d records", r, err, len(n.Records()))
		}
	})
	t.Run("a conflict and holes share it", func(t *testing.T) {
		n := scripted(t, Script{Positions: []uint64{100, 130, 160, 190, 220}, Applied: []uint64{90},
			Outcomes: []kvinstancev1.OutcomeKind{conflict, none}, Streams: hole})
		calls := 0
		r, err := dial(t, n).Run(bounded, s, appendX(&calls))
		var ref *sdk.Refused
		if !errors.As(err, &ref) || *ref != (sdk.Refused{Kind: sdk.KindNone}) || r.Position != 190 || len(n.Records()) != 4 || calls != 2 {
			t.Fatalf("%+v %v: %d records, %d calls", r, err, len(n.Records()), calls)
		}
	})
	t.Run("pre-check conflicts count", func(t *testing.T) {
		n := scripted(t, Script{Positions: []uint64{0, 0, 100}, Applied: []uint64{90},
			Outcomes: []kvinstancev1.OutcomeKind{0, 0, committed}})
		calls := 0
		r, err := dial(t, n).Run(ctx, s, appendX(&calls))
		if err != nil || r.Position != 100 || r.Outcome.Kind != sdk.KindCommitted || len(n.Calls("Write")) != 3 ||
			len(n.Calls("Outcome")) != 1 || calls != 3 {
			t.Fatalf("%+v %v: %d writes, %d calls", r, err, len(n.Calls("Write")), calls)
		}
	})
	t.Run("pre-check conflicts spend it", func(t *testing.T) {
		n := scripted(t, Script{Positions: []uint64{0}, Applied: []uint64{90}})
		calls := 0
		r, err := dial(t, n).Run(ctx, s, appendX(&calls))
		var ref *sdk.Refused
		if !errors.As(err, &ref) || ref.Kind != sdk.KindConflict || r != (sdk.Result{}) || len(n.Calls("Write")) != 4 {
			t.Fatalf("%+v %v: %d writes", r, err, len(n.Calls("Write")))
		}
	})
}

// put is the write every none case sends: a blind put of k.
func put(t *testing.T, n *fakenode.Node) (sdk.Result, error) {
	return dial(t, n).Put(ctx, s, []byte("k"), []byte("v"))
}

// sameBody fails t unless a and b differ in their nonce alone.
func sameBody(t *testing.T, a, b kvrecord.Record) {
	t.Helper()
	if a.Nonce == b.Nonce {
		t.Fatal("a re-send kept the nonce")
	}
	b.Nonce = a.Nonce
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("a re-send changed the body: %+v, %+v", a, b)
	}
}

// GO-21: a none the node's Stream shows, above the record, to be a hole
// (the stream existing, created below it) is re-sent with a new nonce.
func TestNoneResendsAHole(t *testing.T) {
	n := scripted(t, Script{Positions: []uint64{100, 130}, Outcomes: []kvinstancev1.OutcomeKind{none, committed},
		Streams: []stream{{exists: true, created: 50, applied: 120}}})
	r, err := put(t, n)
	recs := parseAll(t, n.Records())
	if err != nil || r.Position != 130 || r.Outcome.Kind != sdk.KindCommitted || len(recs) != 2 || len(n.Calls("Stream")) != 1 {
		t.Fatalf("%+v %v: %d records, %d Stream calls", r, err, len(recs), len(n.Calls("Stream")))
	}
	sameBody(t, recs[0], recs[1])
}

// GO-22: every other none, and a denied or invalid outcome, is reported,
// never re-sent.
func TestNoneIsReportedUnlessAHole(t *testing.T) {
	for name, c := range map[string]struct {
		sc      Script
		want    sdk.Refused
		streams int
	}{
		"stream missing":       {Script{Streams: []stream{{applied: 120}}}, sdk.Refused{Kind: sdk.KindNone}, 1},
		"stream created above": {Script{Streams: []stream{{exists: true, created: 150, applied: 160}}}, sdk.Refused{Kind: sdk.KindNone}, 1},
		"denied":               {Script{Outcomes: []kvinstancev1.OutcomeKind{kvinstancev1.OutcomeKind_OUTCOME_KIND_DENIED}, Reason: kvinstancev1.Reason_REASON_NO_WRITE}, sdk.Refused{Kind: sdk.KindDenied, Reason: sdk.ReasonNoWrite}, 0},
		"invalid":              {Script{Outcomes: []kvinstancev1.OutcomeKind{kvinstancev1.OutcomeKind_OUTCOME_KIND_INVALID}, Reason: kvinstancev1.Reason_REASON_FORMAT}, sdk.Refused{Kind: sdk.KindInvalid, Reason: sdk.ReasonFormat}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			c.sc.Positions = []uint64{100, 130}
			if c.sc.Outcomes == nil {
				c.sc.Outcomes = []kvinstancev1.OutcomeKind{none}
			}
			n := scripted(t, c.sc)
			r, err := put(t, n)
			var ref *sdk.Refused
			if !errors.As(err, &ref) || *ref != c.want || r.Position != 100 || r.Outcome.Kind != c.want.Kind ||
				len(n.Records()) != 1 || len(n.Calls("Stream")) != c.streams {
				t.Fatalf("%+v %v: %d records, %d Stream calls", r, err, len(n.Records()), len(n.Calls("Stream")))
			}
		})
	}
}

// GO-23: a Stream answer at applied ≤ the record's position decides
// nothing, since a lagging node shows a dropped stream existing: the SDK
// asks the outcome again after OutcomePoll, spending no budget. So does a
// halted or unserved owner on Stream (GO-43); any other Stream error keeps
// the position, pending.
func TestNoneAtALaggingNodeDecidesNothing(t *testing.T) {
	hole := stream{exists: true, created: 50, applied: 120}
	for name, first := range map[string]stream{
		"lagging":  {exists: true, created: 50, applied: 100},
		"halted":   {err: status.Error(codes.FailedPrecondition, "owner halted")},
		"unserved": {err: status.Error(codes.Unavailable, "owner unserved")},
	} {
		t.Run(name, func(t *testing.T) {
			n := scripted(t, Script{Positions: []uint64{100, 130}, Outcomes: []kvinstancev1.OutcomeKind{none, committed},
				Streams: []stream{first, hole}})
			r, err := put(t, n)
			var asked []uint64
			for _, q := range n.Calls("Outcome") {
				asked = append(asked, q.(*kvinstancev1.OutcomeRequest).GetPosition())
			}
			if err != nil || r.Position != 130 || len(n.Records()) != 2 || len(n.Calls("Stream")) != 2 ||
				!reflect.DeepEqual(asked, []uint64{100, 100, 130}) {
				t.Fatalf("%+v %v: %d records, %d Stream calls, outcomes at %v", r, err, len(n.Records()), len(n.Calls("Stream")), asked)
			}
		})
	}
	t.Run("any other Stream error", func(t *testing.T) {
		n := scripted(t, Script{Positions: []uint64{100}, Outcomes: []kvinstancev1.OutcomeKind{none},
			Streams: []stream{{err: status.Error(codes.PermissionDenied, "no such key")}}})
		r, err := put(t, n)
		if status.Code(err) != codes.PermissionDenied || r != (sdk.Result{Position: 100, Outcome: sdk.Outcome{Kind: sdk.KindPending}}) ||
			len(n.Records()) != 1 || len(n.Calls("Stream")) != 1 {
			t.Fatalf("%+v %v", r, err)
		}
	})
}

// GO-24: a DROP reading none has committed when Stream, above it, shows
// the stream created again above it, or missing while the owner's Status
// answers the caller: a caller Status refuses (an upload-only key, a
// stranger) sees every stream missing, so its DROP is a refused none, never
// re-sent. A halted, unserved or busy owner asks Status again; any other
// Status error keeps the position, pending. A hole (the DROP's upload
// released) re-sends it with a new nonce.
func TestDropNoneCommittedOrResent(t *testing.T) {
	denied := status.Error(codes.PermissionDenied, "not the owner")
	for name, c := range map[string]struct {
		streams  []stream
		status   []error
		want     sdk.Result
		err      error
		records  int
		statuses int
	}{
		"stream missing, Status answering": {[]stream{{applied: 120}}, nil, sdk.Result{Position: 100, Outcome: sdk.Outcome{Kind: sdk.KindCommitted, Applied: 120}}, nil, 1, 1},
		"stream missing, Status refused":   {[]stream{{applied: 120}}, []error{denied}, sdk.Result{Position: 100, Outcome: sdk.Outcome{Kind: sdk.KindNone, Applied: 120}}, &sdk.Refused{Kind: sdk.KindNone}, 1, 1},
		"stream missing, Status waits": {[]stream{{applied: 120}}, []error{status.Error(codes.FailedPrecondition, "owner halted"),
			status.Error(codes.Unavailable, "owner unserved"), status.Error(codes.ResourceExhausted, "busy"), nil},
			sdk.Result{Position: 100, Outcome: sdk.Outcome{Kind: sdk.KindCommitted, Applied: 120}}, nil, 1, 4},
		"stream missing, Status failing": {[]stream{{applied: 120}}, []error{status.Error(codes.Internal, "boom")},
			sdk.Result{Position: 100, Outcome: sdk.Outcome{Kind: sdk.KindPending}}, status.Error(codes.Internal, "boom"), 1, 1},
		"stream created above": {[]stream{{exists: true, created: 150, applied: 160}}, []error{denied}, sdk.Result{Position: 100, Outcome: sdk.Outcome{Kind: sdk.KindCommitted, Applied: 160}}, nil, 1, 0},
		"hole":                 {[]stream{{exists: true, created: 50, applied: 120}, {applied: 140}}, nil, sdk.Result{Position: 130, Outcome: sdk.Outcome{Kind: sdk.KindCommitted, Applied: 140}}, nil, 2, 1},
	} {
		t.Run(name, func(t *testing.T) {
			n := scripted(t, Script{Positions: []uint64{100, 130}, Outcomes: []kvinstancev1.OutcomeKind{none}, Streams: c.streams, Status: c.status})
			r, err := dial(t, n).Drop(ctx, s)
			recs := parseAll(t, n.Records())
			var ref *sdk.Refused
			switch want := c.err.(type) {
			case nil:
				if err != nil {
					t.Fatalf("%v", err)
				}
			case *sdk.Refused:
				if !errors.As(err, &ref) || *ref != *want {
					t.Fatalf("%v, want %v", err, want)
				}
			default:
				if status.Code(err) != status.Code(want) {
					t.Fatalf("%v, want %v", err, want)
				}
			}
			if r != c.want || len(recs) != c.records || len(n.Calls("Status")) != c.statuses {
				t.Fatalf("%+v: %d records, %d Status calls", r, len(recs), len(n.Calls("Status")))
			}
			for _, rec := range recs {
				if len(rec.Ops) != 1 || rec.Ops[0].Code != kvlimits.OpDrop {
					t.Fatalf("not a DROP: %+v", rec)
				}
			}
			if c.records == 2 {
				sameBody(t, recs[0], recs[1])
			}
		})
	}
}

// GO-44: a Run that writes nothing sends nothing and answers Result{};
// an fn error is returned, with nothing sent.
func TestRunThatWritesNothingSendsNothing(t *testing.T) {
	boom := errors.New("boom")
	for name, c := range map[string]struct {
		fn   func(tx *sdk.Txn) error
		want error
	}{
		"reads only": {func(tx *sdk.Txn) error { _, err := tx.Get([]byte("k")); return err }, nil},
		"inserts only a missing key": {func(tx *sdk.Txn) error {
			v, err := tx.Get([]byte("k"))
			if err == nil && !v.Found {
				tx.Put([]byte("k"), []byte("new"))
			}
			return err
		}, nil},
		"fn fails": {func(tx *sdk.Txn) error { tx.Put([]byte("k"), []byte("v")); return boom }, boom},
	} {
		t.Run(name, func(t *testing.T) {
			n := scripted(t, Script{Positions: []uint64{100}, Applied: []uint64{90}, Outcomes: []kvinstancev1.OutcomeKind{committed}})
			r, err := dial(t, n).Run(ctx, s, c.fn)
			if err != c.want || r != (sdk.Result{}) || len(n.Calls("Write")) != 0 {
				t.Fatalf("%+v %v: %d writes", r, err, len(n.Calls("Write")))
			}
		})
	}
}
