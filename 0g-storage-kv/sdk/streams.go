package sdk

import (
	"context"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
)

// The stream calls act as the instance's operator (transactional-kv-design.md
// §7, §8).

// CreateStream creates the operator's stream name, with the operator's
// account its owner. Its id is StreamID(operator, name), operator being the
// instance's key address.
func (c *Client) CreateStream(ctx context.Context, name string) (*kvv1.StreamInfo, error) {
	return c.c.CreateStream(ctx, &kvinstancev1.CreateStreamRequest{Name: name})
}

// GetStream is a stream's state, owner, members and tail.
func (c *Client) GetStream(ctx context.Context, stream [16]byte) (*kvv1.StreamInfo, error) {
	return c.c.GetStream(ctx, &kvinstancev1.StreamRequest{Stream: stream[:]})
}

// GrantAdmin makes the principal principalID an admin of stream.
func (c *Client) GrantAdmin(ctx context.Context, stream [16]byte, principalID string) (*kvv1.StreamInfo, error) {
	return c.c.GrantAdmin(ctx, &kvinstancev1.MemberRequest{Stream: stream[:], PrincipalId: principalID})
}

// RenounceAdmin drops the operator's own admin role.
func (c *Client) RenounceAdmin(ctx context.Context, stream [16]byte) (*kvv1.StreamInfo, error) {
	return c.c.RenounceAdmin(ctx, &kvinstancev1.StreamRequest{Stream: stream[:]})
}

// RevokeAdmin removes the principal principalID as an admin of stream: the
// owner's call.
func (c *Client) RevokeAdmin(ctx context.Context, stream [16]byte, principalID string) (*kvv1.StreamInfo, error) {
	return c.c.RevokeAdmin(ctx, &kvinstancev1.MemberRequest{Stream: stream[:], PrincipalId: principalID})
}

// GrantWriter makes the principal principalID a writer of stream.
func (c *Client) GrantWriter(ctx context.Context, stream [16]byte, principalID string) (*kvv1.StreamInfo, error) {
	return c.c.GrantWriter(ctx, &kvinstancev1.MemberRequest{Stream: stream[:], PrincipalId: principalID})
}

// RevokeWriter removes the principal principalID as a writer of stream, at
// once.
func (c *Client) RevokeWriter(ctx context.Context, stream [16]byte, principalID string) (*kvv1.StreamInfo, error) {
	return c.c.RevokeWriter(ctx, &kvinstancev1.MemberRequest{Stream: stream[:], PrincipalId: principalID})
}

// SetWriterCap caps the record bytes the writer principal may have admitted
// to stream in a UTC day at maxRecordBytesPerDay; 0 admits none, unlike
// ClearWriterCap. A record counts its size on the UTC day it was submitted,
// from its upload's admission until it is released, so uncommitted records
// count, and a record past the cap is refused at its upload.
func (c *Client) SetWriterCap(ctx context.Context, stream [16]byte, principal string, maxRecordBytesPerDay uint64) (*kvv1.StreamInfo, error) {
	return c.c.SetWriterCap(ctx, &kvinstancev1.WriterCapRequest{
		Stream: stream[:], PrincipalId: principal, Capped: true, MaxRecordBytesPerDay: maxRecordBytesPerDay,
	})
}

// ClearWriterCap clears the writer principal's cap in stream: it may write
// any number of bytes a day.
func (c *Client) ClearWriterCap(ctx context.Context, stream [16]byte, principal string) (*kvv1.StreamInfo, error) {
	return c.c.SetWriterCap(ctx, &kvinstancev1.WriterCapRequest{Stream: stream[:], PrincipalId: principal})
}

// OfferOwnership offers stream to the account toAccount, which becomes its
// owner on AcceptOwnership: the owner's call.
func (c *Client) OfferOwnership(ctx context.Context, stream [16]byte, toAccount string) (*kvv1.StreamInfo, error) {
	return c.c.OfferOwnership(ctx, &kvinstancev1.OfferRequest{Stream: stream[:], ToAccount: toAccount})
}

// WithdrawOffer withdraws the owner's pending offer.
func (c *Client) WithdrawOffer(ctx context.Context, stream [16]byte) (*kvv1.StreamInfo, error) {
	return c.c.WithdrawOffer(ctx, &kvinstancev1.StreamRequest{Stream: stream[:]})
}

// AcceptOwnership takes stream on for the operator's account, as offered to
// it.
func (c *Client) AcceptOwnership(ctx context.Context, stream [16]byte) (*kvv1.StreamInfo, error) {
	return c.c.AcceptOwnership(ctx, &kvinstancev1.StreamRequest{Stream: stream[:]})
}

// DropStream drops stream: the owner's call. Once applied, it reads absent
// at every commit.
func (c *Client) DropStream(ctx context.Context, stream [16]byte) (*kvv1.StreamInfo, error) {
	return c.c.DropStream(ctx, &kvinstancev1.StreamRequest{Stream: stream[:]})
}
