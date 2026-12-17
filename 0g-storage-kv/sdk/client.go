// Package sdk is the Go client of a KV instance (transactional-kv-design.md
// §3.1): reads at any applied commit, serializable transactions, RunTxn,
// which re-runs a transaction on a conflict, and bulk loads.
package sdk

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk/internal/callsign"
)

// Client talks to one instance.
type Client struct {
	conn   grpc.ClientConnInterface
	c      kvinstancev1.InstanceClient
	signer *callsign.Signer // nil: an open instance's client, which signs nothing
	close  func() error     // Dial's connection; nil for New's
}

func newClient(conn grpc.ClientConnInterface, signer *callsign.Signer, close func() error) *Client {
	return &Client{conn: conn, c: kvinstancev1.NewInstanceClient(conn), signer: signer, close: close}
}

// Close closes the connection Dial made; on New's client it closes nothing.
func (c *Client) Close() error {
	if c.close == nil {
		return nil
	}
	return c.close()
}

// StreamID is the id of creator's stream name: keccak256(creator ‖ name)[:16].
func StreamID(creator common.Address, name string) [16]byte { return kvkeys.StreamID(creator, name) }

// Meta is a key as of At: whether it is live, the commit that last wrote it
// and its value's size.
type Meta struct {
	Found   bool
	Version uint64
	At      uint64
	Size    uint64
}

// Value is a key as of At, with its value: present and empty for an empty
// value.
type Value struct {
	Found   bool
	Version uint64
	At      uint64
	Value   []byte
}

type readOpts struct {
	at    uint64
	fresh bool
}

// ReadOption chooses the commit a read reflects.
type ReadOption func(*readOpts)

// At reads as of commit n (the instance syncs first if n is ahead of it).
func At(n uint64) ReadOption { return func(o *readOpts) { o.at = n } }

// Fresh syncs the instance to the layout's last commit before reading.
func Fresh() ReadOption { return func(o *readOpts) { o.fresh = true } }

// Get is key's value and version, at the instance's applied commit unless an
// option says otherwise.
func (c *Client) Get(ctx context.Context, stream [16]byte, key []byte, opts ...ReadOption) (Value, error) {
	var buf bytes.Buffer
	m, err := c.GetTo(ctx, stream, key, &buf, opts...)
	if err != nil {
		return Value{}, err
	}
	v := Value{Found: m.Found, Version: m.Version, At: m.At}
	if m.Found {
		v.Value = append([]byte{}, buf.Bytes()...)
	}
	return v, nil
}

// GetTo writes key's value to w as it arrives, for a value too large to
// hold, and returns its metadata. Every part's data is written, the
// first's included; a value whose bytes differ from its size is an error
// naming both, after w got what came. The call is cancelled on every
// return, so one ended early — w failing — never holds the instance's read
// slot.
func (c *Client) GetTo(ctx context.Context, stream [16]byte, key []byte, w io.Writer, opts ...ReadOption) (Meta, error) {
	var o readOpts
	for _, f := range opts {
		f(&o)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The first part comes within the signed attempt: a refusal ends the
	// stream before it, and an expiry is signed again.
	req := &kvinstancev1.GetRequest{Stream: stream[:], Key: key, At: o.at, Fresh: o.fresh}
	var st kvinstancev1.Instance_GetClient
	var first *kvinstancev1.GetPart
	err := c.signed(ctx, kvinstancev1.Instance_Get_FullMethodName, req, func(ctx context.Context, opts ...grpc.CallOption) (err error) {
		if st, err = c.c.Get(ctx, req, opts...); err != nil {
			return err
		}
		first, err = st.Recv()
		return err
	})
	if err != nil {
		return Meta{}, err
	}
	m := Meta{Found: first.Found, Version: first.Version, At: first.At, Size: first.Size}
	var got uint64
	for p := first; ; {
		if _, err := w.Write(p.Data); err != nil {
			return Meta{}, err
		}
		got += uint64(len(p.Data))
		if p, err = st.Recv(); err == io.EOF {
			break
		} else if err != nil {
			return Meta{}, err
		}
	}
	if got != m.Size {
		return Meta{}, fmt.Errorf("kv: the value of %q came as %d bytes, its size is %d", key, got, m.Size)
	}
	return m, nil
}
