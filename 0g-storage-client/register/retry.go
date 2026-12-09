package register

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// attempt sends a request build makes, a fresh one each time from the same
// body and headers, up to cfg.Attempts times, cfg.Backoff apart, while it
// gets no answer, 429, a 5xx or 409 idempotency_in_progress: what only a
// GET, a nonce or a call under an Idempotency-Key may be tried again on.
// It answers the last answer, its body read whole into memory (up to
// maxAnswerBytes and a byte), or the last failure to get one: an answer
// whose body is cut short is none. A context ending while it waits is
// such a failure. unsure says whether any attempt got no answer, a 5xx or
// 409 idempotency_in_progress: one that may have been done.
func attempt(ctx context.Context, cfg Config, build func() (*http.Request, error)) (resp *http.Response, unsure bool, err error) {
	for i := range max(cfg.Attempts, 1) {
		if i > 0 {
			if werr := wait(ctx, cfg.Backoff); werr != nil {
				return nil, unsure, fmt.Errorf("register: %w, after: %w", werr, failure(resp, err))
			}
		}
		resp, err = send(cfg.HTTP, build)
		if !again(resp, err) {
			break
		}
		unsure = unsure || err != nil || resp.StatusCode != http.StatusTooManyRequests
	}
	return resp, unsure, err
}

// send makes and sends one request, reading its answer's body into memory.
func send(c *http.Client, build func() (*http.Request, error)) (*http.Response, error) {
	req, err := build()
	if err != nil {
		return nil, fmt.Errorf("register: build the request: %w", err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("register: %s %s: %w", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		return nil, fmt.Errorf("register: %s %s: read the answer: %w", req.Method, req.URL.Path, err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

// again says whether a call that got resp, or err, may be tried again.
func again(resp *http.Response, err error) bool {
	switch {
	case err != nil:
		return true
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError:
		return true
	case resp.StatusCode == http.StatusConflict:
		return peek(resp).Code == "idempotency_in_progress"
	}
	return false
}

// peek is resp's error, its body left to be read again.
func peek(resp *http.Response) *account.Error {
	body, _ := io.ReadAll(resp.Body) // in memory: send read it
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return account.ReadError(&http.Response{StatusCode: resp.StatusCode, Body: io.NopCloser(bytes.NewReader(body))})
}

// failure is the error of a call that got resp, or err.
func failure(resp *http.Response, err error) error {
	if err != nil {
		return err
	}
	return peek(resp)
}

// wait waits d, or until ctx ends, answering why it ended early.
func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// unknown is err, the outcome of a creation attempt answered, as
// ErrUnknownOutcome when the key may be registered: an attempt may have
// been done (unsure) and the last answer does not say it was not, being
// none, one attempt answers again on (429, a 5xx, 409
// idempotency_in_progress), or 409 key_taken or 400 bad_nonce, which the
// first attempt's own registration would cause.
func unknown(err error, unsure bool) error {
	var e *account.Error
	switch {
	case err == nil || !unsure:
		return err
	case errors.As(err, &e) && e.Status != http.StatusTooManyRequests && e.Status < http.StatusInternalServerError &&
		e.Code != "idempotency_in_progress" && e.Code != "key_taken" && e.Code != "bad_nonce":
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnknownOutcome, err)
}
