package transfer

import (
	"context"
	"io"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// UploadRecord uploads a KV record naming the streams in kv
// (transactional-kv-design.md §4.3), as UploadFile uploads a file: it
// re-tokens around a failed node, steers around full stripes and completes
// the upload. A KV record is never deduped (its nonce makes its data hash
// unique), so a dedup answer is refused rather than taken as the upload.
// Stage 4's adversarial committer and orphan scenarios use it; the instance
// is Rust and has its own client.
func (c *Client) UploadRecord(ctx context.Context, user string, r io.ReadSeeker, size int64, kv *layoutv1.KVRecordSpec) (uint64, Manifest, error) {
	fileID, m, _, err := c.upload(ctx, user, r, size, kv, nil)
	return fileID, m, err
}
