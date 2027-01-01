package relayclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// Published is a file's visibility after SetPublic or PublishObject, and
// its public link (private-reads-design.md §8.2), which names the file's
// account as the owner, so its readers read that account's copy: "" unless
// the file is public and an account pays for it, since a plain link to a file
// whose readers pay is refused (paid-by-design.md §2).
type Published struct {
	transfer.Visibility
	Link string
}

// SetPublic is PUT /v1/files/{dataHash}/public, signed as a Publish, or
// with public false DELETE, signed as an Unpublish (§5.2, §8.4): the
// account's file with dataHash becomes downloadable by anyone, or private
// again. A public file's downloads are paid for by payer, transfer.OwnerPays
// for the file's account, or another account's agreement (PayForDownloads);
// without one, each reader pays (paid-by-design.md §1). A private file takes
// none. An agreement the layout refuses is an *Error whose Reason is
// PAYER_SIGNATURE_INVALID: the paying account signs again. Each file's statements
// are signed with a strictly increasing signedAt (§5.3). No such file of the
// account's is transfer.ErrNoSuchFile.
func (c *Client) SetPublic(ctx context.Context, dataHash []byte, public bool, payer ...transfer.Payer) (Published, error) {
	if public {
		return c.setVisibility(ctx, dataHash, relayauth.Publish, http.MethodPut, "", payer)
	}
	return c.setVisibility(ctx, dataHash, relayauth.Unpublish, http.MethodDelete, "", payer)
}

// PublishObject is PUT /v1/files/{objectID}/public?object=true, signed as a
// PublishObject: the object's piece list becomes public, which opens the
// pieces it names too (§6.3), all of them paid for by payer as SetPublic's
// file is. Its errors are SetPublic's.
func (c *Client) PublishObject(ctx context.Context, objectID []byte, payer ...transfer.Payer) (Published, error) {
	return c.setVisibility(ctx, objectID, relayauth.PublishObject, http.MethodPut, "?object=true", payer)
}

// setVisibility sends kind's statement on dataHash as method, query after
// the path, with the payer a publish names.
func (c *Client) setVisibility(ctx context.Context, dataHash []byte, kind relayauth.Kind, method, query string, payer []transfer.Payer) (Published, error) {
	h, err := fileHash(dataHash)
	if err != nil {
		return Published{}, err
	}
	var pays transfer.Payer
	if len(payer) > 0 {
		pays = payer[0]
	}
	if kind == relayauth.Unpublish && pays.Account != "" || len(payer) > 1 {
		return Published{}, errors.New("relayclient: a public file has one payer, a private file none")
	}
	if err := c.signing(ctx); err != nil {
		return Published{}, err
	}
	var a relaywire.Visibility
	r := c.fileRequest(method, "v1/files/"+hex.EncodeToString(h[:])+"/public"+query, relayauth.Statement{Kind: kind, DataHash: h, PaidBy: pays.Account})
	if pays.Account != "" {
		if r.body, err = json.Marshal(relaywire.PublishRequest{PaidBy: pays.Account, PayerSignedAt: pays.SignedAt, PayerSignature: pays.Signature}); err != nil {
			return Published{}, err
		}
		r.header = map[string]string{"Content-Type": contentJSON}
	}
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return Published{}, noSuchFile(err)
	}
	p := Published{Visibility: transfer.Visibility{FileID: uint64(a.FileID), Public: a.Public, Object: a.Object, AccountID: a.AccountID, PaidBy: a.PaidBy}}
	if a.Public && a.PaidBy != "" {
		p.Link = c.link(h, "owner", a.AccountID)
	}
	return p, nil
}

// PayForDownloads agrees that the key's account pays for the downloads of
// the public file with dataHash of owner, an account id, and with object of
// the pieces that object's list names (paid-by-design.md §4). It is signed
// here and changes nothing: the file's owner publishes with it, by SetPublic
// or PublishObject, within 15 minutes, and passes it on as text by its
// String. The relayer is asked only for the key's account (Standing), and the
// agreement is signed at its clock: only this account can sign one again, so
// one dated early would be refused with nothing to correct it, and one dated
// late would outlast a stop. The account pays until StopPaying, or until the
// file is published again or made private; it sets no limit.
func (c *Client) PayForDownloads(ctx context.Context, owner string, dataHash []byte, object bool) (transfer.Payer, error) {
	h, err := ownersFile(owner, dataHash)
	if err != nil {
		return transfer.Payer{}, err
	}
	var date time.Time
	s, err := c.standing(ctx, &date)
	if err != nil {
		return transfer.Payer{}, err
	}
	now := c.signedAt()
	if !date.IsZero() {
		now = uint64(date.Unix())
	}
	at, _ := c.fileSignedFrom(h, now, 0)
	return relayauth.Agree(c.domain, s.AccountID, relayauth.Statement{Kind: relayauth.PayForDownloads, Owner: owner, DataHash: h, Object: object, SignedAt: at}, c.key)
}

// StopPaying is DELETE /v1/files/{dataHash}/payer, signed as a StopPaying:
// the key's account pays for the downloads of owner's file with dataHash no
// more, and each reader pays from then on (§4). It answers whether the
// account was paying; false changed nothing. A stop signed no later than the
// payer's last statement on the file is signed again past it, once.
func (c *Client) StopPaying(ctx context.Context, owner string, dataHash []byte) (bool, error) {
	h, err := ownersFile(owner, dataHash)
	if err != nil {
		return false, err
	}
	if err := c.signing(ctx); err != nil {
		return false, err
	}
	var a relaywire.PayerStopped
	r := c.fileRequest(http.MethodDelete, "v1/files/"+hex.EncodeToString(h[:])+"/payer?owner="+owner,
		relayauth.Statement{Kind: relayauth.StopPaying, Owner: owner, DataHash: h})
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return false, err
	}
	return a.Stopped, nil
}

// ownersFile is dataHash as the hash of a file of owner, which must be an
// account id as a lowercase UUID, the one spelling a statement covers.
func ownersFile(owner string, dataHash []byte) ([32]byte, error) {
	if id, ok := account.CanonicalID(owner); !ok || id != owner {
		return [32]byte{}, fmt.Errorf("relayclient: owner %q is not an account id", owner)
	}
	return fileHash(dataHash)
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
	r := c.fileRequest(http.MethodDelete, "v1/files/"+hex.EncodeToString(h[:])+"/grants", relayauth.Statement{Kind: relayauth.EndReadGrants, DataHash: h})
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

// fileRequest is a request signing st, a statement on its file, on the
// file's clock.
func (c *Client) fileRequest(method, path string, st relayauth.Statement) request {
	return request{method: method, path: path, lagging: true, file: &fileStatement{hash: st.DataHash},
		statement: func(signedAt uint64) relayauth.Statement {
			st.SignedAt = signedAt
			return st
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
