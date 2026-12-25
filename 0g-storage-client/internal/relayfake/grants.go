package relayfake

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// UploadGrants are the upload grants the signer user's account holds, as
// the fake keeps them, in (grantee, label) order. The fake models no
// account: each signer is an account of its own, managing its grants.
func (r *Relayer) UploadGrants(user common.Address) []relaywire.UploadGrant {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.grants[user])
}

// compareGrants orders grants by grantee, then label.
func compareGrants(a, b relaywire.UploadGrant) int {
	return cmp.Or(cmp.Compare(a.Grantee, b.Grantee), bytes.Compare(a.Label, b.Label))
}

// grantTarget reads a grant route's grantee and label, refusing either
// malformed 400, as the relayer does.
func (r *Relayer) grantTarget(w http.ResponseWriter, req *http.Request) (string, []byte, bool) {
	grantee := req.PathValue("grantee")
	label, err := relaywire.ParseLabel(req.URL.Query().Get("label"))
	if id, ok := account.CanonicalID(grantee); !ok || id != grantee || err != nil {
		r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
		return "", nil, false
	}
	return grantee, label, true
}

// grantUpload answers PUT /v1/grants/{grantee}?label=, signed GrantUpload
// over the grantee, the label and the body's cap: a repeat replaces the cap
// and keeps when the grant was made.
func (r *Relayer) grantUpload(w http.ResponseWriter, req *http.Request, body []byte) {
	r.calls = append(r.calls, "grant")
	grantee, label, ok := r.grantTarget(w, req)
	if !ok {
		return
	}
	var b relaywire.GrantRequest
	if err := json.Unmarshal(body, &b); err != nil {
		r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
		return
	}
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.GrantUpload, Grantee: grantee, Label: label, DailyByteCap: uint64(b.DailyByteCap), SignedAt: at}
	})
	if !ok {
		return
	}
	g := relaywire.UploadGrant{Grantee: grantee, Label: label, DailyByteCap: b.DailyByteCap, CreatedAt: r.now().Unix()}
	gs := r.grants[user]
	if i, found := slices.BinarySearchFunc(gs, g, compareGrants); found {
		gs[i].DailyByteCap, g.CreatedAt = g.DailyByteCap, gs[i].CreatedAt
	} else {
		r.grants[user] = slices.Insert(gs, i, g)
	}
	r.answer(w, 200, g, nil)
}

// revokeUpload answers DELETE /v1/grants/{grantee}?label=, signed
// RevokeUpload: whether there was such a grant.
func (r *Relayer) revokeUpload(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "revoke")
	grantee, label, ok := r.grantTarget(w, req)
	if !ok {
		return
	}
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.RevokeUpload, Grantee: grantee, Label: label, SignedAt: at}
	})
	if !ok {
		return
	}
	gs := r.grants[user]
	i, found := slices.BinarySearchFunc(gs, relaywire.UploadGrant{Grantee: grantee, Label: label}, compareGrants)
	if found {
		r.grants[user] = slices.Delete(gs, i, i+1)
	}
	r.answer(w, 200, relaywire.GrantRevoked{Revoked: found}, nil)
}

// listUploadGrants answers GET /v1/grants?afterGrantee=&afterLabel=,
// signed ListUploadGrants: the signer's grants after the cursor, at most
// GrantsPage of them (0: 1,000).
func (r *Relayer) listUploadGrants(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "grants")
	q := req.URL.Query()
	afterLabel, err := relaywire.ParseLabel(q.Get("afterLabel"))
	if err != nil {
		r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
		return
	}
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.ListUploadGrants, SignedAt: at}
	})
	if !ok {
		return
	}
	page := cmp.Or(r.GrantsPage, 1000)
	a := relaywire.UploadGrants{Grants: []relaywire.UploadGrant{}}
	after := relaywire.UploadGrant{Grantee: q.Get("afterGrantee"), Label: afterLabel}
	for _, g := range r.grants[user] {
		if after.Grantee != "" && compareGrants(g, after) <= 0 {
			continue
		}
		if len(a.Grants) == page {
			a.More = true
			break
		}
		a.Grants = append(a.Grants, g)
	}
	r.answer(w, 200, a, nil)
}
