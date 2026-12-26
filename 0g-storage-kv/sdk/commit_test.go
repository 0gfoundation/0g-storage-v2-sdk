package sdk_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// noGuess fails t when n was asked anything a wait must never ask: Stream,
// Deletable or Forget, or when more than one record went out.
func noGuess(t *testing.T, n *fakenode.Node) {
	t.Helper()
	for _, m := range []string{"Stream", "Deletable", "Forget"} {
		if got := len(n.Calls(m)); got != 0 {
			t.Fatalf("%d %s calls", got, m)
		}
	}
	if got := len(n.Records()); got != 1 {
		t.Fatalf("%d records, want 1", got)
	}
}

// GO-18: the wait asks at once, then every OutcomePoll, and ends only when
// the node answers a kind other than pending, or when ctx ends. An
// unfollowed answer is no fate: the record may still commit (after the
// operator's Unfollow and Follow, or at a node that follows the owner), so
// the write keeps its position, pending, with ErrUnfollowed, which names
// both causes: no follow, or no grant of the node's account.
func TestWaitEndsOnlyByAnAnswerOrTheContext(t *testing.T) {
	t.Run("pending three times, then committed", func(t *testing.T) {
		var asks atomic.Int32
		n := uploadedAt(100, func(q *kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			if q.GetPosition() != 100 {
				t.Errorf("outcome asked at %d", q.GetPosition())
			}
			if asks.Add(1) < 4 {
				return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_PENDING, Applied: 100}, nil
			}
			return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_COMMITTED, Applied: 101}, nil
		})
		c := dialWith(t, n, sdk.Options{Insecure: true, OutcomePoll: 20 * time.Millisecond})
		start := time.Now()
		r, err := c.Put(ctx, s, []byte("k"), []byte("v"))
		if err != nil || r.Position != 100 || r.Outcome.Kind != sdk.KindCommitted || r.Outcome.Applied != 101 ||
			asks.Load() != 4 || time.Since(start) < 60*time.Millisecond {
			t.Fatalf("%+v %v asks %d after %v", r, err, asks.Load(), time.Since(start))
		}
		noGuess(t, n)
	})
	t.Run("always pending until the context is cancelled", func(t *testing.T) {
		n := uploadedAt(100, func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_PENDING, Applied: 100}, nil
		})
		c := dial(t, n)
		cctx, cancel := context.WithCancel(ctx)
		time.AfterFunc(100*time.Millisecond, cancel)
		r, err := c.Put(cctx, s, []byte("k"), []byte("v"))
		if !errors.Is(err, context.Canceled) || r != (sdk.Result{Position: 100, Outcome: sdk.Outcome{Kind: sdk.KindPending}}) {
			t.Fatalf("%+v %v", r, err)
		}
		if got := len(n.Calls("Outcome")); got < 2 {
			t.Fatalf("%d outcome asks in 100 ms at a 10 ms poll", got)
		}
		noGuess(t, n)
	})
	t.Run("unfollowed keeps the position, pending", func(t *testing.T) {
		var asks atomic.Int32
		n := uploadedAt(100, func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			if asks.Add(1) == 1 {
				return nil, status.Error(codes.FailedPrecondition, "owner halted")
			}
			return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_UNFOLLOWED}, nil
		})
		r, err := dial(t, n).Put(ctx, s, []byte("k"), []byte("v"))
		var ref *sdk.Refused
		if !errors.Is(err, sdk.ErrUnfollowed) || errors.As(err, &ref) || !strings.Contains(err.Error(), "log reader") ||
			r != (sdk.Result{Position: 100, Outcome: sdk.Outcome{Kind: sdk.KindPending}}) || asks.Load() != 2 {
			t.Fatalf("%+v %v asks %d", r, err, asks.Load())
		}
		noGuess(t, n)
	})
}

// GO-43: a halted (FailedPrecondition) or unserved (Unavailable) owner, or
// a busy node (ResourceExhausted), says nothing about the record's fate, so
// the wait asks again; any other node error ends it, keeping the position.
func TestWaitKeepsThePositionOnANodeError(t *testing.T) {
	t.Run("halted twice, unserved once, then committed", func(t *testing.T) {
		var asks atomic.Int32
		n := uploadedAt(100, func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			switch asks.Add(1) {
			case 1, 2:
				return nil, status.Error(codes.FailedPrecondition, "owner halted")
			case 3:
				return nil, status.Error(codes.Unavailable, "owner unserved")
			}
			return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_COMMITTED, Applied: 101}, nil
		})
		r, err := dial(t, n).Put(ctx, s, []byte("k"), []byte("v"))
		if err != nil || r.Position != 100 || r.Outcome.Kind != sdk.KindCommitted || asks.Load() != 4 {
			t.Fatalf("%+v %v asks %d", r, err, asks.Load())
		}
		noGuess(t, n)
	})
	t.Run("a busy node, then committed", func(t *testing.T) {
		var asks atomic.Int32
		n := uploadedAt(100, func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			if asks.Add(1) == 1 {
				return nil, status.Error(codes.ResourceExhausted, "too many reads in flight; retry")
			}
			return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_COMMITTED, Applied: 101}, nil
		})
		r, err := dial(t, n).Put(ctx, s, []byte("k"), []byte("v"))
		if err != nil || r.Position != 100 || r.Outcome.Kind != sdk.KindCommitted || asks.Load() != 2 {
			t.Fatalf("%+v %v asks %d", r, err, asks.Load())
		}
		noGuess(t, n)
	})
	t.Run("any other error returns the position, pending", func(t *testing.T) {
		n := uploadedAt(100, func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			return nil, status.Error(codes.PermissionDenied, "no such key")
		})
		r, err := dial(t, n).Put(ctx, s, []byte("k"), []byte("v"))
		if status.Code(err) != codes.PermissionDenied || r != (sdk.Result{Position: 100, Outcome: sdk.Outcome{Kind: sdk.KindPending}}) {
			t.Fatalf("%+v %v", r, err)
		}
		if got := len(n.Calls("Outcome")); got != 1 {
			t.Fatalf("%d outcome asks", got)
		}
		noGuess(t, n)
	})
}
