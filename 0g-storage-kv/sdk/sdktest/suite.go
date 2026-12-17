// Package sdktest is the SDK's contract suite: what any instance must do for
// the SDK. Run against the Rust instance over its fakes (kvtest's example
// binary) in this stage, and against zg_kv in Stage 4.
package sdktest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// env is one case's instance: the SDK's client over a recording
// connection, and a stream the operator writes.
type env struct {
	rec *Recorder
	raw kvinstancev1.InstanceClient
	c   *sdk.Client
	s   [16]byte
}

// newEnv is a case's env over conn; at a guarded instance, s signs its
// client's calls and its raw ones.
func newEnv(t *testing.T, conn grpc.ClientConnInterface, s *Signer) *env {
	t.Helper()
	e := &env{rec: Recording(conn)}
	var opts []sdk.DialOption
	if s != nil {
		opts = append(opts, s.option())
		conn = s.conn(t, conn)
	}
	c, err := sdk.New(e.rec, opts...)
	if err != nil {
		t.Fatal(err)
	}
	e.c = c
	raw := kvinstancev1.NewInstanceClient(conn)
	e.raw = raw
	ctx := context.Background()
	info, err := raw.CreateStream(ctx, &kvinstancev1.CreateStreamRequest{Name: "s"})
	if err != nil {
		t.Fatal(err)
	}
	e.s = [16]byte(info.Stream)
	if _, err := raw.GrantWriter(ctx, &kvinstancev1.MemberRequest{Stream: e.s[:], PrincipalId: info.CreatorPrincipal}); err != nil {
		t.Fatal(err)
	}
	return e
}

// put commits key = value in one transaction and returns its number.
func (e *env) put(t *testing.T, key, value string) uint64 {
	t.Helper()
	tx, err := e.c.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tx.Put(e.s, []byte(key), []byte(value))
	n, err := tx.Commit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Run runs every case of the suite, each on an instance newInstance starts,
// an open one.
func Run(t *testing.T, newInstance func(t *testing.T) grpc.ClientConnInterface) {
	run(t, func(t *testing.T) (grpc.ClientConnInterface, *Signer) { return newInstance(t), nil })
}

func run(t *testing.T, newInstance func(t *testing.T) (grpc.ClientConnInterface, *Signer)) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			conn, s := newInstance(t)
			c.run(t, newEnv(t, conn, s))
		})
	}
}

var cases = []struct {
	name string
	run  func(t *testing.T, e *env)
}{
	{"ReadsItsOwnWritesFirst", readsItsOwnWritesFirst},
	{"CommitsOrAbortsWithItsReason", commitsOrAbortsWithItsReason},
	{"AnEmptyValueRoundTrips", anEmptyValueRoundTrips},
	{"RunTxnReRunsAConflictAfterTheConflictingCommit", reRunsAConflictAfterTheConflictingCommit},
	{"ATxnScanMergesItsWritesAndReadsOnlyWhatItReturns", aTxnScanMergesItsWrites},
	{"BulkLoadCommitsBatchesBlindly", bulkLoadCommitsBatchesBlindly},
	{"ReadsAtACommitFreshAndIntoAWriter", readsAtACommitFreshAndIntoAWriter},
	{"TheIteratorPagesAtOneSnapshot", theIteratorPagesAtOneSnapshot},
	{"TheIteratorCarriesOnPastEmptyPages", theIteratorCarriesOnPastEmptyPages},
	{"AnUnknownOutcomeResolvesToTheOriginalAnswer", anUnknownOutcomeResolvesToTheOriginalAnswer},
	{"AResolveDeclaresWhatItsFirstAttemptDid", aResolveDeclaresWhatItsFirstAttemptDid},
	{"ACallEndingBeforeTheAckCommitsNothing", aCallEndingBeforeTheAckCommitsNothing},
}

// Q-01: a transaction reads its own writes first, without adding them to
// its read set; a read of a stored key joins it once.
func readsItsOwnWritesFirst(t *testing.T, e *env) {
	ctx := context.Background()
	e.put(t, "stored", "x")
	tx, err := e.c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx.Put(e.s, []byte("k"), []byte("first"))
	tx.Put(e.s, []byte("k"), []byte("mine"))
	tx.Delete(e.s, []byte("gone"))
	tx.PutReader(e.s, []byte("r"), strings.NewReader("abc"), 3)
	if v, err := tx.Get(ctx, e.s, []byte("k")); err != nil || !v.Found || string(v.Value) != "mine" {
		t.Fatalf("Get of an own put = %+v, %v", v, err)
	}
	if v, err := tx.Get(ctx, e.s, []byte("gone")); err != nil || v.Found {
		t.Fatalf("Get of an own delete = %+v, %v", v, err)
	}
	if _, err := tx.Get(ctx, e.s, []byte("r")); err == nil {
		t.Fatal("Get of an own reader write read it")
	}
	for range 2 {
		if v, err := tx.Get(ctx, e.s, []byte("stored")); err != nil || string(v.Value) != "x" {
			t.Fatalf("Get of a stored key = %+v, %v", v, err)
		}
	}
	if _, err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	hs := e.rec.Headers()
	reads := hs[len(hs)-1].Reads
	if len(reads) != 1 || len(reads[0].Keys) != 1 || string(reads[0].Keys[0]) != "stored" {
		t.Fatalf("the Commit's reads %v; want stored, once", reads)
	}
	if v, _ := e.c.Get(ctx, e.s, []byte("r")); string(v.Value) != "abc" {
		t.Fatalf("r = %q", v.Value)
	}
}

// Q-07: Commit returns the commit number — values of any size, from a
// reader, deletes — or an abort error carrying the outcome, the conflict
// commit, its stream and key hash, and the detail.
func commitsOrAbortsWithItsReason(t *testing.T, e *env) {
	ctx := context.Background()
	first := e.put(t, "k", "1")
	big := bytes.Repeat([]byte("v"), 3<<20)
	tx, _ := e.c.Begin(ctx)
	tx.Put(e.s, []byte("big"), big)
	tx.PutReader(e.s, []byte("r"), strings.NewReader("abc"), 3)
	tx.Delete(e.s, []byte("k"))
	if n, err := tx.Commit(ctx); err != nil || n != first+1 {
		t.Fatalf("Commit = %d, %v; want %d", n, err, first+1)
	}
	if v, _ := e.c.Get(ctx, e.s, []byte("big")); !bytes.Equal(v.Value, big) {
		t.Fatalf("big read back %d bytes", len(v.Value))
	}
	if v, _ := e.c.Get(ctx, e.s, []byte("k")); v.Found {
		t.Fatal("k survived its delete")
	}
	tx, _ = e.c.Begin(ctx)
	if _, err := tx.Get(ctx, e.s, []byte("r")); err != nil {
		t.Fatal(err)
	}
	tx.Put(e.s, []byte("j"), []byte("x"))
	n := e.put(t, "r", "2")
	var abort *sdk.AbortError
	_, err := tx.Commit(ctx)
	if !errors.As(err, &abort) || abort.Outcome != kvv1.Outcome_OUTCOME_CONFLICT || abort.Commit != n {
		t.Fatalf("Commit = %v, want a conflict naming %d", err, n)
	}
	if abort.Stream != e.s || abort.Key != kvkeys.KeyHash([]byte("r")) || abort.Detail == "" {
		t.Fatalf("the abort names %x, %x, %q", abort.Stream, abort.Key, abort.Detail)
	}
}

// Q-19: an empty value round-trips: a put of zero bytes, then a Get and a
// scan read it as present and empty.
func anEmptyValueRoundTrips(t *testing.T, e *env) {
	ctx := context.Background()
	e.put(t, "e", "")
	if v, err := e.c.Get(ctx, e.s, []byte("e")); err != nil || !v.Found || v.Value == nil || len(v.Value) != 0 {
		t.Fatalf("Get of an empty value = %+v, %v", v, err)
	}
	it := e.c.Scan(ctx, e.s, sdk.ScanOptions{})
	if !it.Next() || string(it.Entry().Key) != "e" || it.Entry().Size != 0 {
		t.Fatalf("a scan = %+v, %v", it.Entry(), it.Err())
	}
	if v, err := it.Value(); err != nil || v == nil || len(v) != 0 {
		t.Fatalf("its value = %q, %v", v, err)
	}
}

// Q-03: RunTxn re-runs a conflict once the instance has applied the
// conflicting commit, and the re-run reads it.
func reRunsAConflictAfterTheConflictingCommit(t *testing.T, e *env) {
	ctx := context.Background()
	e.put(t, "k", "1")
	attempts := 0
	var theirs uint64
	n, err := e.c.RunTxn(ctx, func(tx *sdk.Txn) error {
		attempts++
		v, err := tx.Get(ctx, e.s, []byte("k"))
		if err != nil {
			return err
		}
		if attempts == 1 {
			theirs = e.put(t, "k", "2")
		}
		tx.Put(e.s, []byte("copy"), v.Value)
		return nil
	})
	if err != nil || attempts != 2 || n != theirs+1 {
		t.Fatalf("RunTxn = %d, %v after %d attempts; want %d after 2", n, err, attempts, theirs+1)
	}
	if v, _ := e.c.Get(ctx, e.s, []byte("copy")); string(v.Value) != "2" {
		t.Fatalf("the re-run copied %q, want the conflicting commit's 2", v.Value)
	}
}

// Q-02: a transaction's scan merges its buffered puts and deletes, and
// reads only what it returns: a limit of 2 asks for one page of no more
// than it needs, never draining the range.
func aTxnScanMergesItsWrites(t *testing.T, e *env) {
	ctx := context.Background()
	tx, _ := e.c.Begin(ctx)
	for _, k := range []string{"a", "b", "c", "d"} {
		tx.Put(e.s, []byte(k), []byte("old"))
	}
	for i := range 200 {
		tx.Put(e.s, fmt.Appendf(nil, "k%03d", i), []byte("v"))
	}
	if _, err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	tx, _ = e.c.Begin(ctx)
	tx.Delete(e.s, []byte("a"))
	tx.Put(e.s, []byte("b2"), []byte("new"))
	tx.Put(e.s, []byte("c"), []byte("new"))
	tx.Put(e.s, []byte("z"), []byte("out of range"))
	it := tx.Scan(ctx, e.s, sdk.ScanOptions{To: []byte("d")})
	var got []string
	for it.Next() {
		v, err := it.Value()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, string(it.Entry().Key)+"="+string(v))
	}
	if it.Err() != nil || strings.Join(got, ",") != "b=old,b2=new,c=new" {
		t.Fatalf("scan = %v, %v", got, it.Err())
	}
	got = nil
	for it = tx.Scan(ctx, e.s, sdk.ScanOptions{Reverse: true, Limit: 2}); it.Next(); {
		got = append(got, string(it.Entry().Key))
	}
	if fmt.Sprint(got) != "[z k199]" {
		t.Fatalf("reverse scan, limit 2 = %v", got)
	}
	tx.Delete(e.s, []byte("k001"))
	tx.Put(e.s, []byte("k000"), []byte("mine"))
	scans := len(e.rec.Scans())
	got = nil
	for it = tx.Scan(ctx, e.s, sdk.ScanOptions{Prefix: []byte("k"), Limit: 2}); it.Next(); {
		got = append(got, string(it.Entry().Key))
	}
	sent := e.rec.Scans()[scans:]
	if it.Err() != nil || fmt.Sprint(got) != "[k000 k002]" || len(sent) != 1 || sent[0].Limit > 3 {
		t.Fatalf("scan, limit 2 = %v, %v, with requests %v", got, it.Err(), sent)
	}
}

// Q-12: a bulk load of 2.5 batches makes 3 blind commits, and a reader's
// transaction committing mid-load does not abort it.
func bulkLoadCommitsBatchesBlindly(t *testing.T, e *env) {
	ctx := context.Background()
	n0 := e.put(t, "seed", "x")
	headers := len(e.rec.Headers())
	i := 0
	next := func() ([]byte, []byte, bool) {
		if i == 10 {
			return nil, nil, false
		}
		if i == 5 { // a reader of the stream commits mid-load
			if _, err := e.c.RunTxn(ctx, func(tx *sdk.Txn) error {
				for it := tx.Scan(ctx, e.s, sdk.ScanOptions{}); it.Next(); {
				}
				tx.Put(e.s, []byte("audit"), []byte("1"))
				return nil
			}); err != nil {
				t.Error(err)
			}
		}
		i++
		return fmt.Appendf(nil, "k%d", i-1), fmt.Appendf(nil, "v%d", i-1), true
	}
	last, err := e.c.BulkLoad(ctx, e.s, next, 4)
	st, serr := e.raw.Status(ctx, &kvinstancev1.StatusRequest{})
	if err != nil || serr != nil || last != n0+4 || st.Applied != last {
		t.Fatalf("BulkLoad = %d, %v at applied %v; want 3 batches and the reader's, %d", last, err, st, n0+4)
	}
	blind := 0
	for _, h := range e.rec.Headers()[headers:] {
		if len(h.Reads) == 0 {
			blind++
		}
	}
	if blind != 3 {
		t.Fatalf("%d blind Commits, want the 3 batches", blind)
	}
	for j := range 10 {
		if v, err := e.c.Get(ctx, e.s, fmt.Appendf(nil, "k%d", j), sdk.At(last)); err != nil || string(v.Value) != fmt.Sprint("v", j) {
			t.Fatalf("k%d = %q, %v", j, v.Value, err)
		}
	}
}

// Q-11: Get at the applied commit, at an older one, fresh, and into a
// writer.
func readsAtACommitFreshAndIntoAWriter(t *testing.T, e *env) {
	ctx := context.Background()
	one := e.put(t, "k", "one")
	two := e.put(t, "k", "two")
	if v, err := e.c.Get(ctx, e.s, []byte("k")); err != nil || string(v.Value) != "two" || v.Version != two || v.At < two {
		t.Fatalf("Get = %+v, %v", v, err)
	}
	if v, err := e.c.Get(ctx, e.s, []byte("k"), sdk.At(one)); err != nil || string(v.Value) != "one" || v.At != one {
		t.Fatalf("Get(At %d) = %+v, %v", one, v, err)
	}
	if v, err := e.c.Get(ctx, e.s, []byte("k"), sdk.Fresh()); err != nil || string(v.Value) != "two" {
		t.Fatalf("Get(Fresh) = %+v, %v", v, err)
	}
	var buf bytes.Buffer
	if m, err := e.c.GetTo(ctx, e.s, []byte("k"), &buf); err != nil || !m.Found || m.Size != 3 || buf.String() != "two" {
		t.Fatalf("GetTo = %+v, %q, %v", m, buf.String(), err)
	}
	if v, err := e.c.Get(ctx, e.s, []byte("never")); err != nil || v.Found || v.Version != 0 {
		t.Fatalf("Get of a key never written = %+v, %v", v, err)
	}
}

// Q-11: the iterator pages at one snapshot: commits made while it runs
// never show in its later pages; a value beyond the inline limit is read
// at the scan's commit.
func theIteratorPagesAtOneSnapshot(t *testing.T, e *env) {
	ctx := context.Background()
	for i := range 5 {
		e.put(t, fmt.Sprint("k", i), "v")
	}
	var keys []string
	it := e.c.Scan(ctx, e.s, sdk.ScanOptions{PageSize: 2})
	for it.Next() {
		keys = append(keys, string(it.Entry().Key))
		if len(keys) == 1 {
			e.put(t, "k0b", "new")
			e.put(t, "k9", "new")
		}
	}
	if err := it.Err(); err != nil || fmt.Sprint(keys) != "[k0 k1 k2 k3 k4]" {
		t.Fatalf("keys = %v, %v; want the 5 of the first page's snapshot", keys, err)
	}
	big := string(bytes.Repeat([]byte("b"), 100<<10))
	e.put(t, "zbig", big)
	it = e.c.Scan(ctx, e.s, sdk.ScanOptions{Prefix: []byte("zbig")})
	if !it.Next() {
		t.Fatalf("no zbig: %v", it.Err())
	}
	if v, err := it.Value(); err != nil || string(v) != big {
		t.Fatalf("a value beyond the inline limit read %d bytes, %v", len(v), err)
	}
}

// Q-11: the iterator carries on past pages that examined only deleted keys
// — empty, with a cursor, once a range holds more deleted keys than an
// instance examines per page (scan_examine_limit, 10,000 by default) —
// forward and reverse, never returning a key twice or skipping one: its
// first key comes after a page that returned none.
func theIteratorCarriesOnPastEmptyPages(t *testing.T, e *env) {
	ctx := context.Background()
	const deleted = 10_000
	i := 0
	keys := func() ([]byte, []byte, bool) {
		i++
		return fmt.Appendf(nil, "d%05d", i-1), []byte("v"), i <= deleted
	}
	if _, err := e.c.BulkLoad(ctx, e.s, keys, deleted/2); err != nil {
		t.Fatal(err)
	}
	for b := range 2 {
		tx, _ := e.c.Begin(ctx)
		for j := b * deleted / 2; j < (b+1)*deleted/2; j++ {
			tx.Delete(e.s, fmt.Appendf(nil, "d%05d", j))
		}
		if _, err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	e.put(t, "a", "v")
	e.put(t, "z", "v")
	for _, o := range []sdk.ScanOptions{{From: []byte("d")}, {To: []byte("e"), Reverse: true}} {
		var got []string
		scans := len(e.rec.Scans())
		it := e.c.Scan(ctx, e.s, o)
		for it.Next() {
			if pages := len(e.rec.Scans()) - scans; got == nil && pages < 2 {
				t.Fatalf("reverse %v: the first key came on page %d, want one after an empty page", o.Reverse, pages)
			}
			got = append(got, string(it.Entry().Key))
		}
		want := map[bool]string{false: "[z]", true: "[a]"}[o.Reverse]
		if it.Err() != nil || fmt.Sprint(got) != want {
			t.Fatalf("reverse %v: keys %v, %v; want %s past an empty page", o.Reverse, got, it.Err(), want)
		}
	}
}
