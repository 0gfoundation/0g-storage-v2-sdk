package sdk_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// Q-21: a rewrite of the next Commit's events reaches the SDK as
// rewritten, and so does a rewrite of the next Get's parts.
func TestTheProxyRewritesWhatTheInstanceSent(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.rec.RewriteNextCommit(func(ev *kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent {
		if r := ev.GetReply(); r != nil {
			r.Commit = 42
		}
		return ev
	})
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("k"), []byte("v"))
	if n, err := tx.Commit(ctx); err != nil || n != 42 {
		t.Fatalf("Commit = %d, %v; want the rewritten 42", n, err)
	}
	g.rec.RewriteNextGet(func(parts []*kvinstancev1.GetPart) []*kvinstancev1.GetPart {
		for _, p := range parts {
			p.Data = bytes.ReplaceAll(p.Data, []byte("v"), []byte("w"))
		}
		return parts
	})
	if v, err := g.c.Get(ctx, g.s, []byte("k")); err != nil || string(v.Value) != "w" {
		t.Fatalf("Get = %+v, %v; want the rewritten w", v, err)
	}
	if v, err := g.c.Get(ctx, g.s, []byte("k")); err != nil || string(v.Value) != "v" {
		t.Fatalf("the next Get = %+v, %v; want the instance's v", v, err)
	}
}

// Q-21: a call failed by FailNext reaches the SDK with that status and
// never the instance: a Commit uploads and decides nothing, a GrantWriter
// changes no member, and the next call goes through.
func TestTheProxyFailsTheNextCallAsTheInstanceWould(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	busy := status.New(codes.ResourceExhausted, "sdktest: admission")
	g.rec.FailNext(kvinstancev1.Instance_Commit_FullMethodName, busy)
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("k"), []byte("v"))
	if _, err := tx.Commit(ctx); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("Commit = %v, want the proxy's ResourceExhausted", err)
	}
	if last := g.last(t); last != 0 {
		t.Fatalf("the failed Commit reached the instance: %d decided", last)
	}
	g.rec.FailNext(kvinstancev1.Instance_Begin_FullMethodName, status.New(codes.Unavailable, "sdktest: down"))
	if _, err := g.c.Begin(ctx); status.Code(err) != codes.Unavailable {
		t.Fatalf("Begin = %v, want the proxy's Unavailable", err)
	}
	if _, err := g.c.Begin(ctx); err != nil {
		t.Fatalf("the next Begin = %v", err)
	}
	g.rec.FailNext(kvinstancev1.Instance_GrantWriter_FullMethodName, status.New(codes.Unavailable, "sdktest: down"))
	if _, err := g.c.GrantWriter(ctx, g.s, other); status.Code(err) != codes.Unavailable {
		t.Fatalf("GrantWriter = %v, want the proxy's Unavailable", err)
	}
	if info, err := g.c.GetStream(ctx, g.s); err != nil || slices.Contains(info.GetWriters(), other) {
		t.Fatalf("GetStream = %v, %v: the failed GrantWriter reached the instance", info, err)
	}
	g.ended(t)
}

// Q-21: OnNextAck's function runs once the SDK read uploaded and before
// the instance gets the ack: no Commit attempt has been made while it runs
// (a fresh Begin's number is unchanged), and a commit it lands meets the
// transaction at the layout, after the pre-check.
func TestTheProxyActsBetweenTheUploadAndTheAck(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	g.otherPut("k", "1")
	g.sync(t)
	tx, _ := g.c.Begin(ctx)
	if _, err := tx.Get(ctx, g.s, []byte("k")); err != nil {
		t.Fatal(err)
	}
	tx.Put(g.s, []byte("j"), []byte("x"))
	ran := 0
	g.rec.OnNextAck(func() {
		ran++
		if last := g.last(t); last != 1 {
			t.Errorf("the layout decided %d before the ack", last)
		}
		g.otherPut("k", "2")
	})
	_, err := tx.Commit(ctx)
	var abort *sdk.AbortError
	if ran != 1 || !errors.As(err, &abort) || abort.Outcome != kvv1.Outcome_OUTCOME_CONFLICT || abort.Commit != 2 || abort.Detail == "pre-check" {
		t.Fatalf("Commit = %v after the hook ran %d times; want the layout's conflict with 2", err, ran)
	}
}
