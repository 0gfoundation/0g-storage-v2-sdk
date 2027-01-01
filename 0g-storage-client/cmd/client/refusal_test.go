package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
)

const console = "https://console.example"

var until = time.Unix(1_800_086_400, 0)

// randomFile writes n random bytes to a temporary file and returns its path.
func randomFile(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// sameRefusal reports whether a and b name the same reason, reset and
// console, the reset compared as an instant.
func sameRefusal(a, b refusal) bool {
	return a.Reason == b.Reason && a.ResetsAt.Equal(b.ResetsAt) && a.Console == b.Console
}

// Every account reason the layout or the account service names has its one
// line of what to do; a reason this client does not know has none.
func TestHintsForEveryReason(t *testing.T) {
	for _, c := range []struct {
		r    refusal
		want string
	}{
		{refusal{Reason: "closed"}, "the account is closed: it stores and serves nothing new"},
		{refusal{Reason: "sponsor_ending", Console: console}, "the sponsorship paying for the account is handing back, and funding the account lifts nothing until it ends: an owner or billing manager leaves the sponsorship at https://console.example"},
		{refusal{Reason: "sponsor_ending"}, "the sponsorship paying for the account is handing back, and funding the account lifts nothing until it ends: an owner or billing manager leaves the sponsorship in the 0G account console"},
		{refusal{Reason: "sponsor_cap", ResetsAt: until}, "the sponsor's cap for the account is spent until 2027-01-16T08:00:00Z"},
		{refusal{Reason: "pay_conflict"}, "Pay has not linked the paying account: its data is kept, and nothing new is admitted until Pay settles it"},
		{refusal{Reason: "no_funds", Console: console}, "the paying account has no funds left: an owner or billing manager tops it up at https://console.example"},
		{refusal{Reason: "no_funds"}, "the paying account has no funds left: an owner or billing manager tops it up in the 0G account console"},
		{refusal{Reason: "account_budget", Console: console}, "the account budget is spent: an owner or billing manager can raise it at https://console.example"},
		{refusal{Reason: "account_budget", ResetsAt: until}, "the account budget is spent until 2027-01-16T08:00:00Z: an owner or billing manager can raise it in the 0G account console"},
		{refusal{Reason: "principal_budget", ResetsAt: until, Console: console}, "the principal budget is spent until 2027-01-16T08:00:00Z: an owner or billing manager can raise it at https://console.example"},
		{refusal{Reason: "key_budget", ResetsAt: until}, "the key budget is spent until 2027-01-16T08:00:00Z: the key's principal, an owner or admin can raise it in the 0G account console"},
		{refusal{Reason: "key_budget", Console: console}, "the key budget is spent: the key's principal, an owner or admin can raise it at https://console.example"},
		{refusal{Reason: "email_required", Console: console + "/email"}, "the account needs an email before it holds data: add one at https://console.example/email"},
		{refusal{Reason: "limit_upload", Console: console}, "the account's upload limit stops this: an owner or admin can change it at https://console.example"},
		{refusal{Reason: "runway", Console: console}, "the paying account does not cover the runway kept for what it would hold: top it up at https://console.example"},
		{refusal{Reason: "key_unknown", Console: console}, "the account service does not know this key: register one with client register"},
		{refusal{Reason: "key_revoked", Console: console}, "the key is revoked or has expired: register another with client register"},
		{refusal{Reason: "key_not_storage", Console: console}, "the key is not a storage key: register one with client register"},
		{refusal{Reason: "account_inactive", Console: console}, "the account, or your principal in it, is not active"},
		{refusal{Reason: "account_unavailable", Console: console}, "the account service cannot be reached just now: try again shortly"},
		{refusal{Reason: "lookup_rate", Console: console}, "too many requests with unknown keys from this address: try again in a minute"},
		{refusal{Reason: "no_price", Console: console}, "storage has no price recorded yet: try again shortly"},
		{refusal{Reason: "contention", Console: console}, "the account is busy with another request: try again"},
		{refusal{Reason: "erasing", Console: console}, "the account's data is being erased: try again once it is done"},
		{refusal{Reason: "something_new", Console: console}, ""},
	} {
		if got := hint(c.r); got != c.want {
			t.Errorf("hint(%+v) = %q, want %q", c.r, got, c.want)
		}
	}
}

// An account refusal reads the same from the layout's gRPC status and from
// a relayer's answer, wrapped or not; any other error is none.
func TestAccountRefusalBothPaths(t *testing.T) {
	budget := placement.RefuseAccount(codes.FailedPrecondition, "key_budget", 1_800_086_400, console, "stopped: key_budget")
	email := refusal{Reason: "email_required", Console: console + "/email"}

	f := relayfake.New(t)
	f.StandingRefuse = &relayfake.Refusal{Status: 403, Code: "FailedPrecondition", Reason: "ACCOUNT",
		AccountReason: "email_required", ConsoleURL: console + "/email"}
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	rc, err := relayclient.New(f.URL(), key, relayfake.Domain, relayclient.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, serr := rc.Standing(t.Context())
	if serr == nil {
		t.Fatal("Standing succeeded; want the fake's refusal")
	}

	for name, c := range map[string]struct {
		err  error
		want refusal
		ok   bool
	}{
		"layout budget":   {budget, refusal{Reason: "key_budget", ResetsAt: until, Console: console}, true},
		"layout email":    {placement.RefuseEmail(console+"/email", "no email"), email, true},
		"relayer email":   {fmt.Errorf("balance: %w", serr), email, true},
		"not an account":  {status.Error(codes.Unavailable, "down"), refusal{}, false},
		"not a gRPC call": {errors.New("x"), refusal{}, false},
	} {
		got, ok := accountRefusal(c.err)
		if ok != c.ok || !sameRefusal(got, c.want) {
			t.Errorf("%s: accountRefusal = %+v, %v; want %+v, %v", name, got, ok, c.want, c.ok)
		}
	}

	want := "client: delete: the key budget is spent until 2027-01-16T08:00:00Z: the key's principal, an owner or admin can raise it at https://console.example\n"
	if got := hintLine("delete", budget); got != want {
		t.Errorf("hintLine = %q, want %q", got, want)
	}
	if got := hintLine("delete", errors.New("x")); got != "" {
		t.Errorf("hintLine of no refusal = %q, want none", got)
	}
}

// A relayed upload the account refuses exits 1 and, after its error, says
// what to do and where.
func TestARefusedRelayedUploadSaysWhatToDo(t *testing.T) {
	f := relayfake.New(t)
	f.OnComplete = func(*relayfake.Upload) *relayfake.Refusal {
		return &relayfake.Refusal{Status: 402, Code: "FailedPrecondition", Reason: "ACCOUNT",
			AccountReason: "no_funds", ConsoleURL: console}
	}
	k, _ := testKeyHex(t)
	args := append([]string{"-file", randomFile(t, 3000), "-user-key", keyFile(t, k, 0o600)}, relayerArgs(f)...)
	code, _, stderr := runVerb(upload, args...)
	want := "client: upload: the paying account has no funds left: an owner or billing manager tops it up at https://console.example\n"
	if code != 1 || !strings.Contains(stderr, want) {
		t.Fatalf("exit %d, stderr %q; want 1 and %q", code, stderr, want)
	}
}

// A failed download that is no account refusal names what to do, and no
// other path: no file the key or grant reads, which names both flags; an
// owner that cannot pay, naming the owner as the cause; a grant that does
// not open the file; a deployment without hot storage; no hot node to serve
// it. An object's missing piece, a delete's not-found and an unknown failure
// have no such hint.
func TestDownloadHints(t *testing.T) {
	for _, want := range []string{"-user-key", "-grant"} {
		if !strings.Contains(hintNotFound, want) {
			t.Errorf("hintNotFound %q does not name %s", hintNotFound, want)
		}
	}
	for _, want := range []string{"owner", "funds", "budget", "storage.hot", "standing"} {
		if !strings.Contains(hintOwnerCannotPay, want) {
			t.Errorf("hintOwnerCannotPay %q does not name %s", hintOwnerCannotPay, want)
		}
	}
	if !strings.Contains(hintReaderPays, "-user-key") {
		t.Errorf("hintReaderPays %q does not name -user-key", hintReaderPays)
	}
	notFound := &relayclient.Error{Status: 404, Code: "NotFound", Message: "not found"}
	for name, c := range map[string]struct {
		verb string
		err  error
		want string
	}{
		"not found":        {"download", fmt.Errorf("transfer: object 01: %w: %w", transfer.ErrNoSuchFile, notFound), hintNotFound},
		"no hot storage":   {"download", fmt.Errorf("x: %w", relayclient.ErrNoDownloads), hintNoDownloads},
		"no hot node":      {"download", fmt.Errorf("%w: %w", relayclient.ErrHotUnavailable, &relayclient.Error{Status: 503, Code: "Unavailable", Reason: "NO_HOT_NODE"}), hintNoHotNode},
		"owner cannot pay": {"download", fmt.Errorf("%w: %w", relayclient.ErrOwnerCannotPay, &relayclient.Error{Status: 402, Code: "FailedPrecondition", Reason: "OWNER_CANNOT_PAY"}), hintOwnerCannotPay},
		"bad grant":        {"download", fmt.Errorf("the grant is not this file's: %w", &relayclient.Error{Status: 401, Code: "PermissionDenied", Reason: "READ_GRANT_INVALID"}), hintBadGrant},
		"expired grant":    {"download", &relayclient.Error{Status: 401, Code: "PermissionDenied", Reason: "READ_GRANT_EXPIRED"}, hintBadGrant},
		"readers pay":      {"download", &relayclient.Error{Status: 401, Code: "Unauthenticated", Reason: "READER_PAYS"}, hintReaderPays},
		"a missing piece":  {"download", transfer.ErrPieceMissing{Index: 1, Pieces: 3}, ""},
		"a delete's":       {"delete", fmt.Errorf("x: %w", transfer.ErrNoSuchFile), ""},
		"unknown":          {"download", errors.New("x"), ""},
	} {
		want := ""
		if c.want != "" {
			want = "client: " + c.verb + ": " + c.want + "\n"
		}
		if got := hintLine(c.verb, c.err); got != want {
			t.Errorf("%s: hintLine = %q, want %q", name, got, want)
		}
	}
}
