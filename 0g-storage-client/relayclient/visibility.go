package relayclient

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// Published is a file's visibility after SetPublic or PublishObject, and
// its public link (private-reads-design.md §8.2), which names the file's
// account as the owner, so its readers bill that account: "" unless public.
type Published struct {
	transfer.Visibility
	Link string
}

// SetPublic is PUT /v1/files/{dataHash}/public, signed as a Publish, or
// with public false DELETE, signed as an Unpublish (§5.2, §8.4): the
// account's file with dataHash becomes downloadable by anyone, billed to
// the account, or private again. Each file's statements are signed with a
// strictly increasing signedAt (§5.3). No such file of the account's is
// transfer.ErrNoSuchFile.
func (c *Client) SetPublic(ctx context.Context, dataHash []byte, public bool) (Published, error) {
	if public {
		return c.setVisibility(ctx, dataHash, relayauth.Publish, http.MethodPut, "")
	}
	return c.setVisibility(ctx, dataHash, relayauth.Unpublish, http.MethodDelete, "")
}

// PublishObject is PUT /v1/files/{objectID}/public?object=true, signed as a
// PublishObject: the object's piece list becomes public, which opens the
// pieces it names too (§6.3). Its errors are SetPublic's.
func (c *Client) PublishObject(ctx context.Context, objectID []byte) (Published, error) {
	return c.setVisibility(ctx, objectID, relayauth.PublishObject, http.MethodPut, "?object=true")
}

// setVisibility sends kind's statement on dataHash as method, query after
// the path.
func (c *Client) setVisibility(ctx context.Context, dataHash []byte, kind relayauth.Kind, method, query string) (Published, error) {
	h, err := fileHash(dataHash)
	if err != nil {
		return Published{}, err
	}
	if err := c.signing(ctx); err != nil {
		return Published{}, err
	}
	var a relaywire.Visibility
	r := c.fileRequest(method, "v1/files/"+hex.EncodeToString(h[:])+"/public"+query, kind, h)
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return Published{}, noSuchFile(err)
	}
	p := Published{Visibility: transfer.Visibility{FileID: uint64(a.FileID), Public: a.Public, Object: a.Object, AccountID: a.AccountID}}
	if a.Public {
		p.Link = c.link(h, "owner", a.AccountID)
	}
	return p, nil
}

// EndLinks is DELETE /v1/files/{dataHash}/grants, signed as an
// EndReadGrants (§6.4, §8.4): every read grant signed for the account's file
// so far reads nothing more. The cutoff is the statement's signedAt, capped
// at the layout's clock; the client signs its later grants for the file
// past it. A deployment clock ahead of this one, the answer's Date, is
// warned of through Options.Warn: grants signed in that gap still open the
// file. Its errors are SetPublic's.
func (c *Client) EndLinks(ctx context.Context, dataHash []byte) (transfer.GrantsEnded, error) {
	h, err := fileHash(dataHash)
	if err != nil {
		return transfer.GrantsEnded{}, err
	}
	if err := c.signing(ctx); err != nil {
		return transfer.GrantsEnded{}, err
	}
	var a relaywire.GrantsEnded
	var date time.Time
	r := c.fileRequest(http.MethodDelete, "v1/files/"+hex.EncodeToString(h[:])+"/grants", relayauth.EndReadGrants, h)
	r.date = &date
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return transfer.GrantsEnded{}, noSuchFile(err)
	}
	c.mu.Lock()
	if c.cutoffs == nil {
		c.cutoffs = map[[32]byte]uint64{}
	}
	c.cutoffs[h] = max(c.cutoffs[h], uint64(max(a.GrantsCutoff, 0)))
	c.mu.Unlock()
	if now := int64(c.signedAt()); !date.IsZero() && date.Unix() > now {
		c.opts.Warn(fmt.Sprintf("end links of %x: this clock is behind the deployment's by %s: grants signed in that gap still open the file",
			h, time.Duration(date.Unix()-now)*time.Second))
	}
	return transfer.GrantsEnded{FileID: uint64(a.FileID), Cutoff: time.Unix(a.GrantsCutoff, 0).UTC()}, nil
}

// cutoff is file's grant cutoff from the last EndLinks, 0 for none.
func (c *Client) cutoff(file [32]byte) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cutoffs[file]
}

// fileRequest is a request signing kind's statement on file, on the
// file's clock.
func (c *Client) fileRequest(method, path string, kind relayauth.Kind, file [32]byte) request {
	return request{method: method, path: path, lagging: true, file: &fileStatement{hash: file},
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: kind, DataHash: file, SignedAt: signedAt}
		}}
}

// link is the relayer's link route for file (§8.2), the hash in lower-case
// hex without 0x, with one query parameter, escaped.
func (c *Client) link(file [32]byte, key, value string) string {
	u := c.base.JoinPath("v1/files", hex.EncodeToString(file[:]))
	u.RawQuery = url.Values{key: {value}}.Encode()
	return u.String()
}

// fileHash is b as a data hash, which is 32 bytes.
func fileHash(b []byte) ([32]byte, error) {
	if len(b) != 32 {
		return [32]byte{}, fmt.Errorf("relayclient: a data hash is 32 bytes, not %d", len(b))
	}
	return [32]byte(b), nil
}

// noSuchFile wraps a 404 in transfer.ErrNoSuchFile.
func noSuchFile(err error) error {
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return fmt.Errorf("%w: %w", transfer.ErrNoSuchFile, err)
	}
	return err
}
