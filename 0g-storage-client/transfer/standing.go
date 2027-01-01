package transfer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Standing is a key's standing with the account service, as the layout
// answers it from its cached verdict (storage-accounts-design.md §13).
type Standing struct {
	// AccountID, PrincipalID and KeyID are the account service's ids of the
	// key's account, its principal and the key.
	AccountID, PrincipalID, KeyID string
	Verdict                       string    // "serve" or "stop"
	Reason                        string    // a stop's reason; "" for a serve
	ResetsAt                      time.Time // when a budget or cap stop lifts; zero for none
	// AllowanceMicros is the least remainder of the signer's budgets
	// (sponsorship cap, account, principal, key), in micro-USD, never the
	// payer's balance; nil when none bounds it (spec §13, S15).
	AllowanceMicros *int64
	// UnpaidSince and ReclaimAt are, while the account is unpaid, since when
	// and from when its data may be erased; both zero otherwise (spec §11).
	UnpaidSince, ReclaimAt time.Time
	// EmailBound is whether an owner or a billing manager of the account has
	// an email login: without one nobody is warned before ReclaimAt.
	EmailBound bool
	// Payer is the paying account's figures, for an owner of an account that
	// pays for itself alone; nil for anyone else (spec §13, S15).
	Payer *PayerStanding
}

// PayerStanding is the paying account's figures from the cached verdict
// (storage-accounts-design.md §13), in micro-USD.
type PayerStanding struct {
	PayerID string // the account service's id of the paying account
	// LiveMicros is its live balance, below 0 in debt (spec §15), and
	// RecurringMicros a day's cost of what it keeps.
	LiveMicros, RecurringMicros int64
	// RunwaySecs is how long LiveMicros lasts at RecurringMicros, as the
	// layout reckons it: 0 when the balance is not positive.
	RunwaySecs int64
	Lasts      bool // nothing recurs and the balance is positive: no end
}

// Check reports what makes s no standing: an empty account id, a verdict
// other than serve or stop, a stop without a reason or a serve with one, a
// reset before the Unix epoch, a negative allowance, data to be erased before
// it went unpaid, a payer's negative recurring cost or runway. A negative
// live balance is a standing: an owner in debt reads it (spec §15).
func (s Standing) Check() error {
	switch {
	case s.AccountID == "":
		return errors.New("no account id")
	case s.Verdict != "serve" && s.Verdict != "stop":
		return fmt.Errorf("verdict %q, want serve or stop", s.Verdict)
	case s.Verdict == "stop" && s.Reason == "":
		return errors.New("a stop without a reason")
	case s.Verdict == "serve" && s.Reason != "":
		return fmt.Errorf("a serve with the reason %q", s.Reason)
	case !s.ResetsAt.IsZero() && s.ResetsAt.Before(time.Unix(0, 0)):
		return fmt.Errorf("resets at %v, before 1970", s.ResetsAt.UTC())
	case s.AllowanceMicros != nil && *s.AllowanceMicros < 0:
		return fmt.Errorf("a negative allowance, %d", *s.AllowanceMicros)
	case s.ReclaimAt.Before(s.UnpaidSince):
		return fmt.Errorf("unpaid since %v, its data erased from %v", s.UnpaidSince.UTC(), s.ReclaimAt.UTC())
	case s.Payer != nil && s.Payer.RecurringMicros < 0:
		return fmt.Errorf("a negative recurring cost, %d", s.Payer.RecurringMicros)
	case s.Payer != nil && s.Payer.RunwaySecs < 0:
		return fmt.Errorf("a negative runway, %d", s.Payer.RunwaySecs)
	}
	return nil
}

// GetStanding is the standing of user's key through the layout service on
// conn. user is the key's address, which opts' TLS binding proves (DialLayout
// with Options.UserKey): an unbound connection, or one bound to another key,
// is PermissionDenied. It rides out a layout restart as ListFiles does, and
// an answer that is no standing (Standing.Check) is an error.
func GetStanding(ctx context.Context, conn grpc.ClientConnInterface, user string, opts Options) (Standing, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return Standing{}, err
	}
	svc := layoutv1.NewLayoutServiceClient(conn)
	var resp *layoutv1.GetStandingResponse
	if err := retryControlPlane(ctx, opts, "get standing", isTransient, func(rc context.Context) error {
		var err error
		resp, err = svc.GetStanding(rc, &layoutv1.GetStandingRequest{User: user})
		return err
	}); err != nil {
		return Standing{}, fmt.Errorf("transfer: the standing of %s: %w", user, err)
	}
	s := Standing{AccountID: resp.GetAccountId(), PrincipalID: resp.GetPrincipalId(), KeyID: resp.GetKeyId(),
		Verdict: resp.GetVerdict(), Reason: resp.GetReason(), AllowanceMicros: resp.AllowanceMicros, EmailBound: resp.GetEmailBound()}
	if r := resp.GetResetsAt(); r != 0 {
		s.ResetsAt = time.Unix(r, 0)
	}
	if u := resp.GetUnpaidSince(); u != 0 {
		s.UnpaidSince, s.ReclaimAt = time.Unix(u, 0), time.Unix(resp.GetReclaimAt(), 0)
	}
	if p := resp.GetPayer(); p != nil {
		s.Payer = &PayerStanding{PayerID: p.GetPayerId(), LiveMicros: p.GetLiveMicros(), RecurringMicros: p.GetRecurringMicros(),
			RunwaySecs: p.GetRunwaySecs(), Lasts: p.GetLasts()}
	}
	if err := s.Check(); err != nil {
		return Standing{}, fmt.Errorf("transfer: standing: %w", err)
	}
	return s, nil
}

// Prices are the prices in effect, in micro-USD (storage-accounts-design.md
// §9, §13).
type Prices struct {
	StorageMicrosPerTiBHour, HotMicrosPerGiB int64
	Replicas                                 uint32 // the copies held of each byte: storage is paid per copy (D22)
}

// GetPrices is the prices in effect through the layout service on conn, an
// open read that needs no key. It rides out a layout restart as ListFiles
// does, and the layout's no_price refusal, while no price is recorded, for
// the wait budget; then that refusal is the error, read by
// placement.RefusalOf.
func GetPrices(ctx context.Context, conn grpc.ClientConnInterface, opts Options) (Prices, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return Prices{}, err
	}
	svc := layoutv1.NewLayoutServiceClient(conn)
	var resp *layoutv1.GetPricesResponse
	if err := retryControlPlane(ctx, opts, "get prices", isTransient, func(rc context.Context) error {
		var err error
		resp, err = svc.GetPrices(rc, &layoutv1.GetPricesRequest{})
		return err
	}); err != nil {
		return Prices{}, fmt.Errorf("transfer: the prices: %w", err)
	}
	return Prices{StorageMicrosPerTiBHour: resp.GetStorageMicrosPerTibHour(), HotMicrosPerGiB: resp.GetHotMicrosPerGib(),
		Replicas: resp.GetReplicas()}, nil
}
