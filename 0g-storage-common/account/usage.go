package account

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// reportBody is a usage report's body as the service decodes it.
type reportBody struct {
	Items []Item `json:"items"`
}

// Report sends items as one usage report (POST /v1/usage), which the service
// applies whole or not at all, and answers an outcome per item, in order,
// with the fresh verdicts of the entries its kept items touched and the
// cursor read before them. After a 5xx or no answer, resend the same items
// unchanged: an item the service kept answers as kept, never applied twice.
// An answer that is not one outcome per item, each naming its item's event
// id, in order and ignoring case, is ErrMalformedAnswer. The service refuses
// more items than [billing] max_items_per_report (1000) with a 400
// too_many_items.
func (c *Client) Report(ctx context.Context, items []Item) (ReportAnswer, error) {
	var answer ReportAnswer
	if err := c.call(ctx, http.MethodPost, "/v1/usage", nil, reportBody{items}, &answer); err != nil {
		return ReportAnswer{}, err
	}
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.EventID
	}
	if err := matchOutcomes("POST /v1/usage", ids, answer.Outcomes); err != nil {
		return ReportAnswer{}, err
	}
	return answer, nil
}

// voidBody is a void's body as the service decodes it.
type voidBody struct {
	EventIDs []string `json:"event_ids"`
}

// Void takes back the items of eventIDs (POST /v1/usage:void) and answers an
// outcome per id, in order: voided, frozen (applied in a charge window now
// closed: a wrong charge is corrected in Pay) or not_found. An answer that is
// not one outcome per id, each naming its id, in order and ignoring case, is
// ErrMalformedAnswer. The service refuses more ids than [billing]
// max_items_per_report (1000) with a 400 too_many_items.
func (c *Client) Void(ctx context.Context, eventIDs []string) (VoidAnswer, error) {
	var answer VoidAnswer
	if err := c.call(ctx, http.MethodPost, "/v1/usage:void", nil, voidBody{eventIDs}, &answer); err != nil {
		return VoidAnswer{}, err
	}
	if err := matchOutcomes("POST /v1/usage:void", eventIDs, answer.Outcomes); err != nil {
		return VoidAnswer{}, err
	}
	return answer, nil
}

// matchOutcomes refuses outcomes answered on route as ErrMalformedAnswer
// unless they are one per id of ids, each naming its id, in order: callers
// take each outcome as its item's by position. Ids compare ignoring case; the
// service answers each as sent.
func matchOutcomes(route string, ids []string, outcomes []Outcome) error {
	if len(outcomes) != len(ids) {
		return fmt.Errorf("%w: %s answered %d outcomes for %d event ids", ErrMalformedAnswer, route, len(outcomes),
			len(ids))
	}
	for i, o := range outcomes {
		if !strings.EqualFold(o.EventID, ids[i]) {
			return fmt.Errorf("%w: %s answered the outcome at index %d for another event id", ErrMalformedAnswer,
				route, i)
		}
	}
	return nil
}
