package account

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
)

// reclaimClient is a client of a postServer answering a POST to
// /v1/reclaim:check with status and the JSON body; posted are the bodies
// posted to it, in order.
func reclaimClient(t *testing.T, status int, body string) (c *Client, posted func() []string) {
	t.Helper()
	srv, bodies := postServer(t, map[string]reply{"/v1/reclaim:check": {status, body}})
	return clientOf(t, srv), func() []string { return bodies()["/v1/reclaim:check"] }
}

// A reclaim check posts the account's id and answers the service's yes, no
// or not_now. Any other answer, an empty one included, is ErrMalformedAnswer,
// never taken for one of the three. The service's 404 not_found is an account
// it does not know: ErrUnknownAccount, keeping the service's answer as an
// *Error. Any other error answer, a proxy's 404 included, is the *Error alone.
func TestReclaimCheck(t *testing.T) {
	for _, tc := range []struct {
		answer string
		want   Reclaim
	}{
		{`{"reclaim":"yes"}`, ReclaimYes},
		{`{"reclaim":"no"}`, ReclaimNo},
		{`{"reclaim":"not_now"}`, ReclaimNotNow},
	} {
		c, posted := reclaimClient(t, http.StatusOK, tc.answer)
		got, err := c.ReclaimCheck(ctx, "A")
		if err != nil || got != tc.want {
			t.Errorf("answered %s: ReclaimCheck = %q, %v; want %q", tc.answer, got, err, tc.want)
		}
		if bodies, want := posted(), []string{`{"account_id":"A"}`}; !reflect.DeepEqual(bodies, want) {
			t.Errorf("answered %s: posted %q, want %q", tc.answer, bodies, want)
		}
	}

	for _, answer := range []string{`{"reclaim":"maybe"}`, `{}`} {
		c, _ := reclaimClient(t, http.StatusOK, answer)
		got, err := c.ReclaimCheck(ctx, "A")
		if !errors.Is(err, ErrMalformedAnswer) || errors.As(err, new(*Error)) || got != "" {
			t.Errorf("answered %s: ReclaimCheck = %q, %v; want no answer and ErrMalformedAnswer", answer, got, err)
		}
	}

	c, _ := reclaimClient(t, http.StatusNotFound, `{"error":{"code":"not_found","message":"no such account"}}`)
	got, err := c.ReclaimCheck(ctx, "A")
	var e *Error
	if !errors.Is(err, ErrUnknownAccount) || !errors.As(err, &e) || e.Status != http.StatusNotFound ||
		e.Code != "not_found" || got != "" {
		t.Errorf("a 404: ReclaimCheck = %q, %v; want no answer, ErrUnknownAccount and an *Error of 404 not_found",
			got, err)
	}

	c, _ = reclaimClient(t, http.StatusServiceUnavailable, `{"error":{"code":"unavailable","message":"try again"}}`)
	got, err = c.ReclaimCheck(ctx, "A")
	if !errors.As(err, &e) || e.Status != http.StatusServiceUnavailable || errors.Is(err, ErrUnknownAccount) ||
		got != "" {
		t.Errorf("a 503: ReclaimCheck = %q, %v; want no answer and its *Error, not ErrUnknownAccount", got, err)
	}

	for _, body := range []string{"404 page not found", `{"error":{"code":"no_route","message":"no such route"}}`} {
		c, _ = reclaimClient(t, http.StatusNotFound, body)
		got, err = c.ReclaimCheck(ctx, "A")
		if !errors.As(err, &e) || e.Status != http.StatusNotFound || errors.Is(err, ErrUnknownAccount) || got != "" {
			t.Errorf("a proxy's 404 %q: ReclaimCheck = %q, %v; want no answer and its *Error, not ErrUnknownAccount",
				body, got, err)
		}
	}
}
