package transfer

import (
	"context"
	"fmt"
	"log"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// Payer is who pays for a public file's downloads (paid-by-design.md §1):
// OwnerPays; ReadersPay, the zero Payer; or another account by its
// agreement, which relayclient's PayForDownloads makes and
// relayauth.ParsePayer reads from text.
type Payer = relayauth.Payer

var (
	// OwnerPays bills every download of a public file to the file's account.
	OwnerPays = Payer{Account: relayauth.PaidByOwner}
	// ReadersPay bills each download to its reader's account, which must
	// sign it: an unsigned request, a plain link's among them, is refused.
	ReadersPay = Payer{}
)

// Visibility is a file's visibility after SetFileVisibility: whether anyone
// may download it, and whether as an object's piece list, which opens the
// pieces it names too; the file's account's id, which a public link names
// (private-reads-design.md §5.2, §8.2); and the id of the account that pays
// for its downloads, "" each reader's own.
type Visibility struct {
	FileID         uint64
	Public, Object bool
	AccountID      string
	PaidBy         string
}

// SetFileVisibility makes user's account's file with data hash dataHash
// public (object: as an object's piece list), its downloads paid for by
// payer, or, public false, private, which takes no payer but ReadersPay,
// through the layout service on conn, riding out a layout restart as
// UploadFile's control-plane calls do (private-reads-design.md §5.2). A
// direct call always applies, ordered after every change already made
// (§5.3). The key must have its read and publish flags on (limit_read,
// limit_publish otherwise); no such file is ErrNoSuchFile. In secure mode
// conn must present user's identity (DialLayout with Options.UserKey).
// option is as in UploadFile.
func SetFileVisibility(ctx context.Context, conn grpc.ClientConnInterface, user string, dataHash []byte, public, object bool, payer Payer, option ...Options) (Visibility, error) {
	opts, err := resolveOptions(option)
	if err != nil {
		return Visibility{}, err
	}
	return setFileVisibility(ctx, layoutv1.NewLayoutServiceClient(conn), opts, nil, user, dataHash, public, object, payer)
}

// SetFileVisibility is the package-level SetFileVisibility over c's layout
// connection, carrying auth: the Publish, PublishObject or Unpublish
// statement user signed, which a relayer carries for any user (nil on the
// user's own call, whose connection presents the user's identity).
func (c *Client) SetFileVisibility(ctx context.Context, auth *layoutv1.RelayAuthorization, user string, dataHash []byte, public, object bool, payer Payer) (Visibility, error) {
	if err := c.pool.checkOpen(); err != nil {
		return Visibility{}, err
	}
	return setFileVisibility(ctx, c.svc, c.opts, auth, user, dataHash, public, object, payer)
}

// setFileVisibility is SetFileVisibility through svc.
func setFileVisibility(ctx context.Context, svc layoutv1.LayoutServiceClient, opts Options, auth *layoutv1.RelayAuthorization, user string, dataHash []byte, public, object bool, payer Payer) (Visibility, error) {
	var resp *layoutv1.SetFileVisibilityResponse
	err := retryControlPlane(ctx, opts, "set file visibility", isTransient, func(c context.Context) error {
		var e error
		resp, e = svc.SetFileVisibility(c, &layoutv1.SetFileVisibilityRequest{User: user, DataHash: dataHash, Public: public, Object: object, Authorization: auth,
			PaidBy: payer.Account, PayerSignedAt: payer.SignedAt, PayerSignature: payer.Signature})
		return e
	})
	if status.Code(err) == codes.NotFound {
		return Visibility{}, ErrNoSuchFile
	}
	if err != nil {
		return Visibility{}, fmt.Errorf("transfer: set the visibility of %x: %w", dataHash, err)
	}
	return Visibility{FileID: resp.GetFileId(), Public: resp.GetPublic(), Object: resp.GetObject(), AccountID: resp.GetAccountId(), PaidBy: resp.GetPaidBy()}, nil
}

// StopPaying ends user's account's paying for the downloads of the public
// file with data hash dataHash of owner, an account id, through the layout
// service on conn, riding out a layout restart as SetFileVisibility does:
// each reader pays from then on (paid-by-design.md §4). It answers whether
// the account was paying; false changed nothing. The key must have its read
// and publish flags on, as to agree. option is as in UploadFile.
func StopPaying(ctx context.Context, conn grpc.ClientConnInterface, user, owner string, dataHash []byte, option ...Options) (bool, error) {
	opts, err := resolveOptions(option)
	if err != nil {
		return false, err
	}
	var resp *layoutv1.StopPayingResponse
	err = retryControlPlane(ctx, opts, "stop paying", isTransient, func(c context.Context) error {
		var e error
		resp, e = layoutv1.NewLayoutServiceClient(conn).StopPaying(c, &layoutv1.StopPayingRequest{User: user, Owner: owner, DataHash: dataHash})
		return e
	})
	if err != nil {
		return false, fmt.Errorf("transfer: stop paying for %x: %w", dataHash, err)
	}
	return resp.GetStopped(), nil
}

// GrantsEnded is a file's grant cutoff after EndReadGrants: every read
// grant signed at or before it reads nothing (private-reads-design.md §6.4).
type GrantsEnded struct {
	FileID uint64
	Cutoff time.Time // UTC, to the second
}

// clockNow is this clock, which tests replace.
var clockNow = time.Now

// EndReadGrants ends every read grant signed so far for user's account's
// file with data hash dataHash through the layout service on conn: the
// file's grant cutoff moves to the layout's clock, never back
// (private-reads-design.md §6.4). It rides out a layout restart as
// UploadFile's control-plane calls do; the flags and errors are
// SetFileVisibility's. A cutoff ahead of this clock means this clock is
// behind the layout's, which it logs: an end of links relayed from this
// clock, whose cutoff is its own signedAt, would leave grants signed in
// that gap open. option is as in UploadFile.
func EndReadGrants(ctx context.Context, conn grpc.ClientConnInterface, user string, dataHash []byte, option ...Options) (GrantsEnded, error) {
	opts, err := resolveOptions(option)
	if err != nil {
		return GrantsEnded{}, err
	}
	return endReadGrants(ctx, layoutv1.NewLayoutServiceClient(conn), opts, nil, user, dataHash)
}

// EndReadGrants is the package-level EndReadGrants over c's layout
// connection, carrying auth: the EndReadGrants statement user signed, which
// a relayer carries for any user (nil on the user's own call). A carried
// call warns of no clock: the cutoff is the signer's signedAt, not this
// clock's.
func (c *Client) EndReadGrants(ctx context.Context, auth *layoutv1.RelayAuthorization, user string, dataHash []byte) (GrantsEnded, error) {
	if err := c.pool.checkOpen(); err != nil {
		return GrantsEnded{}, err
	}
	return endReadGrants(ctx, c.svc, c.opts, auth, user, dataHash)
}

// endReadGrants is EndReadGrants through svc.
func endReadGrants(ctx context.Context, svc layoutv1.LayoutServiceClient, opts Options, auth *layoutv1.RelayAuthorization, user string, dataHash []byte) (GrantsEnded, error) {
	var resp *layoutv1.EndReadGrantsResponse
	err := retryControlPlane(ctx, opts, "end read grants", isTransient, func(c context.Context) error {
		var e error
		resp, e = svc.EndReadGrants(c, &layoutv1.EndReadGrantsRequest{User: user, DataHash: dataHash, Authorization: auth})
		return e
	})
	if status.Code(err) == codes.NotFound {
		return GrantsEnded{}, ErrNoSuchFile
	}
	if err != nil {
		return GrantsEnded{}, fmt.Errorf("transfer: end the read grants of %x: %w", dataHash, err)
	}
	if behind := resp.GetGrantsCutoff() - clockNow().Unix(); auth == nil && behind > 0 {
		log.Printf("transfer: WARN end read grants of %x: this clock is %s behind the layout's: an end of links relayed from it would leave grants signed in that gap open",
			dataHash, time.Duration(behind)*time.Second)
	}
	return GrantsEnded{FileID: resp.GetFileId(), Cutoff: time.Unix(resp.GetGrantsCutoff(), 0).UTC()}, nil
}
