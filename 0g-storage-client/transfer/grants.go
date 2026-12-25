package transfer

import (
	"context"
	"errors"
	"fmt"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// UploadGrant is an upload grant an account made: the keys of the Grantee
// account may upload files labelled Label (nil: unlabelled) for it, owned
// by it, on its bill and its gates, at most DailyByteCap bytes a UTC day
// (0: uncapped). CreatedAt is when it was first made, unix seconds;
// UsedToday the bytes admitted under it on today's UTC day, which only a
// listing reports.
type UploadGrant struct {
	Grantee      string
	Label        []byte
	DailyByteCap uint64
	CreatedAt    int64
	UsedToday    uint64
}

// GrantUpload grants the grantee account uploads labelled label for user's
// account, capped at dailyByteCap bytes a UTC day (0: uncapped), through
// c's layout connection, riding out a layout restart as UploadFile's
// control-plane calls do. A repeat grant replaces the cap and keeps when it
// was made. Only a key of the account's owner or an admin manages its
// grants. auth is the GrantUpload statement user signed, which a relayer
// carries for any user (nil on the user's own call, whose connection
// presents the user's identity).
func (c *Client) GrantUpload(ctx context.Context, auth *layoutv1.RelayAuthorization, user, grantee string, label []byte, dailyByteCap uint64) (UploadGrant, error) {
	if err := c.pool.checkOpen(); err != nil {
		return UploadGrant{}, err
	}
	var resp *layoutv1.GrantUploadResponse
	err := retryControlPlane(ctx, c.opts, "grant uploads", isTransient, func(rc context.Context) error {
		var e error
		resp, e = c.svc.GrantUpload(rc, &layoutv1.GrantUploadRequest{User: user, Grantee: grantee, Label: label,
			DailyByteCap: dailyByteCap, Authorization: auth})
		return e
	})
	if err != nil {
		return UploadGrant{}, fmt.Errorf("transfer: grant uploads to %s: %w", grantee, err)
	}
	return UploadGrant{Grantee: grantee, Label: label, DailyByteCap: dailyByteCap, CreatedAt: resp.GetCreatedAt()}, nil
}

// RevokeUpload revokes user's account's grant to grantee for label, as
// GrantUpload grants it, and reports whether there was one. Uploads it
// already admitted stay the account's; it stops new ones only. auth is the
// RevokeUpload statement user signed, or nil, as in GrantUpload.
func (c *Client) RevokeUpload(ctx context.Context, auth *layoutv1.RelayAuthorization, user, grantee string, label []byte) (bool, error) {
	if err := c.pool.checkOpen(); err != nil {
		return false, err
	}
	var resp *layoutv1.RevokeUploadResponse
	err := retryControlPlane(ctx, c.opts, "revoke uploads", isTransient, func(rc context.Context) error {
		var e error
		resp, e = c.svc.RevokeUpload(rc, &layoutv1.RevokeUploadRequest{User: user, Grantee: grantee, Label: label, Authorization: auth})
		return e
	})
	if err != nil {
		return false, fmt.Errorf("transfer: revoke uploads to %s: %w", grantee, err)
	}
	return resp.GetRevoked(), nil
}

// errEndlessGrants is a grant page that says more follow and names none.
var errEndlessGrants = errors.New("transfer: the layout answered an empty grant page with more to follow")

// ListUploadGrants lists every upload grant user's account made, in
// (grantee, label) order, walking the layout's pages. auth is the
// ListUploadGrants statement user signed, which every page carries, or
// nil, as in GrantUpload.
func (c *Client) ListUploadGrants(ctx context.Context, auth *layoutv1.RelayAuthorization, user string) ([]UploadGrant, error) {
	if err := c.pool.checkOpen(); err != nil {
		return nil, err
	}
	var grants []UploadGrant
	req := &layoutv1.ListUploadGrantsRequest{User: user, Authorization: auth}
	for {
		var resp *layoutv1.ListUploadGrantsResponse
		err := retryControlPlane(ctx, c.opts, "list upload grants", isTransient, func(rc context.Context) error {
			var e error
			resp, e = c.svc.ListUploadGrants(rc, req)
			return e
		})
		if err != nil {
			return nil, fmt.Errorf("transfer: list the upload grants of %s: %w", user, err)
		}
		page := resp.GetGrants()
		for _, g := range page {
			grants = append(grants, UploadGrant{Grantee: g.GetGrantee(), Label: g.GetLabel(), DailyByteCap: g.GetDailyByteCap(),
				CreatedAt: g.GetCreatedAt(), UsedToday: g.GetUsedToday()})
		}
		if !resp.GetMore() {
			return grants, nil
		}
		if len(page) == 0 {
			return nil, errEndlessGrants
		}
		last := page[len(page)-1]
		req = &layoutv1.ListUploadGrantsRequest{User: user, AfterGrantee: last.GetGrantee(), AfterLabel: last.GetLabel(), Authorization: auth}
	}
}
