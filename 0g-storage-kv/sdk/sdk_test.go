package sdk_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// Q-11: Get at the applied commit, at a commit, fresh, and into a writer.
func TestClientGetAtACommitFreshAndToAWriter(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.otherPut("k", "one")
	g.otherPut("k", "two")
	if v, err := g.c.Get(ctx, g.s, []byte("k")); err != nil || v.Found {
		t.Fatalf("Get before any sync = %+v, %v; want nothing applied yet", v, err)
	}
	if v, err := g.c.Get(ctx, g.s, []byte("k"), sdk.Fresh()); err != nil || !v.Found || string(v.Value) != "two" || v.Version != 2 || v.At != 2 {
		t.Fatalf("Get(Fresh) = %+v, %v", v, err)
	}
	if v, err := g.c.Get(ctx, g.s, []byte("k"), sdk.At(1)); err != nil || string(v.Value) != "one" {
		t.Fatalf("Get(At 1) = %+v, %v", v, err)
	}
	var buf bytes.Buffer
	if m, err := g.c.GetTo(ctx, g.s, []byte("k"), &buf); err != nil || !m.Found || m.Size != 3 || buf.String() != "two" {
		t.Fatalf("GetTo = %+v, %q, %v", m, buf.String(), err)
	}
	if id := sdk.StreamID(common.HexToAddress(g.op), "s"); id != g.s || id != kvkeys.StreamID(common.HexToAddress(g.op), "s") {
		t.Fatal("StreamID is not the layout's stream id")
	}
}

// Q-11: the iterator pages at one snapshot: later commits never show in
// its later pages; a value beyond the inline limit is read at the scan's
// commit.
func TestTheIteratorPagesAtOneSnapshot(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	for i := range 5 {
		g.otherPut(fmt.Sprint("k", i), "v")
	}
	it := g.c.Scan(ctx, g.s, sdk.ScanOptions{PageSize: 2, Fresh: true})
	var keys []string
	for it.Next() {
		keys = append(keys, string(it.Entry().Key))
		if len(keys) == 1 {
			g.otherPut("k0b", "new")
			g.otherPut("k9", "new")
			if _, err := g.c.Get(ctx, g.s, []byte("x"), sdk.Fresh()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := it.Err(); err != nil || fmt.Sprint(keys) != "[k0 k1 k2 k3 k4]" {
		t.Fatalf("keys = %v, %v; want the 5 of the first page's snapshot", keys, err)
	}
	big := string(bytes.Repeat([]byte("b"), 100<<10))
	g.otherPut("zbig", big)
	it = g.c.Scan(ctx, g.s, sdk.ScanOptions{Prefix: []byte("zbig"), Fresh: true})
	if !it.Next() {
		t.Fatalf("no zbig: %v", it.Err())
	}
	if v, err := it.Value(); err != nil || string(v) != big {
		t.Fatalf("a value beyond the inline limit read %d bytes, %v", len(v), err)
	}
}

// failing is a writer that fails at once, as a full disk does.
type failing struct{ err error }

func (f failing) Write([]byte) (int, error) { return 0, f.err }

// Q-26: a GetTo whose writer fails ends its Get call, freeing the
// instance's read slot: past max_inflight_reads (256, the example's as
// zg_kv's) such calls on a value larger than a call buffers each return the
// writer's error, and a Get and a Scan after them are admitted.
func TestAGetToWhoseWriterFailsFreesItsReadSlot(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("big"), make([]byte, 8<<20))
	if _, err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	full := failing{errors.New("the disk is full")}
	for i := range 300 {
		if _, err := g.c.GetTo(ctx, g.s, []byte("big"), full); !errors.Is(err, full.err) {
			t.Fatalf("GetTo %d = %v, want the writer's error", i+1, err)
		}
	}
	if _, err := g.c.Get(ctx, g.s, []byte("k")); err != nil {
		t.Fatalf("a Get after them = %v", err)
	}
	if it := g.c.Scan(ctx, g.s, sdk.ScanOptions{}); !it.Next() || it.Err() != nil {
		t.Fatalf("a Scan after them = %v", it.Err())
	}
}

// Q-24: GetTo writes every part's data, the first part's included, and a
// value whose bytes received differ from its size is an error naming both,
// after writing what came (the proxy moves the first data part into the
// metadata part, drops the last part, or doubles one).
func TestGetToWritesEveryPartAndHoldsTheSize(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	value := bytes.Repeat([]byte("v"), 2*kvlimits.MaxPartSize+10)
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("k"), value)
	if _, err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	g.rec.RewriteNextGet(func(parts []*kvinstancev1.GetPart) []*kvinstancev1.GetPart {
		parts[0].Data = parts[1].Data
		return append(parts[:1], parts[2:]...)
	})
	var buf bytes.Buffer
	if m, err := g.c.GetTo(ctx, g.s, []byte("k"), &buf); err != nil || !bytes.Equal(buf.Bytes(), value) {
		t.Fatalf("GetTo with data in its first part = %+v, %d bytes, %v", m, buf.Len(), err)
	}
	for _, c := range []struct {
		name    string
		rewrite func([]*kvinstancev1.GetPart) []*kvinstancev1.GetPart
	}{
		{"the last part dropped", func(p []*kvinstancev1.GetPart) []*kvinstancev1.GetPart { return p[:len(p)-1] }},
		{"a part doubled", func(p []*kvinstancev1.GetPart) []*kvinstancev1.GetPart { return append(p, p[len(p)-1]) }},
	} {
		g.rec.RewriteNextGet(c.rewrite)
		buf.Reset()
		_, err := g.c.GetTo(ctx, g.s, []byte("k"), &buf)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprint(len(value))) || !strings.Contains(err.Error(), fmt.Sprint(buf.Len())) {
			t.Fatalf("%s: GetTo = %v after %d bytes; want an error naming both sizes", c.name, err, buf.Len())
		}
	}
}
