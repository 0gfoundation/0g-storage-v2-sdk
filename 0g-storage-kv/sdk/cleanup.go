package sdk

import (
	"context"
	"errors"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// ErrNoUploader is a Cleanup by a client with no Uploader to delete through.
var ErrNoUploader = errors.New("kv: Cleanup deletes through Options.Uploader, which is unset")

// Cleanup deletes owner's records the node lists as deletable (K10), and
// nothing else, through Options.Uploader: each file by its data hash under
// the label zg-kv, expecting file id position + 1, so storage deletes no
// other file. A file already gone counts as deleted. After each page of
// deletes it asks the node to forget the deleted entries. A failed delete
// stops it: the node forgets only what went before, and keeps listing the
// rest for the next Cleanup. It returns how many it deleted.
func (c *Client) Cleanup(ctx context.Context, owner AccountID) (deleted int, err error) {
	if c.uploader == nil {
		return 0, ErrNoUploader
	}
	for from := uint64(0); ; {
		entries, next, err := c.deletablePage(ctx, owner, from)
		if err != nil {
			return deleted, err
		}
		var gone []uint64
		for _, e := range entries {
			if err := c.uploader.DeleteLabelled(ctx, []byte(kvkeys.Label), e.DataHash[:], e.Position+1); err != nil {
				return deleted, errors.Join(err, c.forget(ctx, owner, gone))
			}
			gone = append(gone, e.Position)
			deleted++
		}
		if err := c.forget(ctx, owner, gone); err != nil {
			return deleted, err
		}
		if next == nil {
			return deleted, nil
		}
		from = *next
	}
}

// forget asks the node to stop listing owner's records at positions, whose
// files are deleted, signed as a ZgKvOwner; none asks nothing.
func (c *Client) forget(ctx context.Context, owner AccountID, positions []uint64) error {
	if len(positions) == 0 {
		return nil
	}
	auth, err := c.ownerAuth("Forget", owner, kvauth.ForgetArgs(positions))
	if err != nil {
		return err
	}
	_, err = c.node.Forget(ctx, &kvinstancev1.ForgetRequest{Owner: owner[:], Positions: positions, Auth: auth})
	return err
}
