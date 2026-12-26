package main

import (
	"encoding/hex"
	"strconv"
	"strings"
	"testing"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// GO-45: a put whose wait -timeout cuts short prints the record's position,
// which outcome asks later, and fails; the record is sent once.
func TestPendingPrintsThePosition(t *testing.T) {
	n := &fakenode.Node{
		Write: func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error) {
			return &kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_UPLOADED, Position: 100}, nil
		},
		Outcome: func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_PENDING, Applied: 99}, nil
		},
	}
	addr := fakenode.Start(t, n)
	code, out, errOut := kvload(t, append([]string{"put", "-insecure", "-node", addr, "-owner", owner10, "-name", "s",
		"-k", "k", "-value", "v", "-timeout", "100ms"}, keyFlags(t)...)...)
	if code != exitFailed || out != "pending 100\n" || errOut == "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1, pending 100 and the error", code, out, errOut)
	}
	if got := len(n.Records()); got != 1 {
		t.Fatalf("%d records sent, want 1", got)
	}
}

// GO-39, GO-45: the lines operators parse, each exactly: an outcome's kind,
// reason and entry index; status's applied, complete_through, waiting_on,
// halted, owner_halt and wait (K8: why the node waits on the owner); a refused put's kind, reason and entry index on
// stderr, exit 1.
func TestPrintedLines(t *testing.T) {
	sid := sdk.StreamID(kvexample.Account(10), "s")
	waiting := uint64(7)
	n := &fakenode.Node{
		Outcome: func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_DENIED, Reason: kvinstancev1.Reason_REASON_NO_WRITE, EntryIndex: 2, Applied: 9}, nil
		},
		Status: func(*kvinstancev1.StatusRequest) (*kvinstancev1.StatusReply, error) {
			return &kvinstancev1.StatusReply{Applied: 9, CompleteThrough: 9, WaitingOn: &waiting,
				Halted: []*kvinstancev1.HaltedStream{{Stream: sid[:], Position: 5}}, OwnerHalt: "x", Wait: "not_a_log_reader"}, nil
		},
	}
	addr := fakenode.Start(t, n)
	cmd := func(name string, args ...string) []string {
		return append(append([]string{name, "-insecure", "-node", addr, "-owner", owner10}, keyFlags(t)...), args...)
	}
	if out := mustKvload(t, cmd("outcome", "-name", "s", "-position", "100")...); out != "denied no_write 2\n" {
		t.Errorf("outcome printed %q", out)
	}
	want := "applied 9\ncomplete_through 9\nwaiting_on 7\nhalted " + hex.EncodeToString(sid[:]) + " 5\nowner_halt x\nwait not_a_log_reader\n"
	if out := mustKvload(t, cmd("status")...); out != want {
		t.Errorf("status printed %q, want %q", out, want)
	}

	for _, c := range []struct {
		reply *kvinstancev1.WriteReply
		says  string
	}{
		{&kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_REFUSED}, "kvload put: refused\n"},
		{&kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_INVALID, Reason: kvinstancev1.Reason_REASON_NO_WRITE, EntryIndex: 1},
			"kvload put: denied no_write 1\n"},
	} {
		w := fakenode.Start(t, &fakenode.Node{Write: func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error) { return c.reply, nil }})
		code, out, errOut := kvload(t, append([]string{"put", "-insecure", "-node", w, "-owner", owner10, "-name", "s", "-k", "k", "-value", "v"},
			keyFlags(t)...)...)
		if code != exitFailed || out != "" || errOut != c.says {
			t.Errorf("put against %v: exit %d, stdout %q, stderr %q; want 1 and %q", c.reply, code, out, errOut, c.says)
		}
	}
}

// GO-39: every command but cleanup against the example, signed by key 10
// under the example's domain.
func TestCommandsAgainstTheExample(t *testing.T) {
	i := kvexample.Start(t)
	i.SettleAge(0)
	i.Register(10)
	i.Follow(kvexample.Account(10))
	base := []string{"-insecure", "-node", i.Addr(), "-owner", owner10}
	base = append(base, signedBy(t, kvexample.Key(10), i.Domain())...)
	cmd := func(name string, args ...string) []string { return append(append([]string{name}, base...), args...) }

	p0, ok := committed(mustKvload(t, cmd("create", "-name", "s")...))
	if !ok {
		t.Fatal("create printed no committed position")
	}
	out := mustKvload(t, cmd("put", "-name", "s", "-k", "k", "-value", "v")...)
	p1, ok := committed(out)
	if !ok || p1 <= p0 {
		t.Fatalf("put printed %q; want committed above %d", out, p0)
	}
	if out := mustKvload(t, cmd("get", "-name", "s", "-k", "k")...); out != "v\n" {
		t.Fatalf("get printed %q, want v", out)
	}
	if code, _, errOut := kvload(t, cmd("get", "-name", "s", "-k", "nope")...); code != exitFailed || !strings.Contains(errOut, "not found at") {
		t.Fatalf("get of a missing key: exit %d, %q", code, errOut)
	}
	if out := mustKvload(t, cmd("outcome", "-name", "s", "-position", strconv.FormatUint(p1, 10))...); out != "committed\n" {
		t.Fatalf("outcome printed %q", out)
	}
	if out := mustKvload(t, cmd("status")...); !strings.HasPrefix(out, "applied ") {
		t.Fatalf("status printed %q", out)
	}
}

// committed is the position in out, a create's or a put's "committed <p>".
func committed(out string) (uint64, bool) {
	rest, ok := strings.CutPrefix(out, "committed ")
	if !ok {
		return 0, false
	}
	p, err := strconv.ParseUint(strings.TrimSuffix(rest, "\n"), 10, 64)
	return p, err == nil
}
