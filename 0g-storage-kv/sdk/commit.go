package sdk

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk/internal/callsign"
)

// Commit commits the transaction: its number, an *AbortError, or an
// *UnknownOutcomeError. A Txn commits once: after Commit returned, whatever
// it returned, every call on it but Resolve is ErrTxnDone.
func (t *Txn) Commit(ctx context.Context) (uint64, error) {
	if t.done {
		return 0, ErrTxnDone
	}
	t.done = true
	defer t.dropValues()
	return t.send(ctx, false)
}

// dropValues lets go of the values and readers once the first attempt has
// sent them: a resolve sends the writes' keys and sizes alone, and a spent
// Txn reads none of them, so an UnknownOutcomeError holds no value.
func (t *Txn) dropValues() {
	for _, w := range t.writes {
		w.value, w.r = nil, nil
	}
}

// Resolve asks again for the outcome of a Commit that was unknown, with the
// same record: the reads and writes go again in their original order, with
// no values, and the declaration hash the uploaded event carried, and the
// original answer comes back. A call that fails leaves the outcome unknown.
func (t *Txn) Resolve(ctx context.Context) (uint64, error) {
	if t.record == 0 {
		return 0, errors.New("kv: no unknown outcome to resolve")
	}
	return t.send(ctx, true)
}

type commitStream = kvinstancev1.Instance_CommitClient

// send makes the Commit: one attempt, and a second, signed again with a
// fresh salt, after an AUTHORIZATION_EXPIRED that moved the signing clock,
// while the transaction still holds its writes.
func (t *Txn) send(ctx context.Context, resolving bool) (uint64, error) {
	for again := false; ; again = true {
		n, resend, err := t.attempt(ctx, resolving)
		if !resend || again || !(resolving || t.holdsWrites()) {
			return n, err
		}
	}
}

// holdsWrites says whether every write can be sent again: none reads its
// value from a one-shot reader.
func (t *Txn) holdsWrites() bool {
	for _, w := range t.writes {
		if w.r != nil {
			return false
		}
	}
	return true
}

// attempt streams the header, the writes and their values, and end;
// answers the uploaded event with an ack naming its record; and maps the
// reply. A call that ends after uploaded — broken, or by an event it does
// not expect — is an unknown outcome naming the record; one that ends
// before it committed nothing, and resend says whether the signer would
// sign it again. The stream is cancelled on every return, so one ended
// early never holds the instance's handler and spool.
func (t *Txn) attempt(ctx context.Context, resolving bool) (n uint64, resend bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h := &kvinstancev1.CommitHeader{Snapshot: t.snapshot, Salt: make([]byte, saltSize)}
	if _, err := rand.Read(h.Salt); err != nil {
		return 0, false, err
	}
	if resolving {
		h.Record, h.Declaration = t.record, t.declaration
	}
	for _, rs := range t.reads {
		h.Reads = append(h.Reads, &kvinstancev1.ReadSet{Stream: rs.stream[:], Keys: rs.keys, WholeStream: rs.whole})
	}
	first := &kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Header{Header: h}}
	// The header is hashed and signed before the stream opens, since gRPC
	// sends a stream's headers before its first message.
	var a *callsign.Attempt
	var opts []grpc.CallOption
	if t.c.signer != nil {
		if a, err = t.c.signer.Sign(ctx, kvinstancev1.Instance_Commit_FullMethodName, first); err != nil {
			return 0, false, err
		}
		ctx, opts = a.Ctx, a.Opts
	}
	settle := func(err error) (uint64, bool, error) {
		if a == nil {
			return 0, false, err
		}
		resend, err := t.c.signer.Settle(a, err)
		return 0, resend, err
	}
	st, err := t.c.c.Commit(ctx, opts...)
	if err != nil {
		return settle(err)
	}
	if err := t.stream(st, first, resolving); err != nil {
		var v *valueError
		if errors.As(err, &v) {
			return 0, false, v.err
		}
		if !errors.Is(err, io.EOF) {
			return settle(err)
		}
		// io.EOF from Send: the instance ended the stream, its reason follows.
	}
	var record uint64
	for {
		ev, err := st.Recv()
		if err == nil {
			if u := ev.GetUploaded(); u != nil && !resolving && record == 0 {
				record, t.declaration = u.Record, bytes.Clone(u.Declaration)
				ack := &kvinstancev1.CommitAck{Record: record}
				_ = st.Send(&kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Ack{Ack: ack}})
				_ = st.CloseSend()
				continue
			}
			if r := ev.GetReply(); r != nil {
				n, err := t.outcome(r, record)
				return n, false, err
			}
			// An event of no known kind, or a second uploaded, ends the
			// call as a break does: never read as an answer.
			err = errors.New("kv: a Commit event the SDK did not expect")
		}
		if record != 0 && !resolving {
			t.record = record
			return 0, false, &UnknownOutcomeError{Record: record, txn: t}
		}
		return settle(err)
	}
}

// outcome maps a Commit's reply; an unknown one keeps its record for
// Resolve. An outcome value the SDK does not know is an error naming it,
// never taken for a commit or an abort to re-run.
func (t *Txn) outcome(r *kvinstancev1.CommitReply, record uint64) (uint64, error) {
	switch {
	case r.Unknown:
		// The record uploaded names it, then the one a resolve holds; a
		// reply naming none never clears it.
		t.record = cmp.Or(record, t.record, r.Record)
		return 0, &UnknownOutcomeError{Record: t.record, txn: t}
	}
	t.record = 0
	switch r.Outcome {
	case kvv1.Outcome_OUTCOME_COMMITTED:
		return r.Commit, nil
	case kvv1.Outcome_OUTCOME_CONFLICT, kvv1.Outcome_OUTCOME_SNAPSHOT_TOO_OLD,
		kvv1.Outcome_OUTCOME_NEW_SEQUENCER, kvv1.Outcome_OUTCOME_REFUSED:
	default:
		return 0, fmt.Errorf("kv: the instance answered outcome %d, which the SDK does not know", r.Outcome)
	}
	a := &AbortError{Outcome: r.Outcome, Commit: r.ConflictCommit, Detail: r.Detail, Refusal: r.Refusal}
	copy(a.Stream[:], r.ConflictStream)
	copy(a.Key[:], r.ConflictKey)
	return 0, a
}

// saltSize is the bytes of salt in each Commit attempt's header (§4.2).
const saltSize = 16

// valueError is a value's reader failing, the app's error: never taken for
// the io.EOF of the instance ending the stream, which a reader yielding
// nothing where a part starts also returns.
type valueError struct{ err error }

func (e *valueError) Error() string { return e.err.Error() }

// stream sends a Commit's parts up to its end, the values only when not
// resolving; io.EOF means the instance ended it, a *valueError that a value
// ran short.
func (t *Txn) stream(st commitStream, header *kvinstancev1.CommitPart, resolving bool) error {
	send := func(p *kvinstancev1.CommitPart) error { return st.Send(p) }
	if err := send(header); err != nil {
		return err
	}
	for _, w := range t.writes {
		cw := &kvinstancev1.CommitWrite{Stream: w.stream[:], Key: w.key, Delete: w.del, Size: w.size}
		if err := send(&kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Write{Write: cw}}); err != nil {
			return err
		}
		if w.del || resolving {
			continue
		}
		// Each part's data is its own — a slice of a Put's value, or a
		// buffer of its own read from a PutReader — since gRPC may read a
		// message after SendMsg returned (a stats handler, an interceptor).
		for left := w.size; left > 0; {
			n := min(left, kvlimits.MaxPartSize)
			var data []byte
			if w.r == nil {
				data = w.value[w.size-left:][:n:n]
			} else {
				data = make([]byte, n)
				if got, err := io.ReadFull(w.r, data); err != nil {
					return &valueError{fmt.Errorf("kv: the value of %q ended %d bytes short: %w", w.key, left-uint64(got), err)}
				}
			}
			if err := send(&kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Data{Data: data}}); err != nil {
				return err
			}
			left -= n
		}
		if w.r != nil {
			if err := atEnd(w.r, w.size); err != nil {
				return &valueError{fmt.Errorf("kv: the value of %q %w", w.key, err)}
			}
		}
	}
	return send(&kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_End{End: &kvinstancev1.CommitEnd{}}})
}

// atEnd is nil once r, read for its size, yields nothing more: a reader
// running past its size is the app's error, as one ending short is, and
// never commits a prefix of its value.
func atEnd(r io.Reader, size uint64) error {
	var b [1]byte
	switch n, err := io.ReadFull(r, b[:]); {
	case n > 0:
		return fmt.Errorf("yields more than its size, %d bytes", size)
	case err != io.EOF:
		return fmt.Errorf("failed past its size, %d bytes: %w", size, err)
	}
	return nil
}
