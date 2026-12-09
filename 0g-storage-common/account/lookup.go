package account

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/ethereum/go-ethereum/common"
)

// Key is the bundle of the product key whose address is addr, with its fresh
// verdict, and the cursor read before it (GET /v1/keys/{address}). The
// service's 404 not_found, no key of that address for this product, is
// ErrUnknownKey, wrapping the answer's *Error; any other 404 (a proxy's) is
// the *Error alone. A 200 without the key, which the service always answers,
// is ErrMalformedAnswer.
func (c *Client) Key(ctx context.Context, addr common.Address) (Bundle, Cursor, error) {
	var answer struct {
		Bundle
		Cursor Cursor `json:"cursor"`
	}
	path := "/v1/keys/" + strings.ToLower(addr.Hex())
	err := c.call(ctx, http.MethodGet, path, nil, nil, &answer)
	if notFound(err) {
		return Bundle{}, 0, fmt.Errorf("%w: %w", ErrUnknownKey, err)
	}
	if err != nil {
		return Bundle{}, 0, err
	}
	if answer.Key == nil {
		return Bundle{}, 0, fmt.Errorf("%w: GET %s answered no key", ErrMalformedAnswer, path)
	}
	return answer.Bundle, answer.Cursor, nil
}

// lookupBody is a principal or account lookup's body as the service decodes
// it.
type lookupBody struct {
	IDs []string `json:"ids"`
}

// Principals are the bundles of the principals ids names, each with its fresh
// verdict, and the cursor read before them (POST /v1/principals:lookup): each
// principal once, of any account, and one the service does not know left out.
// The service refuses more ids than [lookup] max_principals (100) with a 400
// too_many_ids. A 200 without the list, which the service always answers ([]
// when it knows none of the ids), is ErrMalformedAnswer. No ids make no call.
func (c *Client) Principals(ctx context.Context, ids []string) ([]Bundle, Cursor, error) {
	if len(ids) == 0 {
		return nil, 0, nil
	}
	var answer struct {
		Principals []Bundle `json:"principals"`
		Cursor     Cursor   `json:"cursor"`
	}
	if err := c.call(ctx, http.MethodPost, "/v1/principals:lookup", nil, lookupBody{ids}, &answer); err != nil {
		return nil, 0, err
	}
	if answer.Principals == nil {
		return nil, 0, fmt.Errorf("%w: POST /v1/principals:lookup answered no principals list", ErrMalformedAnswer)
	}
	return answer.Principals, answer.Cursor, nil
}

// Accounts are the entries of the accounts ids names, none of their
// principals acting, each with its own fresh verdict, and the cursor read
// before them (POST /v1/accounts:lookup): each account once, and one the
// service does not know left out. The service refuses more ids than [lookup]
// max_accounts (100) with a 400 too_many_ids. A 200 without the list, which
// the service always answers ([] when it knows none of the ids), is
// ErrMalformedAnswer. No ids make no call.
func (c *Client) Accounts(ctx context.Context, ids []string) ([]Entry, Cursor, error) {
	if len(ids) == 0 {
		return nil, 0, nil
	}
	var answer struct {
		Accounts []Entry `json:"accounts"`
		Cursor   Cursor  `json:"cursor"`
	}
	if err := c.call(ctx, http.MethodPost, "/v1/accounts:lookup", nil, lookupBody{ids}, &answer); err != nil {
		return nil, 0, err
	}
	if answer.Accounts == nil {
		return nil, 0, fmt.Errorf("%w: POST /v1/accounts:lookup answered no accounts list", ErrMalformedAnswer)
	}
	return answer.Accounts, answer.Cursor, nil
}

// verdictsBody is a verdicts call's body as the service decodes it.
type verdictsBody struct {
	Entries []VerdictEntry `json:"entries"`
}

// Verdicts are the fresh verdicts of the entries es, in their order, and the
// cursor read before them (POST /v1/verdicts). An entry's principal and key,
// "" for none, count only when they are its account's; an unknown account's
// verdict is its entry and Error "not_found" alone (Found is false). An
// answer that is not one verdict per entry, each naming its entry as sent, in
// order, is ErrMalformedAnswer: the service echoes each entry. The service
// refuses more entries than [lookup] max_verdicts (100) with a 400
// too_many_entries. No entries make no call.
func (c *Client) Verdicts(ctx context.Context, es []VerdictEntry) ([]Verdict, Cursor, error) {
	if len(es) == 0 {
		return nil, 0, nil
	}
	var answer struct {
		Verdicts []Verdict `json:"verdicts"`
		Cursor   Cursor    `json:"cursor"`
	}
	if err := c.call(ctx, http.MethodPost, "/v1/verdicts", nil, verdictsBody{es}, &answer); err != nil {
		return nil, 0, err
	}
	if len(answer.Verdicts) != len(es) {
		return nil, 0, fmt.Errorf("%w: POST /v1/verdicts answered %d verdicts for %d entries",
			ErrMalformedAnswer, len(answer.Verdicts), len(es))
	}
	for i, v := range answer.Verdicts {
		if v.VerdictEntry != es[i] {
			return nil, 0, fmt.Errorf("%w: POST /v1/verdicts answered the verdict at index %d for another entry",
				ErrMalformedAnswer, i)
		}
	}
	return answer.Verdicts, answer.Cursor, nil
}
