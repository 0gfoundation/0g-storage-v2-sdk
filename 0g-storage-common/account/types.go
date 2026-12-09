package account

import (
	"encoding/json"
	"strings"
)

// The account service's answers, field for field as its encoders write them
// at 49551b2f (internal/productapi, internal/verdicts), so the tests decode
// the service's golden answers into them strictly and the fake, encoding with
// these types, answers in the same shapes. The client decodes answers
// leniently: a field the service adds later is ignored, never an error.

// Cursor is a position on the service's feed: an event's seq. A lookup,
// verdict or usage answer carries the cursor read before it.
type Cursor int64

// KeyInfo is a product key as a lookup answers it (keyBody). Revoked is set
// for a key revoked or expired, of a principal or account no longer active,
// or of a billing manager: never treat it as active.
type KeyInfo struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Kind      string   `json:"kind"`
	Purpose   string   `json:"purpose"`
	Products  []string `json:"products"`
	ExpiresAt int64    `json:"expires_at"`
	Revoked   bool     `json:"revoked"`
}

// Principal is a lookup's principal (principalBody): a member, with its user
// and role, or a service, with neither.
type Principal struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	UserID string `json:"user_id,omitempty"`
	Role   string `json:"role,omitempty"`
	Status string `json:"status"`
}

// Account is a lookup's account (accountBody). EmailBound is true while an
// owner or a billing manager of it holds an email login.
type Account struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	EmailBound bool   `json:"email_bound"`
}

// Bounds bound a quantity or a rate at the account, the principal and the key
// (boundsBody). A principal's bundle has no key: its key level is the
// platform's ceiling.
type Bounds struct {
	Account   int64 `json:"account"`
	Principal int64 `json:"principal"`
	Key       int64 `json:"key"`
}

// Suspension is an account's reclaim clock in the product while it is
// suspended (suspensionBody): unpaid since UnpaidSince, its data reclaimable
// from ReclaimAt.
type Suspension struct {
	UnpaidSince int64 `json:"unpaid_since"`
	ReclaimAt   int64 `json:"reclaim_at"`
}

// Scope is a scope a verdict counts (verdicts.Scope): its id and, when it is
// bounded, what is left in it, never below 0.
type Scope struct {
	ID         string `json:"id"`
	LeftMicros *int64 `json:"left_micros,omitempty"` // nil: unbounded
}

// Scopes are the scopes a verdict counts (verdicts.Scopes): the payer and the
// account always, the sponsorship when a sponsor pays, the principal and the
// key when they are the account's.
type Scopes struct {
	Payer       *Scope `json:"payer,omitempty"`
	Sponsorship *Scope `json:"sponsorship,omitempty"`
	Account     *Scope `json:"account,omitempty"`
	Principal   *Scope `json:"principal,omitempty"`
	Key         *Scope `json:"key,omitempty"`
}

// VerdictEntry names what a verdict is for (verdicts.Entry): an account, and
// its principal and key, "" for none.
type VerdictEntry struct {
	AccountID   string `json:"account_id"`
	PrincipalID string `json:"principal_id"`
	KeyID       string `json:"key_id"`
}

// Verdict is an entry's verdict in the product (verdicts.Verdict): serve,
// with an allowance, or stop, with a reason and, for a budget or a cap, when
// it lifts by itself; or, for an unknown account, its entry and Error alone.
type Verdict struct {
	VerdictEntry
	Product         string `json:"product"`
	Verdict         string `json:"verdict"` // VerdictServe | VerdictStop
	Reason          string `json:"reason,omitempty"`
	ResetsAt        int64  `json:"resets_at,omitempty"`
	PayerID         string `json:"payer_id"`
	LiveMicros      int64  `json:"live_micros"`
	RecurringMicros int64  `json:"recurring_micros"`
	AllowanceMicros int64  `json:"allowance_micros"`
	Scopes          Scopes `json:"scopes"`
	Error           string `json:"error,omitempty"` // "not_found" for an unknown account in POST /v1/verdicts
}

// MarshalJSON writes an unknown account's verdict as the service does
// (productapi verdictBody): its entry and "error" alone; any other verdict
// with every field above. A struct embedding a Verdict gets this method, and
// encodes as the verdict alone: name the field instead.
func (v Verdict) MarshalJSON() ([]byte, error) {
	if !v.Found() {
		return json.Marshal(struct {
			VerdictEntry
			Error string `json:"error"`
		}{v.VerdictEntry, v.Error})
	}
	type plain Verdict // its fields, without this method
	return json.Marshal(plain(v))
}

// Found says whether v is a verdict: false for an unknown account's.
func (v Verdict) Found() bool { return v.Error == "" }

// Stop says whether v stops new priced usage.
func (v Verdict) Stop() bool { return v.Verdict == VerdictStop }

// A verdict's verdict.
const (
	VerdictServe = "serve"
	VerdictStop  = "stop"
)

// Why a verdict stops, in precedence order.
const (
	ReasonClosed          = "closed"
	ReasonSponsorEnding   = "sponsor_ending"
	ReasonSponsorCap      = "sponsor_cap"
	ReasonPayConflict     = "pay_conflict"
	ReasonNoFunds         = "no_funds"
	ReasonAccountBudget   = "account_budget"
	ReasonPrincipalBudget = "principal_budget"
	ReasonKeyBudget       = "key_budget"
)

// Bundle is a lookup's answer for a key or a principal (bundleBody): its
// flags and bounds in the product, and its fresh verdict. Key is nil for a
// principal's bundle, Suspension while the account is not suspended.
type Bundle struct {
	Key        *KeyInfo          `json:"key,omitempty"`
	Principal  Principal         `json:"principal"`
	Account    Account           `json:"account"`
	Flags      map[string]bool   `json:"flags"`
	Limits     map[string]Bounds `json:"limits"`
	Verdict    Verdict           `json:"verdict"`
	Suspension *Suspension       `json:"suspension,omitempty"`
}

// Entry is an account lookup's answer for an account by itself, none of its
// principals acting (accountEntryBody): its flags at the account level, and
// its own verdict, of no principal and no key. The service also sends the
// account level's bounds, "limits", which storage does not read.
type Entry struct {
	Account    Account         `json:"account"`
	Flags      map[string]bool `json:"flags"`
	Verdict    Verdict         `json:"verdict"`
	Suspension *Suspension     `json:"suspension,omitempty"`
}

// Item is a usage item as storage reports it (itemBody, spec §8.1):
// storage sends no provider_id, provider_micros, request_ref or
// integrator_id. KeyID is set only for hot downloads, as held data has no
// key; AmountMicros is Round(QuantityMicros, RateMicros).
type Item struct {
	EventID        string `json:"event_id"`
	WindowStart    int64  `json:"window_start"`
	WindowEnd      int64  `json:"window_end"`
	AccountID      string `json:"account_id"`
	PrincipalID    string `json:"principal_id"`
	KeyID          string `json:"key_id,omitempty"`
	Resource       string `json:"resource"`
	SKU            string `json:"sku"`
	Unit           string `json:"unit"`
	QuantityMicros int64  `json:"quantity_micros"`
	RateMicros     int64  `json:"rate_micros"`
	AmountMicros   int64  `json:"amount_micros"`
}

// Outcome is what became of a reported item or a voided id (outcomeBody),
// with the reason for a rejection.
type Outcome struct {
	EventID string `json:"event_id"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

// A reported item's outcomes.
const (
	OutcomeApplied   = "applied"
	OutcomeDuplicate = "duplicate"
	OutcomeHeld      = "held"
	OutcomeCollision = "event_id_collision"
	OutcomeRejected  = "rejected"
)

// A voided id's outcomes.
const (
	OutcomeVoided   = "voided"
	OutcomeFrozen   = "frozen"
	OutcomeNotFound = "not_found"
)

// The twelve rejection reasons of usage.md.
const (
	ReasonBadItem        = "bad_item"
	ReasonEventIDTooLong = "event_id_too_long"
	ReasonOverflow       = "overflow"
	ReasonAmountMismatch = "amount_mismatch"
	ReasonOverProvider   = "over_provider"
	ReasonOverItemMax    = "over_item_max"
	ReasonCrossesDay     = "crosses_day"
	ReasonWindowTooLong  = "window_too_long"
	ReasonTooOld         = "too_old"
	ReasonInFuture       = "in_future"
	ReasonUnknownSKU     = "unknown_sku"
	ReasonUnknownAccount = "unknown_account"
)

// ReportAnswer is the answer to a usage report: an outcome per item, in
// order, and the fresh verdicts of the entries the items kept touched, with
// the cursor read before them. The service answers an empty list as [], never
// null, so whoever encodes one sets an empty slice.
type ReportAnswer struct {
	Outcomes []Outcome `json:"outcomes"`
	Verdicts []Verdict `json:"verdicts"`
	Cursor   Cursor    `json:"cursor"`
}

// ByEventID is a's outcomes keyed by their event ids in lowercase, as storage
// writes them.
func (a ReportAnswer) ByEventID() map[string]Outcome {
	out := make(map[string]Outcome, len(a.Outcomes))
	for _, o := range a.Outcomes {
		out[strings.ToLower(o.EventID)] = o
	}
	return out
}

// VoidAnswer is the answer to a void: an outcome per id, in order; [] for
// none, never null.
type VoidAnswer struct {
	Outcomes []Outcome `json:"outcomes"`
}

// Reclaim is a reclaim check's answer: whether an account's data in the
// product may be erased now.
type Reclaim string

// A reclaim check's answers: not_now when the payer's balance cannot be read
// afresh; try again later.
const (
	ReclaimYes    Reclaim = "yes"
	ReclaimNo     Reclaim = "no"
	ReclaimNotNow Reclaim = "not_now"
)

// errorBody is the "error" of every error answer, {"error":{"code","message"}}
// (httpapi errorDetail); a 410 cursor_gone carries "head" beside it.
type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// SuspensionEvent is a suspension event's reclaim clock (verdicts.Suspension):
// the account's in the product, both times 0 once it cleared.
type SuspensionEvent struct {
	AccountID   string `json:"account_id"`
	Product     string `json:"product"`
	UnpaidSince int64  `json:"unpaid_since"`
	ReclaimAt   int64  `json:"reclaim_at"`
}

// Event is a feed event (eventBody): what changed, by kind and id, at a unix
// time. A verdict event carries the verdict as it turned, a suspension event
// the account's clock.
type Event struct {
	Seq        Cursor           `json:"seq"`
	Kind       string           `json:"kind"`
	ID         string           `json:"id"`
	At         int64            `json:"at"`
	Verdict    *Verdict         `json:"verdict,omitempty"`
	Suspension *SuspensionEvent `json:"suspension,omitempty"`
}

// The kinds of feed events. A key, principal or account event's id is that
// key's, principal's or account's; a product event's is the product's name;
// a verdict or a suspension event's is its account's.
const (
	KindKey        = "key"
	KindPrincipal  = "principal"
	KindAccount    = "account"
	KindProduct    = "product"
	KindVerdict    = "verdict"
	KindSuspension = "suspension"
)

// A product key's scopes (registry.Scope*), the routes it may call: the feed
// with lookup or sessions; lookups, verdicts and reclaim checks with lookup;
// usage reports and voids with usage.
const (
	ScopeLookup   = "lookup"
	ScopeUsage    = "usage"
	ScopeSessions = "sessions"
)

// CanonicalID is s, an account service id (an account's, a principal's or a
// key's: a UUID), in its lowercase 36-character form, as the service writes
// it; ok is false when s is no UUID in that form, in either case. The one
// rule for an id a request names: the layout stores ids so, and a client
// checks one by it before sending.
func CanonicalID(s string) (id string, ok bool) {
	if len(s) != 36 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return "", false
			}
		case !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'):
			return "", false
		}
	}
	return strings.ToLower(s), true
}
