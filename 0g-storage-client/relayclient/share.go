package relayclient

import (
	"context"
	"errors"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// ErrShareExpiry is a share's life out of its bounds, refused before
// anything is signed: from 1 second to relayauth.MaxGrantLife, the most any
// deployment admits (private-reads-design.md §6.4, §12.1).
var ErrShareExpiry = errors.New("relayclient: a share lasts from 1 second to 7 days")

// Link is a read grant and the link that carries it (§8.2): whoever holds
// either downloads the file until ExpiresAt, billed to the signer's account.
type Link struct {
	Grant     string    // the grant's 152-character encoding
	URL       string    // the relayer's link route for the file, carrying Grant
	ExpiresAt time.Time // UTC, whole seconds
}

// Share signs a Read grant for the account's file with dataHash with the
// client's key, locally (§6.1), lasting expiresIn, truncated to whole
// seconds; 0 is Options.ShareExpiry. It is signed past the file's cutoff
// from the client's last EndLinks, so it opens the file at once (§6.4). A deployment whose [read]
// grant_max_secs is lower than the grant's life refuses it at use. A life
// out of bounds is ErrShareExpiry.
func (c *Client) Share(ctx context.Context, dataHash []byte, expiresIn time.Duration) (Link, error) {
	return c.share(ctx, dataHash, false, expiresIn)
}

// ShareObject signs a ReadObject grant for the object with objectID, which
// reads its piece list and the pieces it names (§6.3). Its errors are
// Share's.
func (c *Client) ShareObject(ctx context.Context, objectID []byte, expiresIn time.Duration) (Link, error) {
	return c.share(ctx, objectID, true, expiresIn)
}

// share signs a grant for hash, a ReadObject one when object is set. The
// key is checked first, then the life, then the relayer's domain.
func (c *Client) share(ctx context.Context, hash []byte, object bool, expiresIn time.Duration) (Link, error) {
	h, err := fileHash(hash)
	if err != nil {
		return Link{}, err
	}
	if c.key == nil {
		return Link{}, errNoKey
	}
	if expiresIn == 0 {
		expiresIn = c.opts.ShareExpiry
	}
	expiresIn = expiresIn.Truncate(time.Second)
	if expiresIn < time.Second || expiresIn > relayauth.MaxGrantLife {
		return Link{}, ErrShareExpiry
	}
	if err := c.signing(ctx); err != nil {
		return Link{}, err
	}
	signedAt := max(c.signedAt(), c.cutoff(h)+1)
	g, err := relayauth.SignGrant(c.domain, object, common.Hash(h), signedAt, signedAt+uint64(expiresIn/time.Second), c.key)
	if err != nil {
		return Link{}, err
	}
	enc := g.Encode()
	return Link{Grant: enc, URL: c.link(h, "grant", enc), ExpiresAt: time.Unix(int64(g.ExpiresAt), 0).UTC()}, nil
}
