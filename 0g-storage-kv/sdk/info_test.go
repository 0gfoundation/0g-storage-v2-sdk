package sdk_test

import (
	"testing"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// GO-11: the node's answers are mapped to the SDK's types, by name.
func TestNodeAnswersMapped(t *testing.T) {
	t.Run("outcome kinds and reasons", func(t *testing.T) {
		var reply *kvinstancev1.OutcomeReply
		c := dial(t, &fakenode.Node{Outcome: func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			return reply, nil
		}})
		ask := func() (sdk.Outcome, error) { return c.Outcome(ctx, s, 7) }
		for kind, want := range map[kvinstancev1.OutcomeKind]sdk.Kind{
			kvinstancev1.OutcomeKind_OUTCOME_KIND_UNFOLLOWED: sdk.KindUnfollowed,
			kvinstancev1.OutcomeKind_OUTCOME_KIND_PENDING:    sdk.KindPending,
			kvinstancev1.OutcomeKind_OUTCOME_KIND_NONE:       sdk.KindNone,
			kvinstancev1.OutcomeKind_OUTCOME_KIND_COMMITTED:  sdk.KindCommitted,
			kvinstancev1.OutcomeKind_OUTCOME_KIND_CONFLICT:   sdk.KindConflict,
			kvinstancev1.OutcomeKind_OUTCOME_KIND_DENIED:     sdk.KindDenied,
			kvinstancev1.OutcomeKind_OUTCOME_KIND_INVALID:    sdk.KindInvalid,
		} {
			// A denied or invalid outcome names its reason; the others none.
			var reason, wantReason = kvinstancev1.Reason_REASON_UNSPECIFIED, sdk.Reason(0)
			if want == sdk.KindDenied || want == sdk.KindInvalid {
				reason, wantReason = kvinstancev1.Reason_REASON_NO_WRITE, sdk.ReasonNoWrite
			}
			reply = &kvinstancev1.OutcomeReply{Kind: kind, Reason: reason, EntryIndex: 3, Applied: 90}
			got, err := ask()
			if err != nil || got != (sdk.Outcome{Kind: want, Reason: wantReason, EntryIndex: 3, Applied: 90}) {
				t.Errorf("%v: %+v, %v", kind, got, err)
			}
		}
		for reason, want := range map[kvinstancev1.Reason]sdk.Reason{
			kvinstancev1.Reason_REASON_FORMAT:        sdk.ReasonFormat,
			kvinstancev1.Reason_REASON_STREAM_ID:     sdk.ReasonStreamID,
			kvinstancev1.Reason_REASON_STREAM_EXISTS: sdk.ReasonStreamExists,
			kvinstancev1.Reason_REASON_OWNER_TARGET:  sdk.ReasonOwnerTarget,
			kvinstancev1.Reason_REASON_NOT_OWNER:     sdk.ReasonNotOwner,
			kvinstancev1.Reason_REASON_NO_WRITE:      sdk.ReasonNoWrite,
			kvinstancev1.Reason_REASON_NO_READ:       sdk.ReasonNoRead,
			kvinstancev1.Reason_REASON_NO_ADMIN:      sdk.ReasonNoAdmin,
		} {
			reply = &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_INVALID, Reason: reason}
			if got, err := ask(); err != nil || got.Kind != sdk.KindInvalid || got.Reason != want {
				t.Errorf("%v: %+v, %v", reason, got, err)
			}
		}
		reply = &kvinstancev1.OutcomeReply{}
		if got, err := ask(); err == nil {
			t.Errorf("an unspecified kind gives %+v", got)
		}
		reply = &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_DENIED}
		if got, err := ask(); err == nil {
			t.Errorf("a denial with an unspecified reason gives %+v", got)
		}
		reply = &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_COMMITTED, Reason: 9}
		if got, err := ask(); err == nil {
			t.Errorf("an unknown reason gives %+v", got)
		}
	})

	t.Run("stream rights", func(t *testing.T) {
		a12 := testAccount(12)
		c := dial(t, &fakenode.Node{Stream: func(*kvinstancev1.StreamRequest) (*kvinstancev1.StreamReply, error) {
			return &kvinstancev1.StreamReply{Exists: true, CreatedAt: 4, Public: true, Applied: 90, Halted: true,
				Rights: []*kvinstancev1.Right{{Account: ownerW[:], Bits: 2}, {Account: a12[:], Bits: 3}}}, nil
		}})
		got, err := c.Info(ctx, s)
		must(t, err)
		want := []sdk.Right{{Account: ownerW, Rights: sdk.Write}, {Account: a12, Rights: sdk.Read | sdk.Write}}
		if !got.Exists || got.CreatedAt != 4 || !got.Public || got.Applied != 90 || !got.Halted ||
			len(got.Rights) != 2 || got.Rights[0] != want[0] || got.Rights[1] != want[1] {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("status waiting on", func(t *testing.T) {
		var reply *kvinstancev1.StatusReply
		c := dial(t, &fakenode.Node{Status: func(*kvinstancev1.StatusRequest) (*kvinstancev1.StatusReply, error) {
			return reply, nil
		}})
		reply = &kvinstancev1.StatusReply{Applied: 90, CompleteThrough: 95, OwnerHalt: "h: why",
			Halted: []*kvinstancev1.HaltedStream{{Stream: s.ID[:], Position: 50}}}
		got, err := c.Status(ctx, ownerA)
		must(t, err)
		if got.Applied != 90 || got.CompleteThrough != 95 || got.WaitingOn != nil || got.OwnerHalt != "h: why" || got.Wait != "" ||
			len(got.Halted) != 1 || got.Halted[0] != (sdk.HaltedStream{Stream: s.ID, Position: 50}) {
			t.Fatalf("%+v", got)
		}
		w := uint64(100)
		reply = &kvinstancev1.StatusReply{WaitingOn: &w, Wait: "not_a_log_reader"}
		got, err = c.Status(ctx, ownerA)
		must(t, err)
		if got.WaitingOn == nil || *got.WaitingOn != 100 {
			t.Fatalf("waiting on %v", got.WaitingOn)
		}
		if got.Wait != "not_a_log_reader" { // K8: why the node waits on the owner
			t.Fatalf("wait %q, want not_a_log_reader", got.Wait)
		}
	})

	t.Run("deletable pages", func(t *testing.T) {
		n := &fakenode.Node{}
		n.Deletable = func(*kvinstancev1.DeletableRequest) (*kvinstancev1.DeletableReply, error) {
			if len(n.Calls("Deletable")) == 1 {
				r := &kvinstancev1.DeletableReply{More: true}
				for i := range uint64(1000) {
					r.Entries = append(r.Entries, &kvinstancev1.DeletableEntry{Position: 10 + 2*i, DataHash: s.ID[:]})
				}
				return r, nil
			}
			return &kvinstancev1.DeletableReply{Entries: []*kvinstancev1.DeletableEntry{{Position: 5000, DataHash: s.ID[:]}}}, nil
		}
		got, err := dial(t, n).Deletable(ctx, ownerA)
		must(t, err)
		calls := n.Calls("Deletable")
		if len(got) != 1001 || got[0] != (sdk.Deletable{Position: 10, DataHash: s.ID}) || got[1000].Position != 5000 {
			t.Fatalf("%d entries: %+v … %+v", len(got), got[0], got[len(got)-1])
		}
		if len(calls) != 2 {
			t.Fatalf("%d calls", len(calls))
		}
		for i, from := range []uint64{0, 10 + 2*999 + 1} {
			r := calls[i].(*kvinstancev1.DeletableRequest)
			if r.GetFromPosition() != from || r.GetLimit() != 1000 {
				t.Errorf("call %d asks from %d, limit %d; want from %d, limit 1000", i, r.GetFromPosition(), r.GetLimit(), from)
			}
		}
	})
}
