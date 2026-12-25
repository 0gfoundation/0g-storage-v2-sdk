package relayfake

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"net/http"
	"strconv"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// listUploads answers GET /v1/uploads?label=&from=&limit=, signed
// ListUploads over the label: the signer's account's uploads under it not
// deleted, from position from, in first-position order, at most limit of
// them (0: 1,000); complete_through the fake's next position, or a
// truncated page's last start + 1. The fake knows no accounts: the
// signer's account's uploads are those it made for itself and those made
// naming AccountID of it as their owner. The owner is always active, never
// erased, and RegistryID names the fake's database.
func (r *Relayer) listUploads(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "uploads")
	q := req.URL.Query()
	label, err := relaywire.ParseLabel(q.Get("label"))
	from, ferr := strconv.ParseUint(cmp.Or(q.Get("from"), "0"), 10, 64)
	limit, lerr := strconv.ParseUint(cmp.Or(q.Get("limit"), "0"), 10, 32)
	if err != nil || len(label) == 0 || ferr != nil || lerr != nil {
		r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
		return
	}
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.ListUploads, Label: label, SignedAt: at}
	})
	if !ok {
		return
	}
	page := int(cmp.Or(limit, 1000))
	a := relaywire.UploadListing{Uploads: []relaywire.ListedUpload{}, CompleteThrough: relaywire.Decimal(r.nextPos), State: relaywire.OwnerActive,
		RegistryID: hex.EncodeToString(r.RegistryID[:])}
	for _, u := range r.uploads {
		mine := u.Owner == AccountID(user) || u.Owner == "" && u.User == user
		if !mine || u.Deleted || !bytes.Equal(u.Label, label) || u.StartPos < from {
			continue
		}
		if len(a.Uploads) == page {
			a.CompleteThrough = a.Uploads[page-1].StartPos + 1
			break
		}
		l := relaywire.ListedUpload{FileID: relaywire.Decimal(u.FileID), StartPos: relaywire.Decimal(u.StartPos), Status: relaywire.UploadPending,
			UploaderAccount: AccountID(u.User), UploaderKey: u.User.Hex(), FileSize: u.Size, DataHash: relaywire.Hash(u.DataHash),
			ChunkHashes: datahash.Pack(u.Leaves), SubmittedAt: 1_790_000_000 + int64(u.FileID), Positions: []relaywire.Decimal{}}
		if u.Available {
			l.Status = relaywire.UploadAvailable
			for i := range u.Leaves {
				l.Positions = append(l.Positions, relaywire.Decimal(u.Stored[i]))
			}
		}
		a.Uploads = append(a.Uploads, l)
	}
	r.answer(w, 200, a, nil)
}
