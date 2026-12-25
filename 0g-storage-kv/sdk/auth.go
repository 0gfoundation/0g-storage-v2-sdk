package sdk

import (
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// readAuth is a ZgKvRead for a call of method on stream, read at at (0: the
// stream's applied position), issued now.
func (c *Client) readAuth(method string, stream, argsHash [32]byte, at uint64) (*kvinstancev1.Auth, error) {
	r := kvauth.Read{Method: method, Stream: stream, ArgsHash: argsHash, At: at, IssuedAt: uint64(time.Now().Unix())}
	sig, err := kvauth.SignRead(c.domain, r, c.key)
	if err != nil {
		return nil, err
	}
	return &kvinstancev1.Auth{IssuedAt: r.IssuedAt, Signature: sig}, nil
}

// ownerAuth is a ZgKvOwner for a call of method on owner's replica, issued
// now.
func (c *Client) ownerAuth(method string, owner AccountID, argsHash [32]byte) (*kvinstancev1.Auth, error) {
	o := kvauth.Owner{Method: method, Owner: owner, ArgsHash: argsHash, IssuedAt: uint64(time.Now().Unix())}
	sig, err := kvauth.SignOwner(c.domain, o, c.key)
	if err != nil {
		return nil, err
	}
	return &kvinstancev1.Auth{IssuedAt: o.IssuedAt, Signature: sig}, nil
}
