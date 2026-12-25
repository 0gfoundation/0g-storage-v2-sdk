package placement

import (
	"google.golang.org/grpc/codes"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/rpcdetail"
)

// RefusalOf is the layout's refusal err carries, if any: the Refusal in its
// gRPC status details, read by rpcdetail.Of. The one decoder in Go.
func RefusalOf(err error) (*layoutv1.Refusal, bool) {
	return rpcdetail.Of[*layoutv1.Refusal](err)
}

// Refuse builds every reasoned refusal the layout sends but an account's
// (RefuseAccount): code and msg, and a Refusal whose retry is the one rule —
// true for a reconfiguration in progress, a stripe down, no hot node free and
// an owner's outside admissions busy alone, which clear with no one acting on
// the request. Refuse and RefuseAccount are
// the one encoder in Go, beside RefusalOf, on rpcdetail.Status: the layout
// builds every refusal through them, and the vector generator writes
// refusals.json with them.
// REFUSAL_REASON_ACCOUNT panics: an account refusal without its account
// reason and console leaves the client nothing to act on, so only
// RefuseAccount builds one.
func Refuse(code codes.Code, reason layoutv1.RefusalReason, msg string) error {
	if reason == layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT {
		panic("placement: an account refusal is built by RefuseAccount")
	}
	retry := reason == layoutv1.RefusalReason_REFUSAL_REASON_RECONFIG_PENDING ||
		reason == layoutv1.RefusalReason_REFUSAL_REASON_STRIPE_DOWN ||
		reason == layoutv1.RefusalReason_REFUSAL_REASON_NO_HOT_NODE ||
		reason == layoutv1.RefusalReason_REFUSAL_REASON_HOT_BUSY
	return rpcdetail.Status(code, msg, &layoutv1.Refusal{Reason: reason, Retry: retry})
}

// RefuseMismatch refuses a relayed visibility change that does not order
// after the file's last one: AUTHORIZATION_MISMATCH, PermissionDenied, not
// retried, carrying changedAt, max(the visibility row's changed_at, the
// file's submitted_at − 1), so one re-sign at max(now, changedAt + 1) passes
// (private-reads-design.md §5.3). The one refusal with a changed_at.
func RefuseMismatch(changedAt int64, msg string) error {
	return rpcdetail.Status(codes.PermissionDenied, msg, &layoutv1.Refusal{
		Reason:    layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_MISMATCH,
		ChangedAt: changedAt,
	})
}

// RefuseGrantCap refuses an upload under a grant whose daily byte cap it
// would pass: UPLOAD_GRANT_CAP, ResourceExhausted, not retried, carrying
// resetsAt, the next 00:00 UTC, when the cap's day starts afresh. The one
// refusal but an account's with a resets_at.
func RefuseGrantCap(resetsAt int64, msg string) error {
	return rpcdetail.Status(codes.ResourceExhausted, msg, &layoutv1.Refusal{
		Reason:   layoutv1.RefusalReason_REFUSAL_REASON_UPLOAD_GRANT_CAP,
		ResetsAt: resetsAt,
	})
}

// The account reasons the layout names itself, resolving a signing key
// (storage-accounts-design.md §6). A verdict's stop carries the account
// service's own reason instead, verbatim (account.ReasonNoFunds, …).
const (
	// AccountKeyUnknown: no key of the account service has the signer's
	// address.
	AccountKeyUnknown = "key_unknown"
	// AccountKeyRevoked: the signing key is revoked, or past its expires_at.
	AccountKeyRevoked = "key_revoked"
	// AccountKeyNotStorage: the signing key is not a product key naming
	// storage.
	AccountKeyNotStorage = "key_not_storage"
	// AccountInactive: the key's account or principal is not active.
	AccountInactive = "account_inactive"
	// AccountUnavailable: the account service is out of reach, for a key not
	// cached or one cached past [account] max_stale_secs. Retried.
	AccountUnavailable = "account_unavailable"
	// AccountLookupRate: the client's key lookups, every cache miss counted,
	// are past [account] miss_rate_per_ip. Retried.
	AccountLookupRate = "lookup_rate"
)

// The account reasons the layout names at admission, in its database
// (storage-accounts-design.md §10). A bundle's limit refuses as limit_<name>
// (limit_upload, limit_hot_tickets_per_minute, …), and a scope its
// unreported spend exhausts as the verdict's reason for it.
const (
	// AccountEmailRequired: [account] require_email is on and no owner or
	// billing manager of the account holds an email login.
	AccountEmailRequired = "email_required"
	// AccountRunway: the payer's balance does not cover the storage it pays
	// for, the growth included, for [billing] growth_runway_secs.
	AccountRunway = "runway"
	// AccountNoPrice: the layout has no price in effect for what it would
	// charge. Retried.
	AccountNoPrice = "no_price"
	// AccountContention: the admission lost its rows to another, a deadlock
	// or a lock wait past its bound. Retried.
	AccountContention = "contention"
	// AccountErasing: the account's data is being erased
	// (storage-accounts-design.md §11); it takes no new data until the
	// erasure finishes. Retried.
	AccountErasing = "erasing"
)

// accountHotTicketRate is the hot tickets' rate past its bound, the one limit
// that lifts within a minute by itself.
const accountHotTicketRate = "limit_hot_tickets_per_minute"

// RefuseAccount builds every refusal on account grounds: code and msg, and a
// Refusal of REFUSAL_REASON_ACCOUNT carrying reason (one of the account
// reasons above, a limit_<name>, or a verdict's), resetsAt and consoleURL
// ([account] console_url, on every account refusal, so the client knows
// where an owner acts). Its retry is its own rule: true for the account
// service out of reach, a client's lookups past their rate, an admission's
// contention, a missing price, an erasure under way and the hot tickets'
// rate past its bound alone, which clear unaided with no one acting on the
// request. resetsAt is
// when a refusal not retried lifts by itself, in Unix seconds (a budget's or
// a cap's next period); 0 on a retried one and on one only someone acting
// lifts.
func RefuseAccount(code codes.Code, reason string, resetsAt int64, consoleURL, msg string) error {
	retry := reason == AccountUnavailable || reason == AccountLookupRate ||
		reason == AccountContention || reason == AccountNoPrice || reason == AccountErasing || reason == accountHotTicketRate
	return rpcdetail.Status(code, msg, &layoutv1.Refusal{
		Reason:        layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT,
		Retry:         retry,
		AccountReason: reason,
		ResetsAt:      resetsAt,
		ConsoleUrl:    consoleURL,
	})
}

// RefuseEmail refuses an account with no email bound while [account]
// require_email is on: email_required, FailedPrecondition, with consoleURL,
// where an owner binds one.
func RefuseEmail(consoleURL, msg string) error {
	return RefuseAccount(codes.FailedPrecondition, AccountEmailRequired, 0, consoleURL, msg)
}
