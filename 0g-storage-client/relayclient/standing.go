package relayclient

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// Standing is GET /v1/standing (storage-accounts-design.md §13): the
// standing of the client's key, signed as a Standing statement, as the one
// type the layout's answer takes too (D17): the account, principal and key it
// resolves to, its verdict, a stop's reason and when it lifts (resetsAt 0 as
// the zero time), what its budgets alone leave (AllowanceMicros, nil when no
// budget bounds it), since when the account is unpaid and from when its data
// may be erased (zero times while it is paid), whether an email is bound,
// and, for an owner of an account that pays for itself, the payer's figures
// (Payer). A client without a key fails before any request; an answer that
// fails transfer.Standing.Check is ErrMalformedAnswer.
func (c *Client) Standing(ctx context.Context) (transfer.Standing, error) {
	return c.standing(ctx, nil)
}

// standing is Standing, which tells date, when it is not nil, the answer's
// Date: the relayer's clock.
func (c *Client) standing(ctx context.Context, date *time.Time) (transfer.Standing, error) {
	if err := c.signing(ctx); err != nil {
		return transfer.Standing{}, err
	}
	r := request{method: http.MethodGet, path: "v1/standing", date: date,
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.Standing, SignedAt: signedAt}
		}}
	var a relaywire.Standing
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return transfer.Standing{}, err
	}
	s := transfer.Standing{AccountID: a.AccountID, PrincipalID: a.PrincipalID, KeyID: a.KeyID,
		Verdict: a.Verdict, Reason: a.Reason, AllowanceMicros: a.AllowanceMicros, EmailBound: a.EmailBound}
	if a.ResetsAt != 0 {
		s.ResetsAt = time.Unix(a.ResetsAt, 0)
	}
	if a.UnpaidSince != 0 {
		s.UnpaidSince, s.ReclaimAt = time.Unix(a.UnpaidSince, 0), time.Unix(a.ReclaimAt, 0)
	}
	if p := a.Payer; p != nil {
		s.Payer = &transfer.PayerStanding{PayerID: p.PayerID, LiveMicros: p.LiveMicros, RecurringMicros: p.RecurringMicros,
			RunwaySecs: p.RunwaySecs, Lasts: p.Lasts}
	}
	if err := s.Check(); err != nil {
		return transfer.Standing{}, fmt.Errorf("%w: standing: %v", ErrMalformedAnswer, err)
	}
	return s, nil
}

// Prices is GET /v1/prices (storage-accounts-design.md §9, §13): the prices
// in effect and the copies each byte is held in, as the one type the
// layout's answer takes too, an open read that needs no key. It is retried
// as the other open reads, riding out the relayer's 503 while no price is
// recorded for the wait budget; then that refusal is the *Error.
func (c *Client) Prices(ctx context.Context) (transfer.Prices, error) {
	var a relaywire.Prices
	if err := c.retrying(ctx, func() error { return c.do(ctx, request{method: http.MethodGet, path: "v1/prices"}, &a) }); err != nil {
		return transfer.Prices{}, err
	}
	return transfer.Prices{StorageMicrosPerTiBHour: a.StorageMicrosPerTiBHour, HotMicrosPerGiB: a.HotMicrosPerGiB, Replicas: a.Replicas}, nil
}
