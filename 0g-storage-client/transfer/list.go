package transfer

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Listing is one page of an account's stored files, newest first.
type Listing struct {
	Files []ListedFile
	// Next is the next page's before: the last file's id while more files
	// follow, 0 once none do.
	Next uint64
}

// ListedFile is one of an account's stored files: Public whether anyone may
// download it, Object whether it is public as an object's piece list, which
// opens the pieces it names too (private-reads-design.md §5.1, §6.3), and
// PaidBy the id of the account that pays for a public file's downloads, ""
// each reader's own (paid-by-design.md §2).
type ListedFile struct {
	FileID         uint64
	DataHash       []byte
	FileSize       int64
	AvailableAt    time.Time // UTC, to the second: when the layout found every copy stored
	Public, Object bool
	PaidBy         string
}

// ListFiles lists the stored files of user's account through the layout
// service on conn, whichever of the account's keys uploaded them, newest
// first (storage-accounts-design.md §7): at most limit of them (0 is the
// layout's default, 100; it refuses more than 1000), with file ids below
// before (0: from the newest). Passing a page's Next back as before reads
// the next page, until Next is 0. A file's id grows with its submission, so
// the first file listed is the latest the account stored. Pending uploads
// are not listed, and a deleted file is gone at once. It rides out a layout
// restart as UploadFile's control-plane calls do. The
// listing shows an account, so conn must be bound to user's key (DialLayout
// with Options.UserKey): an unbound connection, or one bound to another
// key, is PermissionDenied. option is as in UploadFile.
func ListFiles(ctx context.Context, conn grpc.ClientConnInterface, user string, limit uint32, before uint64, option ...Options) (Listing, error) {
	opts, err := resolveOptions(option)
	if err != nil {
		return Listing{}, err
	}
	return listFiles(ctx, layoutv1.NewLayoutServiceClient(conn), opts, user, limit, before)
}

// ListFiles is the package-level ListFiles over c's layout connection,
// which must be bound to user's key.
func (c *Client) ListFiles(ctx context.Context, user string, limit uint32, before uint64) (Listing, error) {
	if err := c.pool.checkOpen(); err != nil {
		return Listing{}, err
	}
	return listFiles(ctx, c.svc, c.opts, user, limit, before)
}

// listFiles is ListFiles through svc.
func listFiles(ctx context.Context, svc layoutv1.LayoutServiceClient, opts Options, user string, limit uint32, before uint64) (Listing, error) {
	var resp *layoutv1.ListFilesResponse
	if err := retryControlPlane(ctx, opts, "list files", isTransient, func(rc context.Context) error {
		var err error
		resp, err = svc.ListFiles(rc, &layoutv1.ListFilesRequest{User: user, Limit: limit, BeforeFileId: before})
		return err
	}); err != nil {
		return Listing{}, fmt.Errorf("transfer: list the files of %s: %w", user, err)
	}
	l := Listing{Files: make([]ListedFile, len(resp.GetFiles())), Next: resp.GetNextBeforeFileId()}
	for i, f := range resp.GetFiles() {
		l.Files[i] = ListedFile{FileID: f.GetFileId(), DataHash: f.GetDataHash(), FileSize: f.GetFileSize(),
			AvailableAt: time.Unix(f.GetAvailableAt(), 0).UTC(), Public: f.GetPublic(), Object: f.GetObject(), PaidBy: f.GetPaidBy()}
	}
	return l, nil
}
