package relayclient

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// logReaderPath is the log-reader route's path for reader and label.
func logReaderPath(reader string, label []byte) string {
	return "v1/log-readers/" + url.PathEscape(reader) + "?" + url.Values{"label": {hex.EncodeToString(label)}}.Encode()
}

// GrantLogReader is PUT /v1/log-readers/{reader}?label=: it makes the
// reader account the client's key's account's log reader of label
// (kv-replay design S6), signed as a GrantLogReader over both. The reader's
// keys, each with storage.read, may then list, settle and read through hot
// nodes the account's uploads of the label, their reads billed to the
// account. A repeat grant keeps when it was made. Only a key of the
// account's owner or an admin manages its log readers: another is refused
// 403.
func (c *Client) GrantLogReader(ctx context.Context, reader string, label []byte) (transfer.LogReaderGrant, error) {
	if err := c.signing(ctx); err != nil {
		return transfer.LogReaderGrant{}, err
	}
	r := request{method: http.MethodPut, path: logReaderPath(reader, label),
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.GrantLogReader, Grantee: reader, Label: label, SignedAt: signedAt}
		}}
	var a relaywire.LogReaderGrant
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return transfer.LogReaderGrant{}, err
	}
	return logReaderGrant(a), nil
}

// RevokeLogReader is DELETE /v1/log-readers/{reader}?label=: it revokes the
// client's key's account's grant to reader for label, signed as a
// RevokeLogReader, and reports whether there was one. Once it commits the
// reader's keys list, settle and read none of the account's uploads of the
// label.
func (c *Client) RevokeLogReader(ctx context.Context, reader string, label []byte) (bool, error) {
	if err := c.signing(ctx); err != nil {
		return false, err
	}
	r := request{method: http.MethodDelete, path: logReaderPath(reader, label),
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.RevokeLogReader, Grantee: reader, Label: label, SignedAt: signedAt}
		}}
	var a relaywire.LogReaderRevoked
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return false, err
	}
	return a.Revoked, nil
}

// errEndlessLogReaders is a log-reader page that says more follow and names
// none.
var errEndlessLogReaders = errors.New("relayclient: the relayer answered an empty log-reader page with more to follow")

// ListLogReaders is GET /v1/log-readers, page after page: every log reader
// the client's key's account made, in (reader, label) order, each page
// signed as a ListLogReaders.
func (c *Client) ListLogReaders(ctx context.Context) ([]transfer.LogReaderGrant, error) {
	if err := c.signing(ctx); err != nil {
		return nil, err
	}
	var grants []transfer.LogReaderGrant
	q := url.Values{}
	for {
		path := "v1/log-readers"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		r := request{method: http.MethodGet, path: path,
			statement: func(signedAt uint64) relayauth.Statement {
				return relayauth.Statement{Kind: relayauth.ListLogReaders, SignedAt: signedAt}
			}}
		var a relaywire.LogReaders
		if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
			return nil, err
		}
		for _, g := range a.Readers {
			grants = append(grants, logReaderGrant(g))
		}
		if !a.More {
			return grants, nil
		}
		if len(a.Readers) == 0 {
			return nil, errEndlessLogReaders
		}
		last := a.Readers[len(a.Readers)-1]
		q = url.Values{"afterReader": {last.Reader}, "afterLabel": {last.Label.String()}}
	}
}

// logReaderGrant is a log reader as the relayer answers it, as transfer
// names it.
func logReaderGrant(a relaywire.LogReaderGrant) transfer.LogReaderGrant {
	return transfer.LogReaderGrant{Reader: a.Reader, Label: a.Label, CreatedAt: a.CreatedAt}
}
