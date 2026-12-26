package transfer

import (
	"context"
	"errors"
	"fmt"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// LogReaderGrant is a log-reader grant an account made (kv-replay design
// S6): the keys of the Reader account, each with storage.read, may list,
// settle and read through hot nodes the account's uploads labelled Label,
// its reads billed to the account. CreatedAt is when it was first made,
// unix seconds.
type LogReaderGrant struct {
	Reader    string
	Label     []byte
	CreatedAt int64
}

// GrantLogReader makes the reader account user's account's log reader of
// label, through c's layout connection, riding out a layout restart as
// UploadFile's control-plane calls do. A repeat grant keeps when it was
// made. Only a key of the account's owner or an admin manages its log
// readers. auth is the GrantLogReader statement user signed, which a
// relayer carries for any user (nil on the user's own call, whose
// connection presents the user's identity).
func (c *Client) GrantLogReader(ctx context.Context, auth *layoutv1.RelayAuthorization, user, reader string, label []byte) (LogReaderGrant, error) {
	if err := c.pool.checkOpen(); err != nil {
		return LogReaderGrant{}, err
	}
	var resp *layoutv1.GrantLogReaderResponse
	err := retryControlPlane(ctx, c.opts, "grant a log reader", isTransient, func(rc context.Context) error {
		var e error
		resp, e = c.svc.GrantLogReader(rc, &layoutv1.GrantLogReaderRequest{User: user, Reader: reader, Label: label, Authorization: auth})
		return e
	})
	if err != nil {
		return LogReaderGrant{}, fmt.Errorf("transfer: grant %s the log of %q: %w", reader, label, err)
	}
	return LogReaderGrant{Reader: reader, Label: label, CreatedAt: resp.GetCreatedAt()}, nil
}

// RevokeLogReader revokes user's account's grant to reader for label, as
// GrantLogReader grants it, and reports whether there was one. Once it
// commits, the reader's keys list, settle and read none of the account's
// uploads of the label. auth is the RevokeLogReader statement user signed,
// or nil, as in GrantLogReader.
func (c *Client) RevokeLogReader(ctx context.Context, auth *layoutv1.RelayAuthorization, user, reader string, label []byte) (bool, error) {
	if err := c.pool.checkOpen(); err != nil {
		return false, err
	}
	var resp *layoutv1.RevokeLogReaderResponse
	err := retryControlPlane(ctx, c.opts, "revoke a log reader", isTransient, func(rc context.Context) error {
		var e error
		resp, e = c.svc.RevokeLogReader(rc, &layoutv1.RevokeLogReaderRequest{User: user, Reader: reader, Label: label, Authorization: auth})
		return e
	})
	if err != nil {
		return false, fmt.Errorf("transfer: revoke %s's log of %q: %w", reader, label, err)
	}
	return resp.GetRevoked(), nil
}

// errEndlessLogReaders is a log-reader page that says more follow and names
// none.
var errEndlessLogReaders = errors.New("transfer: the layout answered an empty log-reader page with more to follow")

// ListLogReaders lists every log reader user's account made, in (reader,
// label) order, walking the layout's pages. auth is the ListLogReaders
// statement user signed, which every page carries, or nil, as in
// GrantLogReader.
func (c *Client) ListLogReaders(ctx context.Context, auth *layoutv1.RelayAuthorization, user string) ([]LogReaderGrant, error) {
	if err := c.pool.checkOpen(); err != nil {
		return nil, err
	}
	var grants []LogReaderGrant
	req := &layoutv1.ListLogReadersRequest{User: user, Authorization: auth}
	for {
		var resp *layoutv1.ListLogReadersResponse
		err := retryControlPlane(ctx, c.opts, "list log readers", isTransient, func(rc context.Context) error {
			var e error
			resp, e = c.svc.ListLogReaders(rc, req)
			return e
		})
		if err != nil {
			return nil, fmt.Errorf("transfer: list the log readers of %s: %w", user, err)
		}
		page := resp.GetReaders()
		for _, g := range page {
			grants = append(grants, LogReaderGrant{Reader: g.GetReader(), Label: g.GetLabel(), CreatedAt: g.GetCreatedAt()})
		}
		if !resp.GetMore() {
			return grants, nil
		}
		if len(page) == 0 {
			return nil, errEndlessLogReaders
		}
		last := page[len(page)-1]
		req = &layoutv1.ListLogReadersRequest{User: user, AfterReader: last.GetReader(), AfterLabel: last.GetLabel(), Authorization: auth}
	}
}
