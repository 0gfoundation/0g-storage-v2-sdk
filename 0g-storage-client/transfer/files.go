package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
)

// File is a stored file, found by its data hash: its size, and verified
// reads of its ranges.
type File interface {
	// Size is the file's size in bytes.
	Size() int64
	// ReadRange writes the file's bytes [offset, offset+length) to w. A
	// range not within the file is ErrRangeNotSatisfiable, before any read.
	ReadRange(ctx context.Context, offset, length int64, w io.Writer) error
}

// FileReader finds stored files by their data hash, to read them: the
// relayer client's hot reader, which pays for each read.
type FileReader interface {
	// Open finds the stored file with dataHash: ErrNoSuchFile when no file
	// with it is available.
	Open(ctx context.Context, dataHash []byte) (File, error)
}

// Files is one user's files, as an object is stored on them
// (relayer-design.md §7.4): uploaded from bytes, deleted by data hash. The
// object code is written once over Files, so an object is stored and deleted
// the same directly, over a Client's connections (Client.Files), as through a
// relayer (the relayer client's). Files reads no file: an object is read, and
// its list read for a delete, through a FileReader, the hot reader.
type Files interface {
	// Limits are the chunk size files are cut at and the largest file the
	// layout takes, which an object's piece size follows from.
	Limits(ctx context.Context) (chunkSize, maxFileSize int64, err error)
	// Upload uploads size bytes of r as the user's file, which must hash to
	// dataHash: bytes that hash otherwise are ErrChanged, refused before
	// anything is submitted, so nothing is billed. A file the user has
	// already stored is a dedup, and an upload left pending resumes.
	Upload(ctx context.Context, r io.ReaderAt, size int64, dataHash []byte) error
	// Delete deletes the user's file with dataHash: ErrNoSuchFile when the
	// user has none, nor a recent deletion of one.
	Delete(ctx context.Context, dataHash []byte) (Deletion, error)
	// ListFiles lists the account's files, as the package-level ListFiles
	// does: a key with its read flag off is refused it (PermissionDenied
	// limit_read), which is how an object delete tells a list it may not
	// read from one that is gone.
	ListFiles(ctx context.Context, limit uint32, before uint64) (Listing, error)
}

// ErrChanged is an upload of bytes that no longer hash to the data hash
// they were hashed to before, refused before anything was submitted: its
// source changed in between.
var ErrChanged = errors.New("transfer: the bytes changed since they were hashed")

// Files is user's files over c, as UploadFile and DeleteFile upload and
// delete them: what an object is stored on directly. c's Options carry
// user's key, as for UploadFile.
func (c *Client) Files(user string) Files { return userFiles{c: c, user: user} }

// userFiles is one user's files over a Client.
type userFiles struct {
	c    *Client
	user string
}

// Limits reads the layout when the Client holds none, riding out a layout
// restart as an upload does.
func (u userFiles) Limits(ctx context.Context) (chunkSize, maxFileSize int64, err error) {
	var info placement.Info
	err = retryControlPlane(ctx, u.c.opts, "limits", isTransient, func(rctx context.Context) error {
		var e error
		info, e = u.c.LayoutInfo(rctx)
		return e
	})
	if err != nil {
		return 0, 0, fmt.Errorf("transfer: limits: %w", err)
	}
	return info.ChunkSize, info.MaxFileSize, nil
}

func (u userFiles) Upload(ctx context.Context, r io.ReaderAt, size int64, dataHash []byte) error {
	_, _, _, err := u.c.upload(ctx, u.user, As{}, io.NewSectionReader(r, 0, size), size, dataHash)
	return err
}

func (u userFiles) Delete(ctx context.Context, dataHash []byte) (Deletion, error) {
	return u.c.DeleteFile(ctx, nil, u.user, dataHash, nil, 0)
}

func (u userFiles) ListFiles(ctx context.Context, limit uint32, before uint64) (Listing, error) {
	return u.c.ListFiles(ctx, u.user, limit, before)
}
