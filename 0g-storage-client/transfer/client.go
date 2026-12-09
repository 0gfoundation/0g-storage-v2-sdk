package transfer

import (
	"context"
	"fmt"
	"io"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Client uploads and downloads files over node connections it keeps from one
// file to the next. A file sent alone dials every node it touches — a TCP and
// a verified TLS handshake each, in chain order — and mints the user's TLS
// identity, all of which costs a small file more than its bytes do. A Client
// mints the identity once and dials a node once, on first use; its later files
// reuse the connection. One the layout no longer names is closed when the
// Client next reads the layout, and one left idle for Options.IdleConnTimeout
// is closed and dialed again on its next use. Every connection verifies its
// node's binding to the operator the layout named, as a file's own would.
//
// What belongs to one file — its chunk size and write capabilities — stays
// with that file: a Client is safe for concurrent use, and no file's
// capability rides on another's writes. A Client presents the identity its
// Options.UserKey names on its node connections, as its layout connection
// does, and uploads for the user each call names: a user's own Client for that
// user, a relayer's for every user, each of whose calls carries that user's
// signed statement. Make one per process, with NewClient, and Close it at the
// end. The package-level UploadFile, Download and DownloadByHash are each a
// Client made for one file.
type Client struct {
	svc  layoutv1.LayoutServiceClient // nil in a Client made for Download alone
	pc   *placement.Client
	pool *unitPool
	opts Options
}

// NewClient returns a Client over conn, the layout service's connection (see
// DialLayout), applying opts as UploadFile applies its option. conn stays the
// caller's: Close closes the node connections only.
func NewClient(conn grpc.ClientConnInterface, opts Options) (*Client, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	return newClient(layoutv1.NewLayoutServiceClient(conn), placement.New(conn), opts), nil
}

// newClient is NewClient over already-resolved opts.
func newClient(svc layoutv1.LayoutServiceClient, pc *placement.Client, opts Options) *Client {
	return &Client{svc: svc, pc: pc, pool: newUnitPool(opts), opts: opts}
}

// Close closes the Client's node connections, and the Client with them: a
// later UploadFile, Download or DownloadByHash fails at once, before any RPC.
// An operation still running fails at its next node RPC, or at the one in
// flight; an upload re-tokens nothing, as no position can be written.
func (c *Client) Close() error {
	c.pool.Close()
	return nil
}

// Refresh reads the layout from the layout service, once, and closes the
// connections of the nodes it no longer names. A long-running server calls it
// periodically: the Client's other methods place positions from the layout it
// holds, read when it holds none and again when a node reports a newer epoch,
// so they make no GetLayout call of their own. Only UploadFile, UploadRecord
// and DownloadByHash read it first, as a process sending one file needs.
func (c *Client) Refresh(ctx context.Context) error {
	if err := c.pool.checkOpen(); err != nil {
		return err
	}
	return c.resolver().Refresh(ctx)
}

// LayoutInfo is the layout the Client holds: its epoch, chunk size and
// replication factor, and the largest file the layout service accepts, which
// a server tells the clients it uploads for. The layout is read only when the
// Client holds none.
func (c *Client) LayoutInfo(ctx context.Context) (placement.Info, error) {
	if err := c.pool.checkOpen(); err != nil {
		return placement.Info{}, err
	}
	return c.pc.Info(ctx)
}

// checkUploader is what every upload step asks of c: that it is open and, in
// secure mode, holds a key, whose certificate its node dials present. A
// secure node writes only for the writer a write permission names.
func (c *Client) checkUploader(step string) error {
	if err := c.pool.checkOpen(); err != nil {
		return err
	}
	if !c.opts.InsecureTransport && c.opts.UserKey == "" {
		return fmt.Errorf("transfer: %s: Options.UserKey is required: a secure node writes only for the writer who holds the key", step)
	}
	return nil
}

// resolver places positions from c's layout cache; its refresh closes the
// connections of nodes the new layout no longer names.
func (c *Client) resolver() placementResolver {
	return placementResolver{pc: c.pc, pool: c.pool}
}

// UploadFile is Client.UploadFile through a Client made for this one file and
// closed after it: every node it touches is dialed for it alone. A process
// sending more than one file keeps a Client instead.
//
// option tunes the upload: omit it for the documented defaults, or pass at
// most one Options (the v1 client's variadic-option convention). An invalid
// one (a negative field) is rejected before any RPC is issued.
func UploadFile(ctx context.Context, conn grpc.ClientConnInterface, user string, r io.ReadSeeker, size int64, option ...Options) (fileID uint64, m Manifest, err error) {
	opts, err := resolveOptions(option)
	if err != nil {
		return 0, Manifest{}, err
	}
	c := newClient(layoutv1.NewLayoutServiceClient(conn), placement.New(conn), opts)
	defer c.Close()
	return c.UploadFile(ctx, user, r, size)
}

// Download is Client.Download from pc's layout cache, over connections made
// for this one file and closed after it. option is as in UploadFile.
func Download(ctx context.Context, pc *placement.Client, m Manifest, w io.Writer, option ...Options) error {
	opts, err := resolveOptions(option)
	if err != nil {
		return err
	}
	c := newClient(nil, pc, opts)
	defer c.Close()
	return c.Download(ctx, m, w)
}

// DownloadByHash is Client.DownloadByHash through a Client made for this one
// file and closed after it. option is as in UploadFile.
func DownloadByHash(ctx context.Context, conn grpc.ClientConnInterface, dataHash []byte, w io.Writer, option ...Options) error {
	opts, err := resolveOptions(option)
	if err != nil {
		return err
	}
	c := newClient(layoutv1.NewLayoutServiceClient(conn), placement.New(conn), opts)
	defer c.Close()
	return c.DownloadByHash(ctx, dataHash, w)
}
