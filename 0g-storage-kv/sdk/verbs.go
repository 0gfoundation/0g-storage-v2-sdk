package sdk

import (
	"context"
	"errors"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvrecord"
)

// Create creates s, owned by s.Owner. Only the owner may create.
func (c *Client) Create(ctx context.Context, s Stream) (Result, error) {
	return c.commitBlind(ctx, s, func() kvrecord.Record { return createRecord(s) })
}

// Grant gives account rights on s. An admin grants read and write; only the
// owner grants admin (K6). The owner itself cannot be named.
func (c *Client) Grant(ctx context.Context, s Stream, account AccountID, rights Rights) (Result, error) {
	return c.commitBlind(ctx, s, func() kvrecord.Record { return grantRecord(s, account, rights) })
}

// Revoke takes rights on s from account, under Grant's rules.
func (c *Client) Revoke(ctx context.Context, s Stream, account AccountID, rights Rights) (Result, error) {
	return c.commitBlind(ctx, s, func() kvrecord.Record { return revokeRecord(s, account, rights) })
}

// SetPublic lets every account read s, or stops it. Only the owner may.
func (c *Client) SetPublic(ctx context.Context, s Stream, public bool) (Result, error) {
	return c.commitBlind(ctx, s, func() kvrecord.Record { return setPublicRecord(s, public) })
}

// Put writes value at key in s, blind: it reads nothing, so it cannot
// conflict.
func (c *Client) Put(ctx context.Context, s Stream, key, value []byte) (Result, error) {
	return c.commitBlind(ctx, s, func() kvrecord.Record { return putRecord(s, key, value) })
}

// Delete deletes key in s, blind like Put.
func (c *Client) Delete(ctx context.Context, s Stream, key []byte) (Result, error) {
	return c.commitBlind(ctx, s, func() kvrecord.Record { return deleteRecord(s, key) })
}

// commitBlind commits a blind record that is not a DROP: it cannot
// conflict, so build runs once, and a hole re-sends it with a new nonce.
func (c *Client) commitBlind(ctx context.Context, s Stream, build func() kvrecord.Record) (Result, error) {
	return c.commit(ctx, s, func() (kvrecord.Record, error) { return build(), nil }, false)
}

// Run runs fn on a new transaction of s and commits the record it buffers.
// On a conflict it runs fn again on a new transaction, from new reads at a
// new snapshot, within MaxResends. An error from fn is returned as is,
// with nothing sent. A run that writes nothing (it only read, or chose not
// to write) sends nothing and answers Result{}, nil: K1 has no record
// without a write or an op.
func (c *Client) Run(ctx context.Context, s Stream, fn func(tx *Txn) error) (Result, error) {
	r, err := c.commit(ctx, s, func() (kvrecord.Record, error) {
		tx := c.newTxn(ctx, s)
		if err := fn(tx); err != nil {
			return kvrecord.Record{}, err
		}
		return tx.record()
	}, false)
	if errors.Is(err, errNoWrite) {
		return Result{}, nil
	}
	return r, err
}

// Drop drops s. A DROP reading none has committed when the node's Stream,
// above it, shows s created again above it, or missing while the owner's
// Status answers the caller; a caller Status refuses ends in a refused none,
// never re-sent. A hole (the DROP's upload released or deleted) re-sends it
// within MaxResends (K8).
func (c *Client) Drop(ctx context.Context, s Stream) (Result, error) {
	return c.commit(ctx, s, func() (kvrecord.Record, error) { return dropRecord(s), nil }, true)
}
