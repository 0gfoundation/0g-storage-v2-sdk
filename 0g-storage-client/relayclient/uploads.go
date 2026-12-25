package relayclient

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// ListUploads is GET /v1/uploads?label=&from=&limit= (kv-replay-design.md
// §4 S4): one page of the client's key's account's uploads under label, in
// first-position order from position from, unfinished ones included, at
// most limit of them (0: the layout's list_page_max), signed as a
// ListUploads over the label. Every upload of the account below the page's
// CompleteThrough has committed; the next page starts there. An answer the
// client cannot read whole is an error.
func (c *Client) ListUploads(ctx context.Context, label []byte, from uint64, limit uint32) (transfer.UploadListing, error) {
	if err := c.signing(ctx); err != nil {
		return transfer.UploadListing{}, err
	}
	q := url.Values{"label": {hex.EncodeToString(label)}}
	if from > 0 {
		q.Set("from", strconv.FormatUint(from, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.FormatUint(uint64(limit), 10))
	}
	r := request{method: http.MethodGet, path: "v1/uploads?" + q.Encode(),
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.ListUploads, Label: label, SignedAt: signedAt}
		}}
	var a relaywire.UploadListing
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return transfer.UploadListing{}, err
	}
	l, err := uploadListing(a)
	if err != nil {
		return transfer.UploadListing{}, fmt.Errorf("relayclient: the relayer's listing of uploads labelled %q: %w", label, err)
	}
	return l, nil
}

// uploadListing is a listing as the relayer answers it, as transfer names
// it, or why it cannot be read.
func uploadListing(a relaywire.UploadListing) (transfer.UploadListing, error) {
	state, err := relaywire.ParseOwnerState(a.State)
	if err != nil {
		return transfer.UploadListing{}, err
	}
	id, err := relaywire.ParseRegistryID(a.RegistryID)
	if err != nil {
		return transfer.UploadListing{}, err
	}
	l := transfer.UploadListing{Uploads: make([]transfer.ListedUpload, len(a.Uploads)), CompleteThrough: uint64(a.CompleteThrough), State: state,
		ErasedThrough: uint64(a.ErasedThrough), RegistryID: id}
	for i, u := range a.Uploads {
		status, err := relaywire.ParseUploadStatus(u.Status)
		if err != nil {
			return transfer.UploadListing{}, fmt.Errorf("file %d: %w", u.FileID, err)
		}
		leaves, err := datahash.Unpack(u.ChunkHashes)
		if err != nil {
			return transfer.UploadListing{}, fmt.Errorf("file %d: %w", u.FileID, err)
		}
		if !common.IsHexAddress(u.UploaderKey) {
			return transfer.UploadListing{}, fmt.Errorf("file %d: uploader key %q is not an address", u.FileID, u.UploaderKey)
		}
		positions := make([]uint64, len(u.Positions))
		for j, p := range u.Positions {
			positions[j] = uint64(p)
		}
		l.Uploads[i] = transfer.ListedUpload{FileID: uint64(u.FileID), StartPos: uint64(u.StartPos), Available: status == layoutv1.FileStatus_FILE_STATUS_AVAILABLE,
			UploaderAccount: u.UploaderAccount, UploaderKey: common.HexToAddress(u.UploaderKey), FileSize: u.FileSize, DataHash: u.DataHash,
			ChunkHashes: leaves, SubmittedAt: u.SubmittedAt, Positions: positions}
	}
	return l, nil
}
