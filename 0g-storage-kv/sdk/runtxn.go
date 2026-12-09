package sdk

import (
	"context"
	"errors"

	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
)

type runOpts struct{ maxAttempts int }

// RunOption tunes RunTxn.
type RunOption func(*runOpts)

// MaxAttempts bounds how many times RunTxn runs fn (default 8).
func MaxAttempts(n int) RunOption { return func(o *runOpts) { o.maxAttempts = n } }

// RunTxn runs fn in a fresh transaction and commits it, re-running it on
// CONFLICT, SNAPSHOT_TOO_OLD and NEW_SEQUENCER up to MaxAttempts. After a
// conflict naming commit c the next transaction begins at a snapshot holding
// c, so the re-run reads it (§4.4); after the other two, which name no
// commit, it begins fresh, at the layout's last. REFUSED, an unknown
// outcome and fn's own error are returned, never re-run.
func (c *Client) RunTxn(ctx context.Context, fn func(*Txn) error, opts ...RunOption) (uint64, error) {
	o := runOpts{maxAttempts: 8}
	for _, f := range opts {
		f(&o)
	}
	var minCommit uint64
	fresh := false
	for attempt := 1; ; attempt++ {
		t, err := c.begin(ctx, minCommit, fresh)
		if err != nil {
			return 0, err
		}
		if err := fn(t); err != nil {
			return 0, err
		}
		n, err := t.Commit(ctx)
		var abort *AbortError
		if err == nil || !errors.As(err, &abort) || attempt >= o.maxAttempts {
			return n, err
		}
		switch abort.Outcome {
		case kvv1.Outcome_OUTCOME_CONFLICT:
			minCommit, fresh = abort.Commit, false
		case kvv1.Outcome_OUTCOME_SNAPSHOT_TOO_OLD, kvv1.Outcome_OUTCOME_NEW_SEQUENCER:
			minCommit, fresh = 0, true
		default:
			return 0, err
		}
	}
}
