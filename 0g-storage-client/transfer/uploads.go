package transfer

import (
	"context"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// UploadListing is one page of an owner's uploads of one label, in
// first-position order (kv-replay-design.md §4 S4). Every upload of the
// owner below CompleteThrough has committed: a reader advances only to it,
// and a position below it with no row is a hole. State is the owner
// account's state, read after the rows: a closing or erasing owner lists
// none. ErasedThrough is the sequencer's next position when the owner's
// latest erasure finished, 0 for none; RegistryID names the database the
// page came from, which a restore's runbook and a sequencer skip change.
type UploadListing struct {
	Uploads         []ListedUpload
	CompleteThrough uint64
	State           layoutv1.OwnerState
	ErasedThrough   uint64
	RegistryID      [16]byte
}

// ListedUpload is one upload a listing names, unfinished or Available:
// its file id (StartPos + 1) and first reserved position, the account and
// key that uploaded it, its size, data hash and leaves in chunk order, when
// the layout admitted it (unix seconds, the layout's clock). A reader
// downloads it by its file id through a hot node. Available is final: only
// the owner's delete removes such an upload, and an unfinished one ends
// available or released by the layout alone.
type ListedUpload struct {
	FileID, StartPos uint64
	Available        bool
	UploaderAccount  string
	UploaderKey      common.Address
	FileSize         int64
	DataHash         [32]byte
	ChunkHashes      []datahash.Hash
	SubmittedAt      int64
}

// ListUploads reads one page of owner's uploads labelled label from
// position from, at most limit rows (0, or past the layout's
// list_page_max: list_page_max), through c's layout connection, riding out
// a layout restart and a listing that waited too long for the owner's
// admissions as UploadFile's control-plane calls do. A key's connection
// lists its own account, owner "" or named, or names an owner that made the
// key's account its log reader of label (kv-replay design S6), else
// NOT_A_LOG_READER. auth is user's ListUploads statement,
// which a relayer carries for any user (nil on a direct call, whose
// connection presents the caller's identity). A page the client cannot
// read whole is an error.
func (c *Client) ListUploads(ctx context.Context, auth *layoutv1.RelayAuthorization, user, owner string, label []byte, from uint64, limit uint32) (UploadListing, error) {
	if err := c.pool.checkOpen(); err != nil {
		return UploadListing{}, err
	}
	var resp *layoutv1.ListUploadsResponse
	err := retryControlPlane(ctx, c.opts, "list uploads", isTransient, func(rc context.Context) error {
		var e error
		resp, e = c.svc.ListUploads(rc, &layoutv1.ListUploadsRequest{User: user, Owner: owner, Label: label, FromPosition: from,
			Limit: limit, Authorization: auth})
		return e
	})
	if err != nil {
		return UploadListing{}, fmt.Errorf("transfer: list uploads labelled %q from %d: %w", label, from, err)
	}
	l, err := uploadListing(resp)
	if err != nil {
		return UploadListing{}, fmt.Errorf("transfer: list uploads labelled %q from %d: %w", label, from, err)
	}
	return l, nil
}

// uploadListing is resp as the client names it, or why it cannot be read.
func uploadListing(resp *layoutv1.ListUploadsResponse) (UploadListing, error) {
	l := UploadListing{Uploads: make([]ListedUpload, len(resp.GetUploads())), CompleteThrough: resp.GetCompleteThrough(),
		State: resp.GetState(), ErasedThrough: resp.GetErasedThrough()}
	if len(resp.GetRegistryId()) != len(l.RegistryID) {
		return UploadListing{}, fmt.Errorf("the registry id is %d bytes, want %d", len(resp.GetRegistryId()), len(l.RegistryID))
	}
	copy(l.RegistryID[:], resp.GetRegistryId())
	for i, u := range resp.GetUploads() {
		leaves, err := datahash.Unpack(u.GetChunkHashes())
		if err != nil {
			return UploadListing{}, fmt.Errorf("file %d: %w", u.GetFileId(), err)
		}
		if len(u.GetDataHash()) != datahash.Size || !common.IsHexAddress(u.GetUploaderKey()) {
			return UploadListing{}, fmt.Errorf("file %d: a data hash of %d bytes, uploader key %q", u.GetFileId(), len(u.GetDataHash()), u.GetUploaderKey())
		}
		var available bool
		switch u.GetStatus() {
		case layoutv1.FileStatus_FILE_STATUS_PENDING:
		case layoutv1.FileStatus_FILE_STATUS_AVAILABLE:
			available = true
		default:
			return UploadListing{}, fmt.Errorf("file %d: status %v, want pending or available", u.GetFileId(), u.GetStatus())
		}
		l.Uploads[i] = ListedUpload{FileID: u.GetFileId(), StartPos: u.GetStartPos(), Available: available, UploaderAccount: u.GetUploaderAccount(),
			UploaderKey: common.HexToAddress(u.GetUploaderKey()), FileSize: u.GetFileSize(), DataHash: [32]byte(u.GetDataHash()),
			ChunkHashes: leaves, SubmittedAt: u.GetSubmittedAt()}
	}
	return l, nil
}

// SettleUpload asks the layout to decide the unfinished upload fileID
// (kv-replay-design.md §4 S5) as user, the key c's connection presents,
// riding out a layout restart as the other control-plane calls do, and
// answers its result: AVAILABLE (by this settle or before it; available is
// final), RELEASED (for good), TOO_YOUNG with the wait left before the
// layout will decide, or GONE: no such upload, or one this key may not
// settle. The layout alone decides, from its own probe: a settle is only a
// request. The key that began an upload settles it; so does, with
// storage.read, a key of the owner's account or of an account the owner
// made its log reader of the upload's label (S6).
func (c *Client) SettleUpload(ctx context.Context, user string, fileID uint64) (layoutv1.SettleResult, time.Duration, error) {
	if err := c.pool.checkOpen(); err != nil {
		return 0, 0, err
	}
	var resp *layoutv1.SettleUploadResponse
	err := retryControlPlane(ctx, c.opts, "settle upload", isTransient, func(rc context.Context) error {
		var e error
		resp, e = c.svc.SettleUpload(rc, &layoutv1.SettleUploadRequest{User: user, FileId: fileID})
		return e
	})
	if err != nil {
		return 0, 0, fmt.Errorf("transfer: settle upload %d: %w", fileID, err)
	}
	switch r := resp.GetResult(); r {
	case layoutv1.SettleResult_SETTLE_RESULT_TOO_YOUNG:
		return r, time.Duration(resp.GetWaitMs()) * time.Millisecond, nil
	case layoutv1.SettleResult_SETTLE_RESULT_AVAILABLE, layoutv1.SettleResult_SETTLE_RESULT_RELEASED, layoutv1.SettleResult_SETTLE_RESULT_GONE:
		return r, 0, nil
	default:
		return 0, 0, fmt.Errorf("transfer: settle upload %d: result %v, want available, released, too young or gone", fileID, r)
	}
}
