package sdk

import (
	"context"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvrecord"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

func (c *Client) MaxResends() int            { return c.maxResends }
func (c *Client) OutcomePoll() time.Duration { return c.outcomePoll }
func (c *Client) Domain() kvauth.Domain      { return c.domain }

func (c *Client) ReadAuth(method string, stream, argsHash [32]byte, at uint64) (*kvinstancev1.Auth, error) {
	return c.readAuth(method, stream, argsHash, at)
}

func (c *Client) OwnerAuth(method string, owner AccountID, argsHash [32]byte) (*kvinstancev1.Auth, error) {
	return c.ownerAuth(method, owner, argsHash)
}

// SetNonce makes f every new record's nonce until restore is called.
func SetNonce(f func() [16]byte) (restore func()) {
	old := newNonce
	newNonce = f
	return func() { newNonce = old }
}

func NewTxn(ctx context.Context, c *Client, s Stream) *Txn { return c.newTxn(ctx, s) }
func (tx *Txn) Record() (kvrecord.Record, error)           { return tx.record() }

var (
	CreateRecord    = createRecord
	DropRecord      = dropRecord
	GrantRecord     = grantRecord
	RevokeRecord    = revokeRecord
	SetPublicRecord = setPublicRecord
	PutRecord       = putRecord
	DeleteRecord    = deleteRecord
)
