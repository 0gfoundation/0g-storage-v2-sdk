package transfer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Deletion is what DeleteFile reports: the file deleted, when, whether this
// call deleted it, and how many of its positions the storage nodes have still
// to erase.
type Deletion struct {
	FileID     uint64
	DeletedAt  time.Time // UTC, to the second: the layout's clock
	DeletedNow bool      // false: an earlier delete, reported again
	Erasing    uint64    // positions not yet erased on every node; 0 once erased from all
}

// ErrNoSuchFile is DeleteFile's answer when user has no file with the data
// hash and label, nor a recent deletion of one, and Open's when no file with the data
// hash is available.
var ErrNoSuchFile = errors.New("transfer: no file with this hash")

// DeleteFile deletes user's own file with data hash dataHash and label
// (nil for an unlabelled file) through the layout service on conn, riding
// out a layout restart as UploadFile's control-plane calls do. From then on
// the file is not found by its hash or id and is no longer billed; its copies
// are erased from the storage nodes over the next GC cycles. A file another
// user uploaded with the same content, or user's under another label, is not
// touched. expectedFileID, when not 0, is the file's id: a live file with
// another id is ErrNoSuchFile and not deleted, and with no live file only
// that file's recent deletion is reported. Called again it reports how far the erasure
// has got, which is also what a retry after a lost reply sees. In secure mode
// conn must present user's identity (DialLayout with Options.UserKey). option
// is as in UploadFile.
func DeleteFile(ctx context.Context, conn grpc.ClientConnInterface, user string, dataHash, label []byte, expectedFileID uint64, option ...Options) (Deletion, error) {
	opts, err := resolveOptions(option)
	if err != nil {
		return Deletion{}, err
	}
	return deleteFile(ctx, layoutv1.NewLayoutServiceClient(conn), opts, nil, user, dataHash, label, expectedFileID)
}

// DeleteFile is the package-level DeleteFile over c's layout connection,
// carrying auth: the Delete statement user signed, which a relayer carries
// for any user (nil on the user's own delete, whose connection presents the
// user's identity).
func (c *Client) DeleteFile(ctx context.Context, auth *layoutv1.RelayAuthorization, user string, dataHash, label []byte, expectedFileID uint64) (Deletion, error) {
	if err := c.pool.checkOpen(); err != nil {
		return Deletion{}, err
	}
	return deleteFile(ctx, c.svc, c.opts, auth, user, dataHash, label, expectedFileID)
}

// deleteFile is DeleteFile through svc.
func deleteFile(ctx context.Context, svc layoutv1.LayoutServiceClient, opts Options, auth *layoutv1.RelayAuthorization, user string, dataHash, label []byte, expectedFileID uint64) (Deletion, error) {
	var resp *layoutv1.DeleteFileResponse
	err := retryControlPlane(ctx, opts, "delete file", isTransient, func(c context.Context) error {
		var e error
		resp, e = svc.DeleteFile(c, &layoutv1.DeleteFileRequest{User: user, DataHash: dataHash, Label: label,
			ExpectedFileId: expectedFileID, Authorization: auth})
		return e
	})
	if status.Code(err) == codes.NotFound {
		return Deletion{}, ErrNoSuchFile
	}
	if err != nil {
		return Deletion{}, fmt.Errorf("transfer: delete %x: %w", dataHash, err)
	}
	return Deletion{
		FileID:     resp.GetFileId(),
		DeletedAt:  time.Unix(resp.GetDeletedAt(), 0).UTC(),
		DeletedNow: resp.GetDeletedNow(),
		Erasing:    resp.GetErasing(),
	}, nil
}
