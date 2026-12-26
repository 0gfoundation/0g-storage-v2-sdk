// Package sdk is the Go client of a KV node: records, writes, signed reads,
// outcomes and cleanup.
package sdk

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"time"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// DefaultMaxResends is how many records a write sends beyond its first, in
// conflict re-runs and hole re-sends together, when Options leave it 0 (K12).
const DefaultMaxResends = 3

// DefaultOutcomePoll is how often a write asks the node for its record's
// outcome when Options leave it 0.
const DefaultOutcomePoll = time.Second

// Uploader is the caller's storage client: *relayclient.Client implements
// it. Set in Options, it carries direct writes and Cleanup's deletes.
type Uploader interface {
	UploadLabelled(ctx context.Context, owner string, label []byte, r io.ReaderAt, size int64) (fileID uint64, err error)
	DeleteLabelled(ctx context.Context, label []byte, dataHash []byte, expectedFileID uint64) error
}

// Options configure Dial. The zero value is a client verifying the node
// against the system roots, signing under kvauth.Testnet() and writing
// through the node.
type Options struct {
	Domain      kvauth.Domain // zero: kvauth.Testnet()
	TLS         *tls.Config   // nil: TLS verified against the system roots, MinVersion TLS 1.2
	Insecure    bool          // plaintext, to a loopback host alone; exclusive with TLS
	Uploader    Uploader      // set: direct writes; nil: writes through the node
	MaxResends  int           // 0: DefaultMaxResends; negative: refused
	OutcomePoll time.Duration // 0: DefaultOutcomePoll; negative: refused
}

// Client is a client of one KV node, signing as one key.
type Client struct {
	conn        *grpc.ClientConn
	node        kvinstancev1.KvNodeClient
	key         *ecdsa.PrivateKey
	domain      kvauth.Domain
	uploader    Uploader
	maxResends  int
	outcomePoll time.Duration
	chunkSize   uint64 // the layout's, from the node's Params at Dial
	account     string // the node's account, from its Params at Dial
}

// Dial is a client of the KV node at node, host:port, signing with key. It
// asks the node's Params once, bounded by ctx, so a wrong address, a node
// that fails verification or one that has not read the layout fails here:
// a Params error comes back with its gRPC code, and a chunk size of 0 is an
// error, since every write through the node is signed over it.
func Dial(ctx context.Context, node string, key *ecdsa.PrivateKey, opts Options) (*Client, error) {
	switch {
	case key == nil:
		return nil, errors.New("kv: Dial needs a key")
	case opts.MaxResends < 0:
		return nil, fmt.Errorf("kv: MaxResends %d is negative", opts.MaxResends)
	case opts.OutcomePoll < 0:
		return nil, fmt.Errorf("kv: OutcomePoll %v is negative", opts.OutcomePoll)
	case opts.Insecure && opts.TLS != nil:
		return nil, errors.New("kv: Insecure dials in plaintext, which uses no TLS config: drop TLS or Insecure")
	}
	conn, err := connect(node, opts.TLS, opts.Insecure)
	if err != nil {
		return nil, err
	}
	c := &Client{
		conn:        conn,
		node:        kvinstancev1.NewKvNodeClient(conn),
		key:         key,
		domain:      opts.Domain,
		uploader:    opts.Uploader,
		maxResends:  opts.MaxResends,
		outcomePoll: opts.OutcomePoll,
	}
	if c.domain == (kvauth.Domain{}) {
		c.domain = kvauth.Testnet()
	}
	if c.maxResends == 0 {
		c.maxResends = DefaultMaxResends
	}
	if c.outcomePoll == 0 {
		c.outcomePoll = DefaultOutcomePoll
	}
	p, err := c.node.Params(ctx, &kvinstancev1.ParamsRequest{})
	if err == nil && p.GetChunkSize() == 0 {
		err = errors.New("chunk size 0: the node has not read the layout yet")
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("kv: the params of %s: %w", node, err)
	}
	c.chunkSize = p.GetChunkSize()
	c.account = p.GetAccountId()
	return c, nil
}

// Account is the node's own account id, lowercase UUID, as its Params
// answered at Dial: the account an owner makes its log reader of "zg-kv"
// (client grant-log-reader) for the node to replay it. "": the node had not
// looked its key up yet; Dial again later.
func (c *Client) Account() string { return c.account }

// Close closes the connection to the node.
func (c *Client) Close() error { return c.conn.Close() }
