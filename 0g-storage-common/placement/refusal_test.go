package placement_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/rpcdetail"
)

// V-11, V-17, RM-48: RefusalOf reads the Refusal Refuse put in a status, under
// any code and through %w wrapping, with the code and message kept.
func TestRefusalOfReadsWhatRefuseBuilt(t *testing.T) {
	for _, code := range []codes.Code{codes.ResourceExhausted, codes.NotFound, codes.FailedPrecondition,
		codes.PermissionDenied, codes.Unavailable} {
		err := placement.Refuse(code, layoutv1.RefusalReason_REFUSAL_REASON_PENDING_CAP, "placement: too many pending files")
		for _, e := range []error{err, fmt.Errorf("placement: NextTokens: %w", err)} {
			r, ok := placement.RefusalOf(e)
			if !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_PENDING_CAP || r.GetRetry() {
				t.Errorf("%v: RefusalOf = %v, %v; want PENDING_CAP, no retry", code, r, ok)
			}
		}
		if status.Code(err) != code || status.Convert(err).Message() != "placement: too many pending files" {
			t.Errorf("Refuse(%v) = %v; want its code and message", code, err)
		}
	}
}

// V-11: a status without a Refusal, or an error that is no status, carries
// none.
func TestRefusalOfFindsNoneWithoutOne(t *testing.T) {
	for name, err := range map[string]error{
		"a bare status": status.Error(codes.FailedPrecondition, "reconfiguration in progress"),
		"not a status":  errors.New("refused"),
		"no error":      nil,
		"a node's refusal": rpcdetail.Status(codes.ResourceExhausted, "busy",
			&storagev1.Refusal{Reason: storagev1.RefusalReason_REFUSAL_REASON_NODE_BUSY, Retry: true}),
	} {
		if r, ok := placement.RefusalOf(err); ok {
			t.Errorf("%s: RefusalOf = %v; want none", name, r)
		}
	}
}

// V-17, RM-35: Refuse sets retry by the one rule: a reconfiguration in
// progress, a stripe down, no hot node free and an owner's outside admissions
// busy clear with no one acting; every other reason — one this build does not
// know included — waits on the caller, an account's owner or the operator.
func TestRefuseSetsRetryByTheRule(t *testing.T) {
	for _, v := range append(slices.Collect(maps.Keys(layoutv1.RefusalReason_name)), 99) {
		reason := layoutv1.RefusalReason(v)
		if reason == layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT {
			continue // RefuseAccount's alone: TestRefuseRefusesTheAccountReason
		}
		want := reason == layoutv1.RefusalReason_REFUSAL_REASON_RECONFIG_PENDING ||
			reason == layoutv1.RefusalReason_REFUSAL_REASON_STRIPE_DOWN ||
			reason == layoutv1.RefusalReason_REFUSAL_REASON_NO_HOT_NODE ||
			reason == layoutv1.RefusalReason_REFUSAL_REASON_HOT_BUSY
		r, ok := placement.RefusalOf(placement.Refuse(codes.FailedPrecondition, reason, "refused"))
		if !ok || r.GetReason() != reason || r.GetRetry() != want {
			t.Errorf("%v: Refusal = %v, %v; want retry %v", reason, r, ok, want)
		}
	}
}

// A visibility change signed out of order names the changed_at a re-sign must
// pass, so the SDK signs once more past it (private-reads-design.md §5.3); no
// other refusal carries one.
func TestRefuseMismatchCarriesChangedAt(t *testing.T) {
	err := placement.RefuseMismatch(1_766_000_600, "visibility: signed before the last change")
	r, ok := placement.RefusalOf(err)
	if !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_MISMATCH || r.GetRetry() ||
		r.GetChangedAt() != 1_766_000_600 || r.GetAccountReason() != "" {
		t.Fatalf("RefuseMismatch = %v, %v; want AUTHORIZATION_MISMATCH, no retry, changed_at 1766000600", r, ok)
	}
	if status.Code(err) != codes.PermissionDenied || status.Convert(err).Message() != "visibility: signed before the last change" {
		t.Fatalf("RefuseMismatch = %v; want PermissionDenied with its message", err)
	}
}

// GR-11: a grant's daily byte cap reached names when its day starts afresh,
// the next 00:00 UTC, and is not retried before then.
func TestRefuseGrantCapCarriesResetsAt(t *testing.T) {
	err := placement.RefuseGrantCap(1_800_057_600, "the upload grant's daily byte cap is reached")
	r, ok := placement.RefusalOf(err)
	if !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_UPLOAD_GRANT_CAP || r.GetRetry() ||
		r.GetResetsAt() != 1_800_057_600 || r.GetAccountReason() != "" || r.GetConsoleUrl() != "" {
		t.Fatalf("RefuseGrantCap = %v, %v; want UPLOAD_GRANT_CAP, no retry, resets_at 1800057600", r, ok)
	}
	if status.Code(err) != codes.ResourceExhausted || status.Convert(err).Message() != "the upload grant's daily byte cap is reached" {
		t.Fatalf("RefuseGrantCap = %v; want ResourceExhausted with its message", err)
	}
}

// An account refusal without its account reason and console would reach a
// client with nothing to act on, so Refuse will not build one: the account
// reason is RefuseAccount's alone, and asking Refuse for it is a programming
// error.
func TestRefuseRefusesTheAccountReason(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Refuse(REFUSAL_REASON_ACCOUNT) did not panic; want the account reason left to RefuseAccount")
		}
	}()
	_ = placement.Refuse(codes.FailedPrecondition, layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT, "refused")
}

// RefuseAccount builds a refusal on account grounds: REFUSAL_REASON_ACCOUNT
// carrying its account reason, resets_at and the console, under its code and
// message. Its retry is its own rule: the account service out of reach and a
// client's lookups past their rate clear with no one acting; a key's or an
// account's refusal, and a verdict's stop, wait on the owner or the key's
// holder.
func TestRefuseAccountCarriesItsReason(t *testing.T) {
	const console = "https://console.example"
	err := placement.RefuseAccount(codes.FailedPrecondition, "account_budget", 1767225600, console, "stopped: account_budget")
	r, ok := placement.RefusalOf(err)
	if !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT || r.GetAccountReason() != "account_budget" ||
		r.GetResetsAt() != 1767225600 || r.GetConsoleUrl() != console || r.GetRetry() {
		t.Errorf("RefusalOf = %v, %v; want ACCOUNT, account_budget, resets_at 1767225600, the console, no retry", r, ok)
	}
	if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != "stopped: account_budget" {
		t.Errorf("RefuseAccount = %v; want its code and message", err)
	}
	for _, c := range []struct {
		reason string
		code   codes.Code
		retry  bool
	}{
		{"account_unavailable", codes.Unavailable, true},
		{"lookup_rate", codes.Unavailable, true},
		{"key_unknown", codes.FailedPrecondition, false},
		{"key_revoked", codes.FailedPrecondition, false},
		{"key_not_storage", codes.FailedPrecondition, false},
		{"account_inactive", codes.FailedPrecondition, false},
		// The account service's verdict reasons, verbatim.
		{"closed", codes.FailedPrecondition, false},
		{"sponsor_ending", codes.FailedPrecondition, false},
		{"sponsor_cap", codes.FailedPrecondition, false},
		{"pay_conflict", codes.FailedPrecondition, false},
		{"no_funds", codes.FailedPrecondition, false},
		{"account_budget", codes.FailedPrecondition, false},
		{"principal_budget", codes.FailedPrecondition, false},
		{"key_budget", codes.FailedPrecondition, false},
		// Plan 4's admission: contention, a missing price and a rate past its
		// bound clear by themselves; the runway, the email and a flag off
		// wait on the owner.
		{"contention", codes.Aborted, true},
		{"no_price", codes.Unavailable, true},
		// Plan 6: an account being erased takes data again once the
		// erasure finishes.
		{"erasing", codes.Unavailable, true},
		{"limit_hot_tickets_per_minute", codes.ResourceExhausted, true},
		{"runway", codes.FailedPrecondition, false},
		{"email_required", codes.FailedPrecondition, false},
		{"limit_upload", codes.PermissionDenied, false},
	} {
		r, ok := placement.RefusalOf(placement.RefuseAccount(c.code, c.reason, 0, console, "refused: "+c.reason))
		if !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT || r.GetAccountReason() != c.reason ||
			r.GetConsoleUrl() != console || r.GetRetry() != c.retry {
			t.Errorf("%s: Refusal = %v, %v; want ACCOUNT, %s, the console, retry %v", c.reason, r, ok, c.reason, c.retry)
		}
	}
}

// RefuseEmail is the account refusal of an account with no email bound: a
// FailedPrecondition carrying email_required and the console, where an owner
// binds one; not retried.
func TestRefuseEmail(t *testing.T) {
	const console = "https://console.example/email"
	err := placement.RefuseEmail(console, "bind an email")
	r, ok := placement.RefusalOf(err)
	if !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT || r.GetAccountReason() != placement.AccountEmailRequired ||
		r.GetConsoleUrl() != console || r.GetRetry() {
		t.Errorf("RefusalOf = %v, %v; want ACCOUNT, email_required, the console, no retry", r, ok)
	}
	if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != "bind an email" {
		t.Errorf("RefuseEmail = %v; want FailedPrecondition and its message", err)
	}
}
