package transfer

import (
	"context"
	"fmt"
	"time"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Complete completes the upload of file fileID, whose chunks are written at
// positions, chunk i's at positions[i] (Upload.Positions builds them from the
// reservation and the moved chunks): CompleteUpload, whose probe checks that
// every replica holds each chunk, carrying auth, the user's statement a
// relayer carries (nil on the user's own upload). AVAILABLE is nil, and so is
// a file another completion made AVAILABLE first: the layout answers it so
// whatever the positions.
//
// A PENDING answer whose failures are all replicas the probe could not reach,
// or ones behind the published epoch, heals by waiting — a node restarting or
// partitioned while the upload completes — so it is asked again for as long
// as Options.ControlPlaneWait. Any other failure (a replica missing the chunk
// or holding other bytes) gets Options.CompleteAttempts in all, spaced by
// Options.CompleteRetryBackoff, doubling. Still PENDING after them, the error
// is ErrNotAvailable with the last answer's failures, which say what is left:
// a replica holding other bytes (HashMismatch, final), chunks to write again
// (Missing), or only replicas to wait for (Unreachable). The reservation is
// intact, so Complete may be called again, and a later Begin of the same
// content resumes the upload.
func (c *Client) Complete(ctx context.Context, auth *layoutv1.RelayAuthorization, fileID uint64, positions []uint64) error {
	if err := c.pool.checkOpen(); err != nil {
		return err
	}
	opts := c.opts
	pending := ErrNotAvailable{FileID: fileID}
	deadline := time.Now().Add(opts.ControlPlaneWait)
	pause := opts.CompleteRetryBackoff
	for attempt := 1; ; attempt++ {
		var resp *layoutv1.CompleteUploadResponse
		err := retryControlPlane(ctx, opts, fmt.Sprintf("complete file %d (attempt %d)", fileID, attempt), isCompleteTransient, func(rc context.Context) error {
			var err error
			resp, err = c.svc.CompleteUpload(rc, &layoutv1.CompleteUploadRequest{FileId: fileID, Positions: positions, Authorization: auth})
			return err
		})
		if err != nil {
			return fmt.Errorf("transfer: complete file %d (attempt %d): %w", fileID, attempt, err)
		}
		if resp.Status == layoutv1.FileStatus_FILE_STATUS_AVAILABLE {
			return nil
		}
		pending.Attempts, pending.Failures = attempt, toProbeFailureInfo(resp.Failures)
		if attempt >= opts.CompleteAttempts && !(pending.Unreachable() && time.Now().Before(deadline)) {
			return pending
		}
		// Give it a moment, doubling each time up to ControlPlaneMaxBackoff —
		// attempts within milliseconds would spend the budget on one instant.
		if err := sleepCtx(ctx, pause); err != nil {
			return fmt.Errorf("transfer: complete file %d (attempt %d): %w", fileID, attempt, err)
		}
		pause = min(2*pause, max(opts.ControlPlaneMaxBackoff, opts.CompleteRetryBackoff))
	}
}
