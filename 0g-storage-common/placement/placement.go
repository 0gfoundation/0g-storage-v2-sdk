// Package placement provides a client-side layout cache and placement
// projection for the 0G Storage v2 control plane.
//
// Callers dial and own the gRPC connection; this package wraps it with a
// mutex-guarded layout cache so that nodes and SDKs can call Place on the
// hot path without network round-trips after the initial Refresh.
package placement

import (
	"context"
	"fmt"
	"sync"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"google.golang.org/grpc"
)

// Client wraps a LayoutServiceClient with a mutex-guarded layout cache.
// The zero value is not usable; construct via New.
type Client struct {
	svc    layoutv1.LayoutServiceClient
	mu     sync.RWMutex
	cached *layout.Layout
	// maxFileSize is the max_file_size GetLayout answered with the cached
	// layout. Guarded by mu.
	maxFileSize int64
}

// New returns a Client backed by the given gRPC connection.
// The caller is responsible for dialing and supplying credentials.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{
		svc: layoutv1.NewLayoutServiceClient(conn),
	}
}

// Refresh fetches the current layout from the service and stores it in the
// cache, unless the cache already holds a later epoch. Refreshes in flight at
// once may be answered in either order: an older layout landing last would
// move the cache back to nodes since replaced, so it is dropped. A layout at
// the cached epoch replaces it; an epoch names one layout.
func (c *Client) Refresh(ctx context.Context) error {
	resp, err := c.svc.GetLayout(ctx, &layoutv1.GetLayoutRequest{})
	if err != nil {
		return fmt.Errorf("placement: GetLayout: %w", err)
	}

	l := protoToLayout(resp)

	c.mu.Lock()
	if c.cached == nil || l.Epoch >= c.cached.Epoch {
		c.cached = l
		c.maxFileSize = resp.GetMaxFileSize()
	}
	c.mu.Unlock()
	return nil
}

// cachedLayout returns the cached layout, fetching it first if the cache is
// cold. Two concurrent first-callers may both Refresh — an idempotent,
// harmless extra round-trip, not a correctness issue. The returned Layout is
// never mutated after construction, so reading it outside the lock is safe.
func (c *Client) cachedLayout(ctx context.Context) (*layout.Layout, error) {
	c.mu.RLock()
	l := c.cached
	c.mu.RUnlock()

	if l == nil {
		if err := c.Refresh(ctx); err != nil {
			return nil, err
		}
		c.mu.RLock()
		l = c.cached
		c.mu.RUnlock()
	}
	return l, nil
}

// Place returns the R nodes responsible for the given logical position.
// If no layout is cached yet, Place calls Refresh first.
// The returned slice is a copy; callers may mutate it freely.
func (c *Client) Place(ctx context.Context, pos uint64) ([]layout.NodeRef, error) {
	l, err := c.cachedLayout(ctx)
	if err != nil {
		return nil, err
	}
	_, nodes := l.Project(pos)
	return nodes, nil
}

// Epoch returns the layout epoch of the cached layout.
// If no layout is cached yet, Epoch calls Refresh first.
func (c *Client) Epoch(ctx context.Context) (uint64, error) {
	l, err := c.cachedLayout(ctx)
	if err != nil {
		return 0, err
	}
	return l.Epoch, nil
}

// ChunkSize returns the chunk size of the cached layout.
// If no layout is cached yet, ChunkSize calls Refresh first.
func (c *Client) ChunkSize(ctx context.Context) (int64, error) {
	l, err := c.cachedLayout(ctx)
	if err != nil {
		return 0, err
	}
	return l.ChunkSize, nil
}

// Info is what the cached layout tells a client that sizes uploads: its
// epoch, chunk size and replication factor, and the largest file the layout
// service accepts (GetLayout's max_file_size).
type Info struct {
	Epoch       uint64
	ChunkSize   int64
	R           int
	MaxFileSize int64
}

// Info returns the cached layout's Info, all of it from one GetLayout answer.
// If no layout is cached yet, Info calls Refresh first.
func (c *Client) Info(ctx context.Context) (Info, error) {
	if _, err := c.cachedLayout(ctx); err != nil {
		return Info{}, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	l := c.cached
	return Info{Epoch: l.Epoch, ChunkSize: l.ChunkSize, R: l.R, MaxFileSize: c.maxFileSize}, nil
}

// Nodes returns every node the cached layout names, each once, in layout
// order, and that layout's epoch. If no layout is cached yet, Nodes calls
// Refresh first. A client that keeps connections to nodes calls it after a
// Refresh, to close the ones the layout no longer names: a node replaced, or
// one whose endpoint or operator changed. The epoch tells it which of two
// such lists is the later.
func (c *Client) Nodes(ctx context.Context) (epoch uint64, nodes []layout.NodeRef, err error) {
	l, err := c.cachedLayout(ctx)
	if err != nil {
		return 0, nil, err
	}
	seen := make(map[layout.NodeRef]bool)
	for _, seg := range l.Segments {
		for _, stripe := range seg.Stripes {
			for _, n := range stripe {
				if !seen[n] {
					seen[n] = true
					nodes = append(nodes, n)
				}
			}
		}
	}
	return l.Epoch, nodes, nil
}

// Tokens asks for n retry positions for fileID and returns the first, with
// the write capability a secure node asks for to write them; the caller owns
// [startPos, startPos+n). Only the file's owner may call it, or a listed
// relayer carrying the owner's statement as auth (nil for the owner's own
// call), and only while the file is PENDING: every position is recorded
// against the file before the service answers.
func (c *Client) Tokens(ctx context.Context, fileID uint64, n uint32, auth *layoutv1.RelayAuthorization) (startPos uint64, capability []byte, err error) {
	resp, err := c.svc.NextTokens(ctx, &layoutv1.NextTokensRequest{FileId: fileID, Count: n, Authorization: auth})
	if err != nil {
		return 0, nil, fmt.Errorf("placement: NextTokens: %w", err)
	}
	return resp.StartPos, resp.WriteCapability, nil
}

// protoToLayout converts a GetLayoutResponse into the shared layout.Layout type.
func protoToLayout(resp *layoutv1.GetLayoutResponse) *layout.Layout {
	segs := make([]layout.Segment, len(resp.Segments))
	for i, ps := range resp.Segments {
		stripes := make([][]layout.NodeRef, len(ps.Stripes))
		for j, pst := range ps.Stripes {
			nodes := make([]layout.NodeRef, len(pst.Nodes))
			for k, pn := range pst.Nodes {
				nodes[k] = layout.NodeRef{
					ProviderID:      pn.ProviderId,
					Endpoint:        pn.Endpoint,
					OperatorAddress: pn.OperatorAddress,
				}
			}
			stripes[j] = nodes
		}
		segs[i] = layout.Segment{
			StartPos: ps.StartPos,
			Stripes:  stripes,
		}
	}
	return &layout.Layout{
		Epoch:     resp.Epoch,
		R:         int(resp.R),
		ChunkSize: resp.ChunkSize,
		Segments:  segs,
	}
}
