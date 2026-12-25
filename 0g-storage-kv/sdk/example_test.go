package sdk_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// exampleTimeout bounds each case against the example: a write waits for
// its outcome until its context ends, so a lost outcome fails the case
// instead of hanging it.
const exampleTimeout = 2 * time.Minute

// rig is the example with settle age 0, keys 10 (owner A), 11 (writer W)
// and 12 (stranger X) registered, A followed, A's upload grant to W, stream
// s created by A and W granted read and write; a client per key, each
// writing through the node.
type rig struct {
	i                       *kvexample.Instance
	ctx                     context.Context
	a, w, x                 sdk.AccountID
	owner, writer, stranger *sdk.Client
	s                       sdk.Stream
	created                 uint64 // s's CREATE position
}

func newRig(t *testing.T) *rig {
	t.Helper()
	i := kvexample.Start(t)
	ctx, cancel := context.WithTimeout(t.Context(), exampleTimeout)
	t.Cleanup(cancel)
	i.SettleAge(0)
	for k := byte(10); k <= 12; k++ {
		i.Register(k)
	}
	r := &rig{i: i, ctx: ctx, a: kvexample.Account(10), w: kvexample.Account(11), x: kvexample.Account(12)}
	i.Follow(r.a)
	i.GrantUpload(r.a, r.w)
	r.owner, r.writer, r.stranger = r.dial(t, 10, nil), r.dial(t, 11, nil), r.dial(t, 12, nil)
	r.s = r.owner.Stream(r.a, "s")
	c, err := r.owner.Create(ctx, r.s)
	must(t, err)
	r.created = c.Position
	_, err = r.owner.Grant(ctx, r.s, r.w, sdk.Write|sdk.Read)
	must(t, err)
	return r
}

// dial is a client of the example signing as key k, writing through up when
// set and through the node otherwise.
func (r *rig) dial(t *testing.T, k byte, up sdk.Uploader) *sdk.Client {
	t.Helper()
	c, err := sdk.Dial(r.ctx, r.i.Addr(), kvexample.Key(k), sdk.Options{
		Domain: r.i.Domain(), Insecure: true, Uploader: up, OutcomePoll: 10 * time.Millisecond,
	})
	must(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// scan is every entry of c's scan of r.s with opts.
func (r *rig) scan(t *testing.T, c *sdk.Client, opts sdk.ScanOptions) []sdk.Entry {
	t.Helper()
	it := c.Scan(r.ctx, r.s, opts)
	var es []sdk.Entry
	for it.Next() {
		es = append(es, it.Entry())
	}
	must(t, it.Err())
	return es
}

// GO-29, GO-37: a create, a put and a get through the node; a scan of 1200
// keys across pages, and with a limit.
func TestExampleWritesAndReads(t *testing.T) {
	r := newRig(t)
	info, err := r.owner.Info(r.ctx, r.s)
	must(t, err)
	if !info.Exists || info.CreatedAt != r.created || info.Public {
		t.Fatalf("Info = %+v, want existing, created at %d, not public", info, r.created)
	}

	p, err := r.owner.Put(r.ctx, r.s, []byte("k"), []byte("v"))
	must(t, err)
	if p.Position <= r.created || p.Outcome.Kind != sdk.KindCommitted {
		t.Fatalf("Put = %+v, want committed above %d", p, r.created)
	}
	v, err := r.owner.Get(r.ctx, r.s, []byte("k"), sdk.ReadOptions{})
	must(t, err)
	if !v.Found || v.Version != p.Position || v.Applied <= p.Position || string(v.Value) != "v" {
		t.Fatalf("Get = %+v, want v at version %d, applied above it", v, p.Position)
	}

	const n = 1200
	_, err = r.owner.Run(r.ctx, r.s, func(tx *sdk.Txn) error {
		for j := range n {
			tx.Put(fmt.Appendf(nil, "n%04d", j), fmt.Appendf(nil, "v%d", j))
		}
		return nil
	})
	must(t, err)
	es := r.scan(t, r.owner, sdk.ScanOptions{Prefix: []byte("n")})
	if len(es) != n {
		t.Fatalf("Scan yielded %d entries, want %d", len(es), n)
	}
	for j, e := range es {
		if want := fmt.Appendf(nil, "n%04d", j); !bytes.Equal(e.Key, want) || string(e.Value) != fmt.Sprintf("v%d", j) {
			t.Fatalf("entry %d = %q=%q, want %q", j, e.Key, e.Value, want)
		}
	}
	if es := r.scan(t, r.owner, sdk.ScanOptions{Prefix: []byte("n"), Limit: 10}); len(es) != 10 {
		t.Fatalf("Scan with Limit 10 yielded %d entries", len(es))
	}
}

// GO-36: the owner's Status after a write: complete through what it
// applied, waiting on nothing, nothing halted.
func TestExampleStatus(t *testing.T) {
	r := newRig(t)
	p, err := r.owner.Put(r.ctx, r.s, []byte("k"), []byte("v"))
	must(t, err)
	st, err := r.owner.Status(r.ctx, r.a)
	must(t, err)
	if st.Applied <= p.Position || st.CompleteThrough < st.Applied || st.WaitingOn != nil || len(st.Halted) != 0 || st.OwnerHalt != "" {
		t.Fatalf("Status = %+v, want applied above %d, complete through it, nothing waited on or halted", st, p.Position)
	}
}

// GO-30: a Run whose read is overwritten before it commits re-runs from a
// new read, so the conflicting write is kept.
func TestExampleRunReRunsOnConflict(t *testing.T) {
	r := newRig(t)
	_, err := r.owner.Put(r.ctx, r.s, []byte("k"), []byte("v"))
	must(t, err)
	var first []byte
	_, runs, err := r.conflictingRun(r.owner, func(read []byte) error {
		first = read
		_, err := r.writer.Put(r.ctx, r.s, []byte("k"), []byte("w"))
		return err
	})
	must(t, err)
	if runs != 2 || string(first) != "v" {
		t.Fatalf("fn ran %d times, first reading %q; want 2, first reading v", runs, first)
	}
	if v, err := r.owner.Get(r.ctx, r.s, []byte("k"), sdk.ReadOptions{}); err != nil || string(v.Value) != "wx" {
		t.Fatalf("Get k = %+v, %v; want wx", v, err)
	}
}

// conflictingRun runs on c a transaction appending x to k's value in r.s.
// Its first run calls overwrite with the value it read, before it writes,
// so that run's record conflicts when overwrite commits a write of k.
func (r *rig) conflictingRun(c *sdk.Client, overwrite func(read []byte) error) (res sdk.Result, runs int, err error) {
	res, err = c.Run(r.ctx, r.s, func(tx *sdk.Txn) error {
		runs++
		v, err := tx.Get([]byte("k"))
		if err != nil {
			return err
		}
		if runs == 1 {
			if err := overwrite(v.Value); err != nil {
				return err
			}
		}
		tx.Put([]byte("k"), append(v.Value, 'x'))
		return nil
	})
	return res, runs, err
}

// GO-31: a granted writer commits; a stranger is refused, sends no file,
// and sees neither the stream nor its outcomes; a missing stream is refused
// to its owner too; Status answers the owner alone.
func TestExampleRightsAndVisibility(t *testing.T) {
	r := newRig(t)
	w, err := r.writer.Put(r.ctx, r.s, []byte("k"), []byte("w"))
	must(t, err)

	files := len(r.i.Files(r.a))
	_, err = r.stranger.Put(r.ctx, r.s, []byte("k"), []byte("x"))
	assertRefused(t, "the stranger's Put", err)
	if got := len(r.i.Files(r.a)); got != files {
		t.Fatalf("the refused Put left %d files, want %d", got, files)
	}
	_, err = r.owner.Put(r.ctx, r.owner.Stream(r.a, "u"), []byte("k"), []byte("v"))
	assertRefused(t, "a Put to a stream never created", err)

	o, err := r.stranger.Outcome(r.ctx, r.s, w.Position)
	must(t, err)
	if o.Kind != sdk.KindNone {
		t.Fatalf("the stranger's Outcome of %d = %v, want none", w.Position, o.Kind)
	}
	if info, err := r.stranger.Info(r.ctx, r.s); err != nil || info.Exists {
		t.Fatalf("the stranger's Info = %+v, %v; want missing", info, err)
	}
	st, err := r.owner.Status(r.ctx, r.a)
	must(t, err)
	if st.Applied < w.Position+1 {
		t.Fatalf("the owner's Status applied %d, want at least %d", st.Applied, w.Position+1)
	}
	if _, err := r.stranger.Status(r.ctx, r.a); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("the stranger's Status: %v, want PermissionDenied", err)
	}
}

// assertRefused fails t unless err is the node's pre-check refusal.
func assertRefused(t *testing.T, what string, err error) {
	t.Helper()
	var ref *sdk.Refused
	if !errors.As(err, &ref) || ref.Kind != sdk.KindRefused {
		t.Fatalf("%s: %v, want *Refused{KindRefused}", what, err)
	}
}

// GO-32: a direct write through the example's storage commits at its file
// id − 1.
func TestExampleDirectWrites(t *testing.T) {
	r := newRig(t)
	up := &recorder{Uploader: r.i.Uploader(10, kvexample.Available)}
	direct := r.dial(t, 10, up)
	p, err := direct.Put(r.ctx, r.s, []byte("k2"), []byte("v2"))
	must(t, err)
	if ids := up.ids(); len(ids) != 1 || p.Position != ids[0]-1 {
		t.Fatalf("Put at %d from uploads %v, want one upload at file id %d", p.Position, ids, p.Position+1)
	}
	v, err := direct.Get(r.ctx, r.s, []byte("k2"), sdk.ReadOptions{})
	must(t, err)
	if !v.Found || v.Version != p.Position || string(v.Value) != "v2" {
		t.Fatalf("Get k2 = %+v, want v2 at version %d", v, p.Position)
	}
}

// GO-33: a record whose upload storage releases at the node's settle (no
// chunk written) reads none with the stream existing below it, a hole, so
// the SDK sends it again; the second upload commits, and the first is no
// file. Storage's state decides the release, never the test's timing.
func TestExampleReleasedRecordIsResent(t *testing.T) {
	r := newRig(t)
	up := &recorder{Uploader: r.i.Uploader(10, kvexample.ReleaseFirst)}
	direct := r.dial(t, 10, up)
	p, err := direct.Put(r.ctx, r.s, []byte("k3"), []byte("v3"))
	must(t, err)
	ids := up.ids()
	if len(ids) != 2 || p.Position != ids[1]-1 {
		t.Fatalf("Put at %d from uploads %v, want two uploads, committed at the second", p.Position, ids)
	}
	if files := r.i.Files(r.a); !slices.Contains(files, ids[1]) || slices.Contains(files, ids[0]) {
		t.Fatalf("Files = %v, want %d and not the released %d", files, ids[1], ids[0])
	}
}

// recorder is an Uploader recording the file ids of its uploads.
type recorder struct {
	sdk.Uploader
	mu       sync.Mutex
	uploaded []uint64
}

func (u *recorder) UploadLabelled(ctx context.Context, owner string, label []byte, r io.ReaderAt, size int64) (uint64, error) {
	id, err := u.Uploader.UploadLabelled(ctx, owner, label, r, size)
	if err == nil {
		u.mu.Lock()
		u.uploaded = append(u.uploaded, id)
		u.mu.Unlock()
	}
	return id, err
}

func (u *recorder) ids() []uint64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.uploaded)
}

// GO-34: a DROP through the node commits once, as one file, and the stream
// is missing until a later CREATE, which starts above the drop.
func TestExampleDropCommitsOnce(t *testing.T) {
	r := newRig(t)
	files := len(r.i.Files(r.a))
	d, err := r.owner.Drop(r.ctx, r.s)
	must(t, err)
	if d.Outcome.Kind != sdk.KindCommitted {
		t.Fatalf("Drop = %+v, want committed", d)
	}
	if got := len(r.i.Files(r.a)); got != files+1 {
		t.Fatalf("the Drop left %d files, want %d", got, files+1)
	}
	if info, err := r.owner.Info(r.ctx, r.s); err != nil || info.Exists {
		t.Fatalf("Info after the Drop = %+v, %v; want missing", info, err)
	}
	_, err = r.owner.Create(r.ctx, r.s)
	must(t, err)
	if info, err := r.owner.Info(r.ctx, r.s); err != nil || !info.Exists || info.CreatedAt <= d.Position {
		t.Fatalf("Info after the new Create = %+v, %v; want created above the drop at %d", info, err, d.Position)
	}
}

// GO-35: Deletable lists a denied record, a conflict record and a dropped
// incarnation's CREATE, never the DROP; Cleanup deletes exactly those and
// keeps the DROP's file.
func TestExampleCleanupKeepsTheDrop(t *testing.T) {
	r := newRig(t)
	_, err := r.owner.Revoke(r.ctx, r.s, r.w, sdk.Write)
	must(t, err)
	// Direct writes skip the node's pre-check, so the node stores their
	// denied and conflict outcomes.
	denied, err := r.dial(t, 11, r.i.Uploader(11, kvexample.Available)).Put(r.ctx, r.s, []byte("k"), []byte("w"))
	var ref *sdk.Refused
	if !errors.As(err, &ref) || ref.Kind != sdk.KindDenied || ref.Reason != sdk.ReasonNoWrite {
		t.Fatalf("the revoked writer's direct Put: %v, want denied no_write", err)
	}
	up := &recorder{Uploader: r.i.Uploader(10, kvexample.Available)}
	_, runs, err := r.conflictingRun(r.dial(t, 10, up), func([]byte) error {
		_, err := r.owner.Put(r.ctx, r.s, []byte("k"), []byte("v"))
		return err
	})
	must(t, err)
	if ids := up.ids(); runs != 2 || len(ids) != 2 {
		t.Fatalf("the direct Run ran %d times with uploads %v, want 2 of each", runs, ids)
	}
	conflict := up.ids()[0] - 1

	tStream := r.owner.Stream(r.a, "t")
	created, err := r.owner.Create(r.ctx, tStream)
	must(t, err)
	drop, err := r.owner.Drop(r.ctx, tStream)
	must(t, err)

	want := []uint64{denied.Position, conflict, created.Position}
	if got := deletablePositions(t, r); !slices.Equal(got, want) {
		t.Fatalf("Deletable = %v, want %v (denied, conflict, t's CREATE), not the DROP at %d", got, want, drop.Position)
	}
	n, err := r.dial(t, 10, r.i.Uploader(10, kvexample.Available)).Cleanup(r.ctx, r.a)
	must(t, err)
	if n != 3 {
		t.Fatalf("Cleanup deleted %d, want 3", n)
	}
	if files := r.i.Files(r.a); !slices.Contains(files, drop.Position+1) || slices.ContainsFunc(want, func(p uint64) bool { return slices.Contains(files, p+1) }) {
		t.Fatalf("Files after Cleanup = %v, want the DROP's %d and none of %v", files, drop.Position+1, want)
	}
	if got := deletablePositions(t, r); len(got) != 0 {
		t.Fatalf("Deletable after Cleanup = %v, want none", got)
	}
}

// deletablePositions are the positions the node lists as deletable for A.
func deletablePositions(t *testing.T, r *rig) []uint64 {
	t.Helper()
	ds, err := r.owner.Deletable(r.ctx, r.a)
	must(t, err)
	var ps []uint64
	for _, d := range ds {
		ps = append(ps, d.Position)
	}
	return ps
}
