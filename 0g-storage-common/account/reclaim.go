package account

import (
	"context"
	"fmt"
	"net/http"
)

// reclaimBody is a reclaim check's body as the service decodes it.
type reclaimBody struct {
	AccountID string `json:"account_id"`
}

// ReclaimCheck says whether accountID's data in the product may be erased now
// (POST /v1/reclaim:check). An erasure cannot be undone, so ask just before
// erasing: the service reads the payer's balance from Pay afresh, never from
// a cache, and answers ReclaimYes only if the account is still past its
// reclaim_at, ReclaimNotNow (try again later) when it cannot read that
// balance afresh or the payer changed during the check, and ReclaimNo
// otherwise. Any other answer is ErrMalformedAnswer. The service's 404
// not_found, no such account, is ErrUnknownAccount, wrapping the answer's
// *Error; any other 404 (a proxy's) is the *Error alone. The service refuses
// an id that is not a UUID with a 400 bad_request.
func (c *Client) ReclaimCheck(ctx context.Context, accountID string) (Reclaim, error) {
	var answer struct {
		Reclaim Reclaim `json:"reclaim"`
	}
	err := c.call(ctx, http.MethodPost, "/v1/reclaim:check", nil, reclaimBody{accountID}, &answer)
	if notFound(err) {
		return "", fmt.Errorf("%w: %w", ErrUnknownAccount, err)
	}
	if err != nil {
		return "", err
	}
	switch answer.Reclaim {
	case ReclaimYes, ReclaimNo, ReclaimNotNow:
		return answer.Reclaim, nil
	}
	return "", fmt.Errorf("%w: POST /v1/reclaim:check answered neither yes, no nor not_now", ErrMalformedAnswer)
}
