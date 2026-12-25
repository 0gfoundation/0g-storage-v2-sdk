package relayclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// data is n bytes of a pattern seeded by seed.
func data(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7) + seed
	}
	return b
}

// uploadVia uploads b through f in parts of two 4-byte chunks, and answers
// the file id and the positions its last completion put the chunks at
// (completedAt).
func uploadVia(t *testing.T, f *relayfake.Relayer, b []byte, opts ...func(*Options)) (uint64, []uint64, error) {
	t.Helper()
	c := client(t, f.URL(), append([]func(*Options){func(o *Options) { o.PartBytes = 8 }}, opts...)...)
	id, _, err := c.UploadFile(context.Background(), bytes.NewReader(b), int64(len(b)))
	return id, completedAt(f, id), err
}

// completedAt is where f's last completion put file id's chunks: each at its
// reservation position, or where the completion's moved map says; nil when
// f holds no such upload or saw no completion.
func completedAt(f *relayfake.Relayer, id uint64) []uint64 {
	u, completes := f.Upload(id), f.Completes()
	if u == nil || len(completes) == 0 {
		return nil
	}
	moved := completes[len(completes)-1]
	out := make([]uint64, len(u.Leaves))
	for i := range out {
		out[i] = u.StartPos + uint64(i)
		if pos, ok := moved[i]; ok {
			out[i] = pos
		}
	}
	return out
}

func calls(f *relayfake.Relayer) string { return strings.Join(f.Calls(), ",") }

// An upload begins, sends its parts in order, and completes; its manifest
// is the one transfer.UploadFile writes.
func TestUploadFile(t *testing.T) {
	f := relayfake.New(t)
	b := data(38, 1) // ten chunks, the last of two bytes: five parts
	c := client(t, f.URL(), func(o *Options) { o.PartBytes = 8 })
	id, m, err := c.UploadFile(context.Background(), bytes.NewReader(b), int64(len(b)))
	if err != nil || id != 1 {
		t.Fatalf("UploadFile = %d, %v", id, err)
	}
	if got := calls(f); got != "info,begin,part 0,part 2,part 4,part 6,part 8,complete" {
		t.Fatalf("calls = %s", got)
	}
	sum, _ := datahash.Compute(bytes.NewReader(b), int64(len(b)), 4)
	if m.ChunkSize != 4 || m.FileSize != 38 || m.DataHash != hex.EncodeToString(sum.DataHash[:]) || !bytes.Equal(m.ChunkHashes, datahash.Pack(sum.Leaves)) {
		t.Fatalf("manifest = %+v", m)
	}
	for i, pos := range completedAt(f, id) {
		if pos != uint64(i) {
			t.Fatalf("positions = %v, want each chunk at its reservation's", completedAt(f, id))
		}
	}
	if u := f.Upload(1); !u.Available || len(u.Stored) != 10 {
		t.Fatalf("upload = %+v", u)
	}
	// The next file's reservation starts after this one's.
	if id, _, err := c.UploadFile(context.Background(), bytes.NewReader(data(8, 2)), 8); err != nil || !slices.Equal(completedAt(f, id), []uint64{10, 11}) {
		t.Fatalf("the next upload = %v, %v; want its chunks at 10 and 11", completedAt(f, id), err)
	}
}

// Parts are whole chunks, at most the relayer's largest part.
func TestUploadFileCutsPartsAtTheRelayersLargest(t *testing.T) {
	f := relayfake.New(t)
	f.MaxPartBytes = 13 // three chunks
	if _, _, err := uploadVia(t, f, data(28, 1), func(o *Options) { o.PartBytes = 64 }); err != nil {
		t.Fatal(err)
	}
	if got := calls(f); got != "info,begin,part 0,part 3,part 6,complete" {
		t.Fatalf("calls = %s", got)
	}
}

// Content the user already stored is a dedup: the manifest the client
// computed, marked Dedup, as transfer.UploadFile answers one; an empty file
// completes at once.
func TestUploadFileDedupAndEmpty(t *testing.T) {
	f := relayfake.New(t)
	b := data(12, 1)
	c := client(t, f.URL())
	_, first, err := c.UploadFile(context.Background(), bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	id, m, err := c.UploadFile(context.Background(), bytes.NewReader(b), int64(len(b)))
	if err != nil || id != 1 || !m.Dedup || m.ChunkSize != first.ChunkSize || m.FileSize != 12 || m.DataHash != first.DataHash || !bytes.Equal(m.ChunkHashes, first.ChunkHashes) {
		t.Fatalf("again = %d, %+v, %v; want the client's manifest of the content, marked Dedup", id, m, err)
	}
	g := relayfake.New(t)
	if id, positions, err := uploadVia(t, g, nil); err != nil || id != 1 || len(positions) != 0 || calls(g) != "info,begin,complete" {
		t.Fatalf("empty = %d, %v, %v, %s", id, err, positions, calls(g))
	}
}

// A part that ended early is sent again for the chunks it did not store; one
// no answer came back to, whole.
func TestUploadFileResumesAPart(t *testing.T) {
	f := relayfake.New(t)
	cut := false
	f.OnPart = func(_ *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		if from != 0 || cut {
			return nil
		}
		cut = true
		return &relayfake.PartPlan{Store: relayfake.Chunks(1), Refuse: &relayfake.Refusal{Status: 503, Code: "DeadlineExceeded", Reason: "PART_TIMEOUT", Retry: true}}
	}
	if _, _, err := uploadVia(t, f, data(16, 1)); err != nil || calls(f) != "info,begin,part 0,part 1,part 2,complete" {
		t.Fatalf("UploadFile = %v, calls %s", err, calls(f))
	}
	g := relayfake.New(t)
	hung := false
	g.OnPart = func(_ *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		if from != 2 || hung {
			return nil
		}
		hung = true
		return &relayfake.PartPlan{Store: relayfake.Chunks(0), HangUp: true}
	}
	if _, _, err := uploadVia(t, g, data(16, 1)); err != nil || calls(g) != "info,begin,part 0,part 2,part 2,complete" {
		t.Fatalf("UploadFile = %v, calls %s", err, calls(g))
	}
}

// A part that failed after sending for longer than Options.Wait is sent
// again: the wait runs from the first failure since a part last stored a
// chunk, not from that store.
func TestUploadFileWaitRunsFromTheFirstFailure(t *testing.T) {
	f := relayfake.New(t)
	failed := map[int]bool{}
	f.OnPart = func(_ *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		if failed[from] {
			return nil
		}
		failed[from] = true
		// Part 0 is refused at once, and stored when sent again; part 2's
		// connection drops after it has been sending for three times the wait.
		if from == 0 {
			return &relayfake.PartPlan{Store: relayfake.Chunks(0), Refuse: &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "AT_CAPACITY", Retry: true}}
		}
		return &relayfake.PartPlan{Store: relayfake.Chunks(0), Delay: 300 * time.Millisecond, HangUp: true}
	}
	_, _, err := uploadVia(t, f, data(16, 1), func(o *Options) { o.Wait = 100 * time.Millisecond })
	if err != nil || calls(f) != "info,begin,part 0,part 0,part 2,part 2,complete" {
		t.Fatalf("UploadFile = %v, calls %s", err, calls(f))
	}
}

// A chunk that moved is where the manifest puts it, and complete carries it.
func TestUploadFileCarriesMovedChunks(t *testing.T) {
	f := relayfake.New(t)
	f.OnPart = func(_ *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		if from == 0 {
			return &relayfake.PartPlan{Move: map[int]uint64{1: 99}}
		}
		return nil
	}
	_, positions, err := uploadVia(t, f, data(16, 1))
	if err != nil || positions[1] != 99 || positions[0] != 0 {
		t.Fatalf("UploadFile = %v, positions %v", err, positions)
	}
	if got := f.Completes(); len(got) != 1 || !maps.Equal(got[0], map[int]uint64{1: 99}) {
		t.Fatalf("completions carried %v", got)
	}
}

// A stale permission begins again, resuming with the moved map.
func TestUploadFileBeginsAgainForAStalePermission(t *testing.T) {
	f := relayfake.New(t)
	f.OnPart = func(u *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		if from != 0 {
			return nil
		}
		u.Minted++ // as if the relayer's key rotated after this part
		return &relayfake.PartPlan{Move: map[int]uint64{1: 99}}
	}
	if _, _, err := uploadVia(t, f, data(16, 1)); err != nil {
		t.Fatal(err)
	}
	if got := calls(f); got != "info,begin,part 0,part 2,begin,part 2,complete" {
		t.Fatalf("calls = %s", got)
	}
	if b := f.Begins(); len(b) != 2 || b[0].Resume || !b[1].Resume || !maps.Equal(b[1].Moved, map[int]uint64{1: 99}) {
		t.Fatalf("begins = %+v", b)
	}
	if m := f.PartMints(); len(m) != 3 || m[2] != 3 {
		t.Fatalf("parts carried permissions %v, want the fresh one last", m)
	}
}

// Begins in a row whose permission is refused before anything is stored end
// the upload; the moved map a relayer refuses is dropped, and its chunks sent
// again.
func TestUploadFileStalePermissionsAndRefusedMaps(t *testing.T) {
	f := relayfake.New(t)
	f.OnPart = func(*relayfake.Upload, int, int) *relayfake.PartPlan {
		return &relayfake.PartPlan{Store: relayfake.Chunks(0), Refuse: &relayfake.Refusal{Status: 409, Code: "FailedPrecondition", Reason: "CAPABILITY_STALE"}}
	}
	if _, _, err := uploadVia(t, f, data(16, 1)); err == nil || !strings.Contains(err.Error(), "3 begins in a row") {
		t.Fatalf("UploadFile = %v, want it to give up after three begins", err)
	}
	g := relayfake.New(t)
	g.OnPart = func(u *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		if from != 0 || u.Minted > 1 {
			return nil
		}
		u.Minted++
		return &relayfake.PartPlan{Move: map[int]uint64{1: 99}}
	}
	begins := 0
	g.OnBegin = func(u *relayfake.Upload) {
		if begins++; begins == 2 {
			delete(u.Issued, 99) // the position no longer the file's
		}
	}
	_, positions, err := uploadVia(t, g, data(16, 1))
	if err != nil || calls(g) != "info,begin,part 0,part 2,begin,begin,part 1,part 3,complete" || positions[1] != 1 {
		t.Fatalf("UploadFile = %v, calls %s, positions %v", err, calls(g), positions)
	}
}

// An upload begins again each time it has run Options.Rebegin, however
// often, while its parts store.
func TestUploadFileBeginsAgainAfterRebegin(t *testing.T) {
	f := relayfake.New(t)
	f.OnPart = func(*relayfake.Upload, int, int) *relayfake.PartPlan {
		return &relayfake.PartPlan{Delay: 20 * time.Millisecond}
	}
	if _, _, err := uploadVia(t, f, data(128, 1), func(o *Options) { o.Rebegin = 30 * time.Millisecond }); err != nil {
		t.Fatal(err)
	}
	b := f.Begins()
	if len(b)-1 <= DefaultBeginAttempts {
		t.Fatalf("%d begins, want more begins again than a stale permission is allowed", len(b))
	}
	for _, x := range b[1:] {
		if !x.Resume {
			t.Fatalf("begins = %+v, want each again a resume", b)
		}
	}
}

// What a completion found missing is sent, and the upload completed again;
// a chunk stored again where it belongs leaves the moved map. One the relayer
// cannot complete is ErrNotAvailable, with the manifest so far.
func TestUploadFileCompletions(t *testing.T) {
	f := relayfake.New(t)
	completions := 0
	f.OnPart = func(_ *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		if from == 0 && completions == 0 {
			return &relayfake.PartPlan{Move: map[int]uint64{1: 99}}
		}
		return nil
	}
	f.OnComplete = func(u *relayfake.Upload) *relayfake.Refusal {
		if completions++; completions == 1 {
			delete(u.Stored, 1) // the moved copy lost
		}
		return nil
	}
	_, positions, err := uploadVia(t, f, data(16, 1))
	if err != nil || calls(f) != "info,begin,part 0,part 2,complete,part 1,complete" || positions[1] != 1 {
		t.Fatalf("UploadFile = %v, calls %s, positions %v", err, calls(f), positions)
	}
	if got := f.Completes(); len(got[1]) != 0 {
		t.Fatalf("the second completion carried %v, want no moved chunk", got[1])
	}
	for name, refuse := range map[string]func(*relayfake.Upload) *relayfake.Refusal{
		"incomplete": func(u *relayfake.Upload) *relayfake.Refusal { delete(u.Stored, 0); return nil },
		"unreachable": func(*relayfake.Upload) *relayfake.Refusal {
			return &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "PROBE_UNREACHABLE", Retry: true}
		},
	} {
		g := relayfake.New(t)
		g.OnComplete = refuse
		_, positions, err := uploadVia(t, g, data(8, 1))
		if !errors.Is(err, ErrNotAvailable) || len(positions) != 2 {
			t.Errorf("%s: UploadFile = %v, positions %v; want ErrNotAvailable and the manifest", name, err, positions)
		}
	}
}

// A replica holding other bytes at completion fails the upload as a direct
// completion does: ErrNotAvailable, with the manifest so far and the
// relayer's HASH_MISMATCH, made once. A chunk unlike its leaf is a refusal
// for good, as the direct path refuses one.
func TestUploadFileMismatchesAsTheDirectPath(t *testing.T) {
	f := relayfake.New(t)
	f.OnComplete = func(*relayfake.Upload) *relayfake.Refusal {
		return &relayfake.Refusal{Status: 409, Code: "FailedPrecondition", Reason: "HASH_MISMATCH"}
	}
	_, positions, err := uploadVia(t, f, data(8, 1))
	var e *Error
	if !errors.Is(err, ErrNotAvailable) || !errors.As(err, &e) || e.Reason != "HASH_MISMATCH" || len(positions) != 2 || strings.Count(calls(f), "complete") != 1 {
		t.Fatalf("UploadFile = %v, positions %v, calls %s; want ErrNotAvailable carrying HASH_MISMATCH, the manifest, one completion", err, positions, calls(f))
	}
	g := relayfake.New(t)
	g.OnPart = func(*relayfake.Upload, int, int) *relayfake.PartPlan {
		return &relayfake.PartPlan{Store: relayfake.Chunks(0), Refuse: &relayfake.Refusal{Status: 409, Code: "InvalidArgument", Reason: "CHUNK_MISMATCH"}}
	}
	if _, _, err := uploadVia(t, g, data(8, 1)); errors.Is(err, ErrNotAvailable) || !errors.As(err, &e) || e.Reason != "CHUNK_MISMATCH" || strings.Count(calls(g), "part") != 1 {
		t.Fatalf("UploadFile = %v, calls %s; want CHUNK_MISMATCH for good, the part sent once", err, calls(g))
	}
}

// An upload completed meanwhile, by a completion whose answer was lost or a
// racing call, is this upload completed, with its manifest, though the begin
// after it answers a dedup: a dedup is content stored before the upload.
func TestUploadFileCompletedMeanwhile(t *testing.T) {
	f := relayfake.New(t)
	f.OnComplete = func(u *relayfake.Upload) *relayfake.Refusal {
		u.Available = true
		return &relayfake.Refusal{Status: 409, Code: "FailedPrecondition", Reason: "NOT_PENDING"}
	}
	c := client(t, f.URL(), func(o *Options) { o.PartBytes = 8 })
	id, m, err := c.UploadFile(context.Background(), bytes.NewReader(data(16, 1)), 16)
	if err != nil || id != 1 || m.ChunkSize == 0 || m.Dedup || !slices.Equal(completedAt(f, id), []uint64{0, 1, 2, 3}) || !strings.HasSuffix(calls(f), "complete,begin") {
		t.Fatalf("UploadFile = %d, %+v, %v, calls %s; want the upload's manifest", id, m, err, calls(f))
	}
}

// A begin whose probe completes the upload, every chunk stored by parts
// whose answers did not say so, completes this upload: its manifest, not a
// dedup's.
func TestUploadFileCompletedByItsBegin(t *testing.T) {
	f := relayfake.New(t)
	stale := false
	f.OnPart = func(_ *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		if from != 2 || stale {
			return nil
		}
		stale = true
		return &relayfake.PartPlan{Refuse: &relayfake.Refusal{Status: 409, Code: "FailedPrecondition", Reason: "CAPABILITY_STALE"}}
	}
	c := client(t, f.URL(), func(o *Options) { o.PartBytes = 8 })
	id, m, err := c.UploadFile(context.Background(), bytes.NewReader(data(16, 1)), 16)
	if err != nil || id != 1 || m.ChunkSize == 0 || m.Dedup || calls(f) != "info,begin,part 0,part 2,begin" {
		t.Fatalf("UploadFile = %d, %+v, %v, calls %s; want the upload's manifest after the begin completed it", id, m, err, calls(f))
	}
}

// growing reads as b until it is armed, then as b and one byte more.
type growing struct {
	b     []byte
	armed atomic.Bool
}

func (g *growing) ReadAt(p []byte, off int64) (int, error) {
	b := g.b
	if g.armed.Load() {
		b = append(slices.Clone(b), 'x')
	}
	return bytes.NewReader(b).ReadAt(p, off)
}

// changing reads as b until it is armed, then as other bytes.
type changing struct {
	b     []byte
	armed atomic.Bool
}

func (c *changing) ReadAt(p []byte, off int64) (int, error) {
	n, err := bytes.NewReader(c.b).ReadAt(p, off)
	if c.armed.Load() {
		for i := range p[:n] {
			p[i] ^= 0xff
		}
	}
	return n, err
}

// A file changed since it was hashed fails before the changed chunk is sent;
// one grown, before it completes; one larger than the layout takes, before
// anything is hashed or begun; a refusal for good fails the upload with it.
func TestUploadFileFails(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	b := data(8, 1)
	src := &changing{b: b}
	f.OnBegin = func(*relayfake.Upload) { src.armed.Store(true) } // hashed by then
	if _, _, err := c.UploadFile(context.Background(), src, 8); err == nil || !strings.Contains(err.Error(), "changed since it was hashed") {
		t.Fatalf("changed file: %v", err)
	}
	if strings.Contains(calls(f), "part") {
		t.Fatalf("calls = %s, want no part sent", calls(f))
	}
	g := relayfake.New(t)
	grown := append(data(8, 2), 'x')
	if _, _, err := client(t, g.URL()).UploadFile(context.Background(), bytes.NewReader(grown), 8); err == nil || !strings.Contains(err.Error(), "more than the declared size") {
		t.Fatalf("grown file: %v", err)
	}
	gr := relayfake.New(t)
	growth := &growing{b: data(8, 3)}
	gr.OnBegin = func(*relayfake.Upload) { growth.armed.Store(true) } // hashed by then
	if _, _, err := client(t, gr.URL()).UploadFile(context.Background(), growth, 8); err == nil || !strings.Contains(err.Error(), "grew during the upload") || strings.Contains(calls(gr), "complete") {
		t.Fatalf("file grown after hashing: %v, calls %s", err, calls(gr))
	}
	cs := relayfake.New(t)
	cs.OnBegin = func(*relayfake.Upload) { cs.ChunkSize = 8 }
	if _, _, err := client(t, cs.URL()).UploadFile(context.Background(), bytes.NewReader(b), 8); err == nil || !strings.Contains(err.Error(), "cut at 8 bytes") {
		t.Fatalf("another chunk size at begin: %v", err)
	}
	h := relayfake.New(t)
	h.MaxFileSize = 7
	if _, _, err := client(t, h.URL()).UploadFile(context.Background(), bytes.NewReader(b), 8); err == nil || calls(h) != "info" {
		t.Fatalf("too large: %v, calls %s", err, calls(h))
	}
	k := relayfake.New(t)
	k.OnPart = func(*relayfake.Upload, int, int) *relayfake.PartPlan {
		return &relayfake.PartPlan{Store: relayfake.Chunks(0), Refuse: &relayfake.Refusal{Status: 402, Code: "FailedPrecondition", Reason: "ACCOUNT",
			AccountReason: "account_budget", ResetsAt: 1767225600, ConsoleURL: "https://console.example"}}
	}
	_, _, err := uploadVia(t, k, b)
	var e *Error
	if !errors.As(err, &e) || e.Reason != "ACCOUNT" || e.AccountReason != "account_budget" || e.ResetsAt != 1767225600 || e.ConsoleURL != "https://console.example" {
		t.Fatalf("refused: %v, want the relayer's account refusal with its reason, resets_at and console", err)
	}
	// The layout's refusal stays reachable, as from a direct call.
	r, ok := placement.RefusalOf(err)
	if !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT || r.GetAccountReason() != "account_budget" ||
		r.GetResetsAt() != 1767225600 || r.GetConsoleUrl() != "https://console.example" || status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("RefusalOf = %v, %v (code %v); want the account refusal under FailedPrecondition", r, ok, status.Code(err))
	}
}

// A begin, a part or an INCOMPLETE answer naming chunks the file does not
// have, or a begin cutting it into another number of chunks than its leaves,
// is the relayer's answer malformed: the upload fails, and never indexes its
// leaves by it.
func TestUploadFileRefusesChunksOutsideTheFile(t *testing.T) {
	for name, set := range map[string]func(f *relayfake.Relayer){
		"begin's missing past the end": func(f *relayfake.Relayer) {
			f.OnBegun = func(a *relaywire.Begun) { a.Missing = relaywire.ChunkRanges{{From: 0, To: 5}} }
		},
		"begin's missing reversed": func(f *relayfake.Relayer) {
			f.OnBegun = func(a *relaywire.Begun) { a.Missing = relaywire.ChunkRanges{{From: 1, To: 0}} }
		},
		"begin's chunks": func(f *relayfake.Relayer) {
			f.OnBegun = func(a *relaywire.Begun) { a.Chunks = 3 }
		},
		"a part's stored past the end": func(f *relayfake.Relayer) {
			f.OnWritten = func(w *relaywire.Written) { w.Stored = relaywire.ChunkRanges{{From: 0, To: 5}} }
		},
		"incomplete's missing past the end": func(f *relayfake.Relayer) {
			f.OnComplete = func(*relayfake.Upload) *relayfake.Refusal {
				return &relayfake.Refusal{Status: 409, Code: "FailedPrecondition", Reason: "INCOMPLETE", Missing: relaywire.ChunkRanges{{From: 1, To: 5}}}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := relayfake.New(t)
			set(f)
			if _, _, err := uploadVia(t, f, data(8, 1)); !errors.Is(err, ErrMalformedAnswer) {
				t.Fatalf("UploadFile = %v, want ErrMalformedAnswer", err)
			}
		})
	}
}

// A part's pause doubles from Backoff to MaxBackoff and stays there however
// often it is sent again: the doubling never overflows to no pause at all.
func TestPartBackoffCapped(t *testing.T) {
	o := Options{Backoff: 200 * time.Millisecond, MaxBackoff: 2 * time.Second}
	for tries, want := range map[int]time.Duration{0: 200 * time.Millisecond, 1: 400 * time.Millisecond, 3: 1600 * time.Millisecond,
		4: 2 * time.Second, 35: 2 * time.Second, 36: 2 * time.Second, 64: 2 * time.Second, 1000: 2 * time.Second} {
		if got := o.backoff(tries); got != want {
			t.Errorf("backoff(%d) = %v, want %v", tries, got, want)
		}
	}
}

// A part failing in a way that may pass is sent again after its
// Retry-After, until parts have stored nothing for Options.Wait.
func TestUploadFileGivesUpOnAPartThatKeepsFailing(t *testing.T) {
	f := relayfake.New(t)
	var sent []time.Time
	f.OnPart = func(*relayfake.Upload, int, int) *relayfake.PartPlan {
		sent = append(sent, time.Now())
		return &relayfake.PartPlan{Store: relayfake.Chunks(0), Refuse: &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "AT_CAPACITY", Retry: true, RetryAfter: 1}}
	}
	_, _, err := uploadVia(t, f, data(8, 1), func(o *Options) { o.Wait = 1500 * time.Millisecond })
	var e *Error
	if !errors.As(err, &e) || e.Reason != "AT_CAPACITY" || len(sent) != 2 || sent[1].Sub(sent[0]) < time.Second {
		t.Fatalf("UploadFile = %v after %d parts; want AT_CAPACITY after two, a second apart", err, len(sent))
	}
}

// Upload uploads a file that must hash to the data hash given: bytes that
// hash otherwise are transfer.ErrChanged, refused before the begin, so
// nothing is signed or billed. Limits are the relayer's chunk size and
// largest file.
func TestUploadRefusesBytesOfAnotherHashBeforeBeginning(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	b := data(38, 1)
	sum, err := datahash.Compute(bytes.NewReader(b), int64(len(b)), 4)
	if err != nil {
		t.Fatal(err)
	}
	other := sum.DataHash
	other[0] ^= 1
	if err := c.Upload(context.Background(), bytes.NewReader(b), int64(len(b)), other[:]); !errors.Is(err, transfer.ErrChanged) {
		t.Fatalf("Upload against another hash = %v, want transfer.ErrChanged", err)
	}
	if got := calls(f); got != "info" {
		t.Fatalf("calls = %s, want nothing but /v1/info", got)
	}
	if err := c.Upload(context.Background(), bytes.NewReader(b), int64(len(b)), sum.DataHash[:]); err != nil || !f.Upload(1).Available {
		t.Fatalf("Upload = %v; want the file stored", err)
	}
	if chunkSize, maxFileSize, err := c.Limits(context.Background()); err != nil || chunkSize != 4 || maxFileSize != 1<<30 {
		t.Fatalf("Limits = %d, %d, %v; want the fake's 4 and 1 GiB", chunkSize, maxFileSize, err)
	}
}

// LB-30: UploadLabelled signs every call of the upload over its owner and
// label: the fake recovers the key's address from the begin's statement over
// both, and its parts and completion verify against the same. The same bytes
// unlabelled are another file.
func TestUploadLabelledSignsOwnerAndLabel(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL(), func(o *Options) { o.PartBytes = 8 })
	b := data(10, 3)
	const owner = "0193a8f0-6c1e-7a00-8000-00000000000a"
	id, err := c.UploadLabelled(context.Background(), owner, []byte("zg-kv"), bytes.NewReader(b), int64(len(b)))
	if err != nil || id != 1 {
		t.Fatalf("UploadLabelled = %d, %v; want file 1", id, err)
	}
	if got := calls(f); got != "info,begin,part 0,part 2,complete" {
		t.Fatalf("calls = %s", got)
	}
	u := f.Upload(1)
	if u.User != crypto.PubkeyToAddress(testKey(t).PublicKey) || u.Owner != owner || string(u.Label) != "zg-kv" || !u.Available {
		t.Fatalf("upload = %s's for %q labelled %q, available %v; want the key's for %s labelled zg-kv, available", u.User, u.Owner, u.Label, u.Available, owner)
	}
	if id, _, err := c.UploadFile(context.Background(), bytes.NewReader(b), int64(len(b))); err != nil || id != 2 {
		t.Fatalf("the same bytes unlabelled = file %d, %v; want file 2", id, err)
	}
}
