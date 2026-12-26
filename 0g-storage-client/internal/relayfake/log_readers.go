package relayfake

import (
	"bytes"
	"cmp"
	"net/http"
	"slices"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// LogReaders are the log readers the signer user's account made, as the
// fake keeps them, in (reader, label) order. As for upload grants, each
// signer is an account of its own.
func (r *Relayer) LogReaders(user common.Address) []relaywire.LogReaderGrant {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.logReaders[user])
}

// compareLogReaders orders log readers by reader, then label.
func compareLogReaders(a, b relaywire.LogReaderGrant) int {
	return cmp.Or(cmp.Compare(a.Reader, b.Reader), bytes.Compare(a.Label, b.Label))
}

// logReaderTarget reads a log-reader route's reader and label, refusing
// either malformed, or no label, 400, as the relayer does.
func (r *Relayer) logReaderTarget(w http.ResponseWriter, req *http.Request) (string, []byte, bool) {
	reader := req.PathValue("reader")
	label, err := relaywire.ParseLabel(req.URL.Query().Get("label"))
	if id, ok := account.CanonicalID(reader); !ok || id != reader || err != nil || len(label) == 0 {
		r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
		return "", nil, false
	}
	return reader, label, true
}

// grantLogReader answers PUT /v1/log-readers/{reader}?label=, signed
// GrantLogReader over the reader and the label: a repeat keeps when the
// grant was made.
func (r *Relayer) grantLogReader(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "grant log reader")
	reader, label, ok := r.logReaderTarget(w, req)
	if !ok {
		return
	}
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.GrantLogReader, Grantee: reader, Label: label, SignedAt: at}
	})
	if !ok {
		return
	}
	g := relaywire.LogReaderGrant{Reader: reader, Label: label, CreatedAt: r.now().Unix()}
	gs := r.logReaders[user]
	if i, found := slices.BinarySearchFunc(gs, g, compareLogReaders); found {
		g.CreatedAt = gs[i].CreatedAt
	} else {
		r.logReaders[user] = slices.Insert(gs, i, g)
	}
	r.answer(w, 200, g, nil)
}

// revokeLogReader answers DELETE /v1/log-readers/{reader}?label=, signed
// RevokeLogReader: whether there was such a grant.
func (r *Relayer) revokeLogReader(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "revoke log reader")
	reader, label, ok := r.logReaderTarget(w, req)
	if !ok {
		return
	}
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.RevokeLogReader, Grantee: reader, Label: label, SignedAt: at}
	})
	if !ok {
		return
	}
	gs := r.logReaders[user]
	i, found := slices.BinarySearchFunc(gs, relaywire.LogReaderGrant{Reader: reader, Label: label}, compareLogReaders)
	if found {
		r.logReaders[user] = slices.Delete(gs, i, i+1)
	}
	r.answer(w, 200, relaywire.LogReaderRevoked{Revoked: found}, nil)
}

// listLogReaders answers GET /v1/log-readers?afterReader=&afterLabel=,
// signed ListLogReaders: the signer's log readers after the cursor, at most
// LogReadersPage of them (0: 1,000).
func (r *Relayer) listLogReaders(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "log readers")
	q := req.URL.Query()
	afterLabel, err := relaywire.ParseLabel(q.Get("afterLabel"))
	if err != nil {
		r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
		return
	}
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.ListLogReaders, SignedAt: at}
	})
	if !ok {
		return
	}
	page := cmp.Or(r.LogReadersPage, 1000)
	a := relaywire.LogReaders{Readers: []relaywire.LogReaderGrant{}}
	after := relaywire.LogReaderGrant{Reader: q.Get("afterReader"), Label: afterLabel}
	for _, g := range r.logReaders[user] {
		if after.Reader != "" && compareLogReaders(g, after) <= 0 {
			continue
		}
		if len(a.Readers) == page {
			a.More = true
			break
		}
		a.Readers = append(a.Readers, g)
	}
	r.answer(w, 200, a, nil)
}
