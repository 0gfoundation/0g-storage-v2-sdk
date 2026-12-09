package sdktest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// Q-08: an unknown outcome — the reply lost after the ack — resolves
// through the SDK to the original answer: the resolve sends the reads and
// writes again in order with the declaration and no values, and the
// transaction is never re-run.
func anUnknownOutcomeResolvesToTheOriginalAnswer(t *testing.T, e *env) {
	ctx := context.Background()
	e.put(t, "k", "1")
	tx, _ := e.c.Begin(ctx)
	if _, err := tx.Get(ctx, e.s, []byte("k")); err != nil {
		t.Fatal(err)
	}
	tx.Put(e.s, []byte("a"), []byte("2"))
	tx.Delete(e.s, []byte("b"))
	tx.PutReader(e.s, []byte("r"), strings.NewReader("abc"), 3)
	e.rec.LoseNextReply()
	_, err := tx.Commit(ctx)
	var unknown *sdk.UnknownOutcomeError
	if !errors.As(err, &unknown) || unknown.Record == 0 {
		t.Fatalf("Commit with its reply lost = %v, want an unknown outcome", err)
	}
	first, parts := e.rec.Headers()[len(e.rec.Headers())-1], len(e.rec.Parts())
	n, err := unknown.Resolve(ctx)
	if err != nil || n == 0 {
		t.Fatalf("Resolve = %d, %v; want the commit", n, err)
	}
	h := e.rec.Headers()[len(e.rec.Headers())-1]
	if h.Record != unknown.Record || len(h.Declaration) == 0 || len(h.Reads) != len(first.Reads) {
		t.Fatalf("the resolve's header %v; the first %v", h, first)
	}
	if len(e.rec.Parts()) != parts {
		t.Fatal("a resolve sent values")
	}
	if v, err := e.c.Get(ctx, e.s, []byte("r"), sdk.At(n)); err != nil || string(v.Value) != "abc" {
		t.Fatalf("r at %d = %+v, %v", n, v, err)
	}
}

func (e *env) write(key string, size uint64) *kvinstancev1.CommitPart {
	w := &kvinstancev1.CommitWrite{Stream: e.s[:], Key: []byte(key), Size: size}
	return &kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Write{Write: w}}
}

func data(v string) *kvinstancev1.CommitPart {
	return &kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Data{Data: []byte(v)}}
}

func end() *kvinstancev1.CommitPart {
	return &kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_End{End: &kvinstancev1.CommitEnd{}}}
}

func header(h *kvinstancev1.CommitHeader) *kvinstancev1.CommitPart {
	return &kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Header{Header: h}}
}

// rawCommit opens a Commit with the raw client and sends parts.
func (e *env) rawCommit(ctx context.Context, t *testing.T, parts ...*kvinstancev1.CommitPart) kvinstancev1.Instance_CommitClient {
	t.Helper()
	st, err := e.raw.Commit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range parts {
		if err := st.Send(p); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// uploaded reads a Commit's uploaded event.
func uploaded(t *testing.T, st kvinstancev1.Instance_CommitClient) *kvinstancev1.CommitUploaded {
	t.Helper()
	ev, err := st.Recv()
	if err != nil || ev.GetUploaded() == nil || ev.GetUploaded().Record == 0 || len(ev.GetUploaded().Declaration) == 0 {
		t.Fatalf("the first event = %v, %v; want uploaded naming a record and its declaration", ev, err)
	}
	return ev.GetUploaded()
}

// resolve resolves record with its writes, sizes only, in the order given.
func (e *env) resolve(t *testing.T, up *kvinstancev1.CommitUploaded, writes ...*kvinstancev1.CommitPart) (*kvinstancev1.CommitReply, error) {
	t.Helper()
	h := &kvinstancev1.CommitHeader{Record: up.Record, Declaration: up.Declaration}
	st := e.rawCommit(context.Background(), t, append(append([]*kvinstancev1.CommitPart{header(h)}, writes...), end())...)
	_ = st.CloseSend()
	ev, err := st.Recv()
	if err != nil {
		return nil, err
	}
	if ev.GetReply() == nil {
		t.Fatalf("a resolve's event %v; want its reply alone", ev)
	}
	return ev.GetReply(), nil
}

// Q-08, A-04, A-05, E-17: the hand-off on the wire: uploaded names the
// record and its declaration, the ack lets the Commit be decided, and a
// resolve of the decided record — its writes with sizes and no data, in
// the original order, with the declaration — gets the original answer;
// one whose writes arrive in another order is InvalidArgument.
func aResolveDeclaresWhatItsFirstAttemptDid(t *testing.T, e *env) {
	ctx := context.Background()
	st := e.rawCommit(ctx, t, header(&kvinstancev1.CommitHeader{}), e.write("a", 1), data("1"), e.write("b", 2), data("22"), end())
	up := uploaded(t, st)
	ack := &kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Ack{Ack: &kvinstancev1.CommitAck{Record: up.Record}}}
	if err := st.Send(ack); err != nil {
		t.Fatal(err)
	}
	_ = st.CloseSend()
	ev, err := st.Recv()
	r := ev.GetReply()
	if err != nil || r == nil || r.Outcome != kvv1.Outcome_OUTCOME_COMMITTED || r.Commit == 0 {
		t.Fatalf("the reply = %v, %v; want committed", ev, err)
	}
	if _, err := e.resolve(t, up, e.write("b", 2), e.write("a", 1)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a resolve with its writes reordered = %v, want InvalidArgument", err)
	}
	got, err := e.resolve(t, up, e.write("a", 1), e.write("b", 2))
	if err != nil || got.Outcome != kvv1.Outcome_OUTCOME_COMMITTED || got.Commit != r.Commit {
		t.Fatalf("the resolve = %v, %v; want committed at %d", got, err, r.Commit)
	}
}

// Q-08, A-08: a call that ends after uploaded and before its ack commits
// nothing: the instance attempts no Commit before the ack, so the layout's
// last holds no key of it. (The instance then releases the record, which
// A-08 sees at the fake layout; a resolve here could race that release and
// commit the record, so none is sent.)
func aCallEndingBeforeTheAckCommitsNothing(t *testing.T, e *env) {
	ctx := context.Background()
	cctx, cancel := context.WithCancel(ctx)
	uploaded(t, e.rawCommit(cctx, t, header(&kvinstancev1.CommitHeader{}), e.write("k", 1), data("v"), end()))
	cancel()
	if v, err := e.c.Get(ctx, e.s, []byte("k"), sdk.Fresh()); err != nil || v.Found {
		t.Fatalf("k = %+v, %v; want nothing committed", v, err)
	}
}
