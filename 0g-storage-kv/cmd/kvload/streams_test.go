package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// sdkClient is an SDK client of i, unsigned, as an open instance takes.
func sdkClient(t *testing.T, i *kvexample.Instance) *sdk.Client {
	t.Helper()
	c, err := sdk.New(i.Conn())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// stream creates a stream named name through the tool and makes the
// instance's operator its writer; it returns the stream's id as printed.
// The grant goes through the SDK: kvtest's fake layout names a principal by
// its address, which grant refuses.
func stream(t *testing.T, i *kvexample.Instance, name string) string {
	t.Helper()
	id := strings.TrimSpace(mustKvload(t, "create-stream", "-insecure", "-instance", i.Addr(), "-name", name))
	s, err := parseStream(id)
	if err != nil {
		t.Fatalf("create-stream printed %q: %v", id, err)
	}
	if _, err := sdkClient(t, i).GrantWriter(context.Background(), s, operator(t, i)); err != nil {
		t.Fatalf("granting the operator: %v", err)
	}
	return id
}

// writerPrincipal is a principal's id, as the account service names it.
const writerPrincipal = "6f1c2a9e-3b4d-4e5f-8a7b-9c0d1e2f3a4b"

// create-stream prints the new stream's id; a second stream of one name
// fails naming AlreadyExists. grant makes a principal, named by its id, a
// writer.
func TestCreateStreamAndGrant(t *testing.T) {
	i := kvexample.Start(t)
	id := stream(t, i, "s")
	s, err := parseStream(id)
	if err != nil {
		t.Fatal(err)
	}
	out := mustKvload(t, "grant", "-insecure", "-instance", i.Addr(), "-stream", id, "-writer", writerPrincipal)
	if want := writerPrincipal + " writes " + id; strings.TrimSpace(out) != want {
		t.Fatalf("grant printed %q, want %q", out, want)
	}
	info, err := sdkClient(t, i).GetStream(context.Background(), s)
	if err != nil || !slices.Contains(info.GetWriters(), writerPrincipal) {
		t.Fatalf("GetStream = %v, %v; want %s among the writers", info, err, writerPrincipal)
	}
	if code, _, errOut := kvload(t, "create-stream", "-insecure", "-instance", i.Addr(), "-name", "s"); code != 1 || !strings.Contains(errOut, "AlreadyExists") {
		t.Fatalf("a second create-stream: exit %d, %q; want 1 naming AlreadyExists", code, errOut)
	}
}

// cap sets a writer's daily bytes or clears them; exactly one of
// -bytes-per-day and -clear, else a usage error.
func TestCap(t *testing.T) {
	i := kvexample.Start(t)
	id, w := stream(t, i, "s"), writerPrincipal
	s, err := parseStream(id)
	if err != nil {
		t.Fatal(err)
	}
	mustKvload(t, "grant", "-insecure", "-instance", i.Addr(), "-stream", id, "-writer", w)
	caps := func() []*kvv1.WriterCap {
		t.Helper()
		info, err := sdkClient(t, i).GetStream(context.Background(), s)
		if err != nil {
			t.Fatal(err)
		}
		return info.GetWriterCaps()
	}
	if out := mustKvload(t, "cap", "-insecure", "-instance", i.Addr(), "-stream", id, "-writer", w, "-bytes-per-day", "4096"); out != w+" may write 4096 bytes a day to "+id+"\n" {
		t.Fatalf("cap = %q", out)
	}
	if c := caps(); len(c) != 1 || c[0].GetPrincipalId() != w || c[0].GetMaxRecordBytesPerDay() != 4096 {
		t.Fatalf("caps after cap = %v, want %s at 4096", c, w)
	}
	if out := mustKvload(t, "cap", "-insecure", "-instance", i.Addr(), "-stream", id, "-writer", w, "-clear"); out != w+" writes "+id+" uncapped\n" {
		t.Fatalf("cap -clear = %q", out)
	}
	if c := caps(); len(c) != 0 {
		t.Fatalf("caps after cap -clear = %v, want none", c)
	}
	// A 0 cap admits none: a cap, unlike -clear.
	if out := mustKvload(t, "cap", "-insecure", "-instance", i.Addr(), "-stream", id, "-writer", w, "-bytes-per-day", "0"); out != w+" may write 0 bytes a day to "+id+"\n" {
		t.Fatalf("cap -bytes-per-day 0 = %q", out)
	}
	if c := caps(); len(c) != 1 || c[0].GetPrincipalId() != w || c[0].GetMaxRecordBytesPerDay() != 0 {
		t.Fatalf("caps after cap -bytes-per-day 0 = %v, want %s at 0", c, w)
	}
	if code, _, _ := kvload(t, "cap", "-insecure", "-instance", i.Addr(), "-stream", id, "-writer", w); code != exitUsage {
		t.Fatalf("cap with neither = %d, want %d", code, exitUsage)
	}
	if code, _, _ := kvload(t, "cap", "-insecure", "-instance", i.Addr(), "-stream", id, "-writer", w, "-bytes-per-day", "1", "-clear"); code != exitUsage {
		t.Fatalf("cap with both = %d, want %d", code, exitUsage)
	}
}

// drop drops the stream, the owner's call, and prints its id; the stream
// then reads dropped or NotFound, never another error. A stream the
// instance does not know fails.
func TestDrop(t *testing.T) {
	i := kvexample.Start(t)
	id := stream(t, i, "s")
	s, err := parseStream(id)
	if err != nil {
		t.Fatal(err)
	}
	if out := mustKvload(t, "drop", "-insecure", "-instance", i.Addr(), "-stream", id); out != "dropped "+id+"\n" {
		t.Fatalf("drop printed %q, want %q", out, "dropped "+id+"\n")
	}
	switch info, err := sdkClient(t, i).GetStream(context.Background(), s); {
	case err != nil && status.Code(err) != codes.NotFound:
		t.Fatalf("after drop, GetStream: %v; want the stream dropped or NotFound", err)
	case err == nil && info.GetState() != kvv1.StreamState_STREAM_STATE_DROPPED:
		t.Fatalf("after drop, GetStream = %v; want the stream dropped or NotFound", info)
	}
	if code, _, _ := kvload(t, "drop", "-insecure", "-instance", i.Addr(), "-stream", strings.Repeat("ee", 16)); code != exitFailed {
		t.Fatalf("dropping an unknown stream exited %d, want %d", code, exitFailed)
	}
}
