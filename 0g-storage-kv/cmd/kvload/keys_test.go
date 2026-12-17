package main

import (
	"context"
	"strconv"
	"strings"
	"testing"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
)

// put prints its commit's number, and a fresh get the value; an absent
// key fails saying it was not found.
func TestStreamPutAndGet(t *testing.T) {
	i := kvexample.Start(t)
	id := stream(t, i, "smoke")
	at := strings.TrimSpace(mustKvload(t, "put", "-insecure", "-instance", i.Addr(), "-stream", id, "-key", "k", "-value", "hello"))
	if n, err := strconv.ParseUint(at, 10, 64); err != nil || n == 0 {
		t.Fatalf("put printed %q, want its commit number", at)
	}
	if got := mustKvload(t, "get", "-insecure", "-instance", i.Addr(), "-stream", "0x"+id, "-key", "k", "-fresh"); got != "hello\n" {
		t.Fatalf("get = %q, want hello", got)
	}
	if code, _, errOut := kvload(t, "get", "-insecure", "-instance", i.Addr(), "-stream", id, "-key", "absent"); code != 1 || !strings.Contains(errOut, "not found") {
		t.Fatalf("get of an absent key: exit %d, %q; want 1 saying not found", code, errOut)
	}
}

// A put whose reply never comes within -timeout settles its unknown
// outcome with the same record, never re-running it: one commit, whose
// number it prints.
func TestPutSettlesAnUnknownOutcome(t *testing.T) {
	i := kvexample.Start(t)
	id := stream(t, i, "s")
	i.HangReply()
	at := strings.TrimSpace(mustKvload(t, "put", "-insecure", "-instance", i.Addr(), "-stream", id, "-key", "k", "-value", "v", "-timeout", "2s"))
	b, err := kvinstancev1.NewInstanceClient(i.Conn()).Begin(context.Background(), &kvinstancev1.BeginRequest{Fresh: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := strconv.FormatUint(b.GetSnapshot(), 10); at != want {
		t.Fatalf("put printed %s, want the layout's last commit, %s: one commit, never re-run", at, want)
	}
}
