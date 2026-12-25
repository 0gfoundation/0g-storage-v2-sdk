package sdk_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvrecord"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// GO-15, GO-05: a put through the node signs the relayer's Upload statement
// over the record at the node's chunk size and streams it in 1 MiB parts.
func TestWriteHeaderSignsTheUpload(t *testing.T) {
	var hdr *kvinstancev1.WriteHeader
	var rec []byte
	n := &fakenode.Node{Write: func(h *kvinstancev1.WriteHeader, r []byte) (*kvinstancev1.WriteReply, error) {
		hdr, rec = h, r
		return &kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_REFUSED}, nil
	}}
	c := dial(t, n)
	_, _ = c.Put(ctx, s, []byte("k"), bytes.Repeat([]byte{1}, 5<<19)) // record > 2 MiB
	if hdr == nil {
		t.Fatal("no write")
	}
	h, err := datahash.Compute(bytes.NewReader(rec), int64(len(rec)), 4096)
	must(t, err)
	st := relayauth.Statement{Kind: relayauth.Upload, Owner: "01938a8e-0000-7000-8000-00000000000a", Label: []byte("zg-kv"),
		DataHash: common.Hash(h.DataHash), FileSize: uint64(len(rec)), SignedAt: hdr.SignedAt}
	if a, err := relayauth.Recover(relayauth.Testnet(), st, hdr.Signature); err != nil || a != addr10 {
		t.Fatalf("signer %v %v", a, err)
	}
	if !bytes.Equal(hdr.Owner, ownerA[:]) || hdr.Size != uint64(len(rec)) || !bytes.Equal(hdr.DataHash, h.DataHash[:]) {
		t.Fatal("header")
	}
	if sizes := n.PartSizes()[0]; len(sizes) != 3 || sizes[0] != 1<<20 || sizes[1] != 1<<20 || sizes[2] != len(rec)-2<<20 {
		t.Fatalf("part sizes %v of a %d-byte record", sizes, len(rec))
	}
	_, _ = c.Put(ctx, s, []byte("k"), []byte("v"))
	_, _ = c.Put(ctx, s, []byte("k"), []byte("v"))
	if got := len(n.Calls("Params")); got != 1 {
		t.Fatalf("Params asked %d times, want 1", got)
	}
}

// GO-16: the node's verdicts. A pre-check refusal or a broken write returns
// Result{}, and nothing is asked or re-sent.
func TestWriteVerdicts(t *testing.T) {
	put := func(t *testing.T, w func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error)) (*fakenode.Node, sdk.Result, error) {
		n := &fakenode.Node{Write: w, Outcome: committedAt(101)}
		r, err := dial(t, n).Put(ctx, s, []byte("k"), []byte("v"))
		if got := len(n.Calls("Write")); got != 1 {
			t.Fatalf("%d writes, want 1", got)
		}
		if got := len(n.Calls("Outcome")); err != nil && got != 0 {
			t.Fatalf("%d outcome asks after %v", got, err)
		}
		return n, r, err
	}
	reply := func(r *kvinstancev1.WriteReply) func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error) {
		return func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error) { return r, nil }
	}
	t.Run("uploaded", func(t *testing.T) {
		n, r, err := put(t, reply(&kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_UPLOADED, Position: 100}))
		if err != nil || r.Position != 100 || r.Outcome.Kind != sdk.KindCommitted {
			t.Fatalf("%+v %v", r, err)
		}
		askedAt(t, n, 100)
	})
	invalid := kvinstancev1.WriteVerdict_WRITE_VERDICT_INVALID
	for _, c := range []struct {
		reply *kvinstancev1.WriteReply
		want  sdk.Refused
	}{
		{&kvinstancev1.WriteReply{Verdict: invalid, Reason: kvinstancev1.Reason_REASON_FORMAT, EntryIndex: 3}, sdk.Refused{Kind: sdk.KindInvalid, Reason: sdk.ReasonFormat, EntryIndex: 3}},
		{&kvinstancev1.WriteReply{Verdict: invalid, Reason: kvinstancev1.Reason_REASON_STREAM_EXISTS}, sdk.Refused{Kind: sdk.KindInvalid, Reason: sdk.ReasonStreamExists}},
		{&kvinstancev1.WriteReply{Verdict: invalid, Reason: kvinstancev1.Reason_REASON_NOT_OWNER}, sdk.Refused{Kind: sdk.KindDenied, Reason: sdk.ReasonNotOwner}},
		{&kvinstancev1.WriteReply{Verdict: invalid, Reason: kvinstancev1.Reason_REASON_NO_WRITE, EntryIndex: 1}, sdk.Refused{Kind: sdk.KindDenied, Reason: sdk.ReasonNoWrite, EntryIndex: 1}},
		{&kvinstancev1.WriteReply{Verdict: invalid, Reason: kvinstancev1.Reason_REASON_NO_READ}, sdk.Refused{Kind: sdk.KindDenied, Reason: sdk.ReasonNoRead}},
		{&kvinstancev1.WriteReply{Verdict: invalid, Reason: kvinstancev1.Reason_REASON_NO_ADMIN}, sdk.Refused{Kind: sdk.KindDenied, Reason: sdk.ReasonNoAdmin}},
		{&kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_REFUSED}, sdk.Refused{Kind: sdk.KindRefused}},
	} {
		t.Run(c.want.Error(), func(t *testing.T) {
			_, r, err := put(t, reply(c.reply))
			var ref *sdk.Refused
			if !errors.As(err, &ref) || *ref != c.want || r != (sdk.Result{}) {
				t.Fatalf("%+v %v, want %+v", r, err, c.want)
			}
		})
	}
	t.Run("an INVALID with no reason is an error", func(t *testing.T) {
		_, _, err := put(t, reply(&kvinstancev1.WriteReply{Verdict: invalid}))
		var ref *sdk.Refused
		if err == nil || errors.As(err, &ref) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("the relayer's refusal keeps its code", func(t *testing.T) {
		_, r, err := put(t, func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error) {
			return nil, status.Error(codes.PermissionDenied, "no upload grant")
		})
		if status.Code(err) != codes.PermissionDenied || r != (sdk.Result{}) {
			t.Fatalf("%+v %v", r, err)
		}
	})
	t.Run("a broken write is reported, never re-sent", func(t *testing.T) {
		_, r, err := put(t, func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error) { return nil, fakenode.Break })
		var ref *sdk.Refused
		if err == nil || errors.As(err, &ref) || r != (sdk.Result{}) {
			t.Fatalf("%+v %v", r, err)
		}
	})
}

// GO-17: with an Uploader, a put is the caller's own labelled upload of the
// record, naming the owner; its position is the file id − 1 (K3), where its
// outcome is asked, and no Write is made.
func TestDirectWriteUploadsTheRecord(t *testing.T) {
	t.Run("uploaded", func(t *testing.T) {
		up := &fakeUploader{fileID: 101}
		n := &fakenode.Node{Outcome: committedAt(101)}
		r, err := dialWith(t, n, sdk.Options{Insecure: true, Uploader: up}).Put(ctx, s, []byte("k"), []byte("v"))
		if err != nil || r.Position != 100 || r.Outcome.Kind != sdk.KindCommitted {
			t.Fatalf("%+v %v", r, err)
		}
		askedAt(t, n, 100)
		if len(up.uploads) != 1 {
			t.Fatalf("%d uploads", len(up.uploads))
		}
		u := up.uploads[0]
		if u.owner != "01938a8e-0000-7000-8000-00000000000a" || u.label != "zg-kv" || u.size != int64(len(u.data)) {
			t.Fatalf("upload %q %q size %d of %d bytes", u.owner, u.label, u.size, len(u.data))
		}
		rec, err := kvrecord.Parse(u.data)
		must(t, err)
		if rec.Stream != s.ID || rec.Snapshot != kvlimits.Blind || len(rec.Reads) != 0 || len(rec.Ops) != 0 ||
			len(rec.Writes) != 1 || string(rec.Writes[0].Key) != "k" || string(rec.Writes[0].Value) != "v" || rec.Writes[0].Delete {
			t.Fatalf("record %+v", rec)
		}
		if got := len(n.Calls("Write")); got != 0 {
			t.Fatalf("%d writes through the node", got)
		}
	})
	t.Run("an uploader error is returned unchanged", func(t *testing.T) {
		fail := errors.New("upload refused")
		up := &fakeUploader{err: fail}
		n := &fakenode.Node{}
		r, err := dialWith(t, n, sdk.Options{Insecure: true, Uploader: up}).Put(ctx, s, []byte("k"), []byte("v"))
		if err != fail || r != (sdk.Result{}) {
			t.Fatalf("%+v %v", r, err)
		}
		if got := len(n.Calls("Write")) + len(n.Calls("Outcome")); got != 0 {
			t.Fatalf("%d writes or outcome asks", got)
		}
	})
}

// askedAt fails t unless n's only Outcome ask was at position p.
func askedAt(t *testing.T, n *fakenode.Node, p uint64) {
	t.Helper()
	calls := n.Calls("Outcome")
	if len(calls) != 1 || calls[0].(*kvinstancev1.OutcomeRequest).GetPosition() != p {
		t.Fatalf("outcome asks %v, want one at %d", calls, p)
	}
}
