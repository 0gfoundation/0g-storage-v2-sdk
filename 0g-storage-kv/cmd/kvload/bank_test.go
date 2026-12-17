package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// The seed writes the accounts once, at -initial each, and a second seed
// reuses them; a run of other accounts on the stream is refused, naming
// what the stream holds.
func TestBankSeedsOnceAndReuses(t *testing.T) {
	i := kvexample.Start(t)
	l, _ := newTestLoad(t, i)
	for _, want := range []bool{true, false} {
		b := &bankLoad{load: l, n: 20, v: 100}
		if seeded, err := b.seed(context.Background()); err != nil || seeded != want {
			t.Fatalf("seed = %v, %v; want %v", seeded, err, want)
		}
	}
	lg, err := (&bankLoad{load: l}).read(context.Background(), l.clients[1], sdk.ScanOptions{Fresh: true})
	if err != nil || len(lg.keys) != 20 || lg.total != 2000 || lg.keys[19] != "acct/00000019" {
		t.Fatalf("the accounts: %+v, %v; want 20 summing to 2000", lg, err)
	}
	b := &bankLoad{load: l, n: 30, v: 100}
	if _, err := b.seed(context.Background()); err == nil || !strings.Contains(err.Error(), "20 accounts") {
		t.Fatalf("a seed of 30 accounts over 20 = %v, want a refusal naming the 20", err)
	}
}

type bankSummary struct {
	summary
	Final bankFinal `json:"final"`
}

// bankRun runs bank on i (twice over: two connections) with args after
// -instances and -stream, and returns its exit status, its summary and its
// report lines.
func bankRun(t *testing.T, i *kvexample.Instance, id string, args ...string) (int, bankSummary, string) {
	t.Helper()
	args = append([]string{"bank", "-insecure", "-instances", i.Addr() + "," + i.Addr(), "-stream", id}, args...)
	code, out, log := kvload(t, args...)
	var s bankSummary
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("kvload %v: exit %d, no summary: %v\n%s%s", args, code, err, out, log)
	}
	return code, s, log
}

// Transfers through two connections keep the total: every report line's
// check and the final one, every instance at one commit, hold it. A
// second run reuses the accounts.
func TestBankConservesTheTotal(t *testing.T) {
	i := kvexample.Start(t)
	id := stream(t, i, "bank")
	for run, seeded := range []bool{true, false} {
		code, s, log := bankRun(t, i, id, "-accounts", "20", "-initial", "100", "-workers", "4", "-duration", "2s", "-report", "500ms")
		if code != 0 || !s.OK || s.Commits == 0 || s.Checks == 0 {
			t.Fatalf("run %d: exit %d, %+v\n%s", run, code, s, log)
		}
		if f := s.Final; f.Seeded != seeded || f.Accounts != 20 || f.Total != 2000 || f.Commit == 0 {
			t.Fatalf("run %d: final %+v, want seeded %v and 20 accounts summing to 2000", run, f, seeded)
		}
		if !strings.Contains(log, "sum 2000 at ") {
			t.Errorf("run %d: no report line carries the check:\n%s", run, log)
		}
	}
}

// A transfer that only debits — the bank's one write, broken — is caught:
// the run exits 1 naming the violation.
func TestBankCatchesADebitOnlyTransfer(t *testing.T) {
	i := kvexample.Start(t)
	defer func(ok func(from, to, amount uint64) (uint64, uint64)) { transfer = ok }(transfer)
	transfer = func(from, to, amount uint64) (uint64, uint64) { return from - amount, to }
	// The report line's check finds it first; with no report before the
	// end, the final check does.
	for _, report := range []string{"300ms", "1m"} {
		code, s, log := bankRun(t, i, stream(t, i, "bank"+report), "-accounts", "10", "-initial", "100", "-workers", "2", "-duration", "1s", "-report", report)
		if code != 1 || s.OK || len(s.Violations) == 0 || !strings.Contains(log, "VIOLATION") {
			t.Fatalf("a debit-only transfer, -report %s: exit %d, %+v\n%s", report, code, s, log)
		}
	}
}
