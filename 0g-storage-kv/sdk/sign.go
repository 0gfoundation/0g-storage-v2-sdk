package sdk

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk/internal/callsign"
)

// InstanceMismatchError: the instance refused a call signed for another
// instance (AUTHORIZATION_MISMATCH). Want is the operator address the
// client was given, Got the instance's own, from its answer. The call is
// never sent again; the client needs Got.
type InstanceMismatchError = callsign.InstanceMismatchError

// DomainMismatchError: the instance refused a call UNAUTHENTICATED and
// verifies under another domain than the client signs under, each named
// as <chain id>:<StoragePayouts>. The client's WithKey domain is wrong.
type DomainMismatchError = callsign.DomainMismatchError

// signed makes a call whose first message is first: once, unsigned, on a
// client without a key; signed on one with a key, and signed and made once
// more after an AUTHORIZATION_EXPIRED whose date moves the signing clock.
// call makes one attempt with the context and options it is given.
func (c *Client) signed(ctx context.Context, method string, first proto.Message, call func(context.Context, ...grpc.CallOption) error) error {
	if c.signer == nil {
		return call(ctx)
	}
	for again := false; ; again = true {
		a, err := c.signer.Sign(ctx, method, first)
		if err != nil {
			return err
		}
		resend, err := c.signer.Settle(a, call(a.Ctx, a.Opts...))
		if !resend || again {
			return err
		}
	}
}

// unary makes a unary call of method, signed as signed says.
func (c *Client) unary(ctx context.Context, method string, req, resp proto.Message) error {
	return c.signed(ctx, method, req, func(ctx context.Context, opts ...grpc.CallOption) error {
		return c.conn.Invoke(ctx, method, req, resp, opts...)
	})
}

// Status is the instance's applied commit, its halt state and its
// operator: the address of its storage key, which a key's WithKey names.
func (c *Client) Status(ctx context.Context) (*kvinstancev1.StatusResponse, error) {
	r := new(kvinstancev1.StatusResponse)
	return r, c.unary(ctx, kvinstancev1.Instance_Status_FullMethodName, &kvinstancev1.StatusRequest{}, r)
}
