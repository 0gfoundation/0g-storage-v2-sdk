package sdk_test

import (
	"context"
	"testing"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk/sdktest"
)

// rig is an SDK client of the example instance — the Rust engine and
// kvserver over the Rust fakes — behind the proxy, with one stream the
// operator writes.
type rig struct {
	i   *kvexample.Instance
	rec *sdktest.Recorder
	c   *sdk.Client
	s   [16]byte
	op  string // the operator: the stream's creator
}

// newRig starts an example of its own for t and creates its stream.
func newRig(t *testing.T) *rig {
	t.Helper()
	g := &rig{i: kvexample.Start(t)}
	g.rec = sdktest.Recording(g.i.Conn())
	c, err := sdk.New(g.rec)
	if err != nil {
		t.Fatal(err)
	}
	g.c = c
	raw := kvinstancev1.NewInstanceClient(g.i.Conn())
	ctx := context.Background()
	info, err := raw.CreateStream(ctx, &kvinstancev1.CreateStreamRequest{Name: "s"})
	if err != nil {
		t.Fatal(err)
	}
	g.s, g.op = [16]byte(info.GetStream()), info.GetCreatorPrincipal()
	if _, err := raw.GrantWriter(ctx, &kvinstancev1.MemberRequest{Stream: g.s[:], PrincipalId: g.op}); err != nil {
		t.Fatal(err)
	}
	return g
}

// otherPut commits key = value as another committer at the layout (the
// example's put line); the instance applies it at its next sync. key and
// value are not empty.
func (g *rig) otherPut(key, value string) { g.i.Put(g.s, []byte(key), []byte(value)) }

// last is the layout's last commit number, as a fresh Begin reads it (the
// instance syncs to it): the count of decisions, since no control line
// counts them.
func (g *rig) last(t *testing.T) uint64 {
	t.Helper()
	b, err := kvinstancev1.NewInstanceClient(g.i.Conn()).Begin(context.Background(), &kvinstancev1.BeginRequest{Fresh: true})
	if err != nil {
		t.Fatal(err)
	}
	return b.GetSnapshot()
}
