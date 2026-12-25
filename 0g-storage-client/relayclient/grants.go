package relayclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// grantPath is the grant route's path for grantee and label.
func grantPath(grantee string, label []byte) string {
	path := "v1/grants/" + url.PathEscape(grantee)
	if len(label) > 0 {
		path += "?" + url.Values{"label": {hex.EncodeToString(label)}}.Encode()
	}
	return path
}

// GrantUpload is PUT /v1/grants/{grantee}?label=: it grants the grantee
// account uploads labelled label (nil: unlabelled) for the client's key's
// account, owned by it, on its bill and its gates, at most dailyByteCap
// bytes a UTC day (0: uncapped), signed as a GrantUpload over all three. A
// repeat grant replaces the cap and keeps when it was made. Only a key of
// the account's owner or an admin manages its grants: another is refused
// 403. The answer's UsedToday is 0: a listing reports it.
func (c *Client) GrantUpload(ctx context.Context, grantee string, label []byte, dailyByteCap uint64) (transfer.UploadGrant, error) {
	if err := c.signing(ctx); err != nil {
		return transfer.UploadGrant{}, err
	}
	body, err := json.Marshal(relaywire.GrantRequest{DailyByteCap: relaywire.Decimal(dailyByteCap)})
	if err != nil {
		return transfer.UploadGrant{}, err
	}
	r := request{method: http.MethodPut, path: grantPath(grantee, label), body: body, header: map[string]string{"Content-Type": contentJSON},
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.GrantUpload, Grantee: grantee, Label: label, DailyByteCap: dailyByteCap, SignedAt: signedAt}
		}}
	var a relaywire.UploadGrant
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return transfer.UploadGrant{}, err
	}
	return uploadGrant(a), nil
}

// RevokeUpload is DELETE /v1/grants/{grantee}?label=: it revokes the
// client's key's account's grant to grantee for label, signed as a
// RevokeUpload, and reports whether there was one. Uploads the grant
// admitted stay the account's; it stops new ones only.
func (c *Client) RevokeUpload(ctx context.Context, grantee string, label []byte) (bool, error) {
	if err := c.signing(ctx); err != nil {
		return false, err
	}
	r := request{method: http.MethodDelete, path: grantPath(grantee, label),
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.RevokeUpload, Grantee: grantee, Label: label, SignedAt: signedAt}
		}}
	var a relaywire.GrantRevoked
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return false, err
	}
	return a.Revoked, nil
}

// errEndlessGrants is a grant page that says more follow and names none.
var errEndlessGrants = errors.New("relayclient: the relayer answered an empty grant page with more to follow")

// ListUploadGrants is GET /v1/grants, page after page: every upload grant
// the client's key's account made, in (grantee, label) order, each page
// signed as a ListUploadGrants.
func (c *Client) ListUploadGrants(ctx context.Context) ([]transfer.UploadGrant, error) {
	if err := c.signing(ctx); err != nil {
		return nil, err
	}
	var grants []transfer.UploadGrant
	q := url.Values{}
	for {
		path := "v1/grants"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		r := request{method: http.MethodGet, path: path,
			statement: func(signedAt uint64) relayauth.Statement {
				return relayauth.Statement{Kind: relayauth.ListUploadGrants, SignedAt: signedAt}
			}}
		var a relaywire.UploadGrants
		if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
			return nil, err
		}
		for _, g := range a.Grants {
			grants = append(grants, uploadGrant(g))
		}
		if !a.More {
			return grants, nil
		}
		if len(a.Grants) == 0 {
			return nil, errEndlessGrants
		}
		last := a.Grants[len(a.Grants)-1]
		q = url.Values{"afterGrantee": {last.Grantee}, "afterLabel": {last.Label.String()}}
	}
}

// uploadGrant is a grant as the relayer answers it, as transfer names it.
func uploadGrant(a relaywire.UploadGrant) transfer.UploadGrant {
	return transfer.UploadGrant{Grantee: a.Grantee, Label: a.Label, DailyByteCap: uint64(a.DailyByteCap), CreatedAt: a.CreatedAt,
		UsedToday: uint64(a.UsedToday)}
}
