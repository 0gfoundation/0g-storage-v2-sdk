package relayfake

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// serveData stores data as an available upload of the zero user.
func (r *Relayer) serveData(t *testing.T, data []byte) *Upload {
	return r.serveDataAs(t, common.Address{}, data)
}

// serveDataAs stores data as an available upload of user, as a finished
// upload through the API leaves it.
func (r *Relayer) serveDataAs(t *testing.T, user common.Address, data []byte) *Upload {
	t.Helper()
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), r.ChunkSize)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	u := &Upload{FileID: uint64(len(r.uploads) + 1), User: user, DataHash: common.Hash(sum.DataHash), Size: int64(len(data)), Leaves: sum.Leaves,
		Stored: map[int]uint64{}, Data: map[int][]byte{}, Issued: map[uint64]bool{}, Available: true}
	for i := range sum.Leaves {
		u.Data[i] = data[i*int(r.ChunkSize) : min((i+1)*int(r.ChunkSize), len(data))]
	}
	r.uploads = append(r.uploads, u)
	return u
}

// ask posts a hot ticket request for hash with body b and the given
// headers, answering its status and body.
func ask(t *testing.T, r *Relayer, hash common.Hash, b relaywire.HotRequest, header map[string]string) (int, relaywire.Error, []byte) {
	t.Helper()
	body, _ := json.Marshal(b)
	req, _ := http.NewRequest(http.MethodPost, r.URL()+"/v1/hot/"+hex.EncodeToString(hash[:]), bytes.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var e relaywire.Error
	_ = json.Unmarshal(raw, &e)
	return resp.StatusCode, e, raw
}

// signedHeaders signs st with k as a client does.
func signedHeaders(t *testing.T, k *ecdsa.PrivateKey, st relayauth.Statement) map[string]string {
	t.Helper()
	sig, err := relayauth.Sign(Domain, st, k)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"X-0G-Signed-At": strconv.FormatUint(st.SignedAt, 10), "X-0G-Signature": "0x" + hex.EncodeToString(sig)}
}

// An unsigned ask is anonymous and still served; its body's grant, owner
// and list are recorded as sent.
func TestUnsignedAskIsAnonymous(t *testing.T) {
	r := New(t)
	r.AddHotNode(t, 7)
	u := r.serveData(t, []byte("the quick brown fox"))
	grant, owner, list := strings.Repeat("A", 152), "11111111-2222-4333-8444-555555555555", []byte("a list's bytes")
	if st, _, raw := ask(t, r, u.DataHash, relaywire.HotRequest{Grant: grant, Owner: owner, ObjectList: list}, nil); st != 200 {
		t.Fatalf("anonymous ask = %d %s; want 200", st, raw)
	}
	got := r.TicketAsks()
	if len(got) != 1 || !got[0].Anonymous || got[0].User != (common.Address{}) || got[0].Grant != grant ||
		got[0].Owner != owner || !bytes.Equal(got[0].ObjectList, list) || got[0].At.IsZero() {
		t.Fatalf("asks %+v; want one anonymous ask carrying the grant, owner and list", got)
	}
}

// A request carrying either signature header is signed and must verify:
// X-0G-Signed-At alone is AUTHORIZATION_MISSING, a bad signature
// AUTHORIZATION_INVALID, and neither is recorded as an ask.
func TestASignatureHeaderMustVerify(t *testing.T) {
	r := New(t)
	r.AddHotNode(t, 7)
	u := r.serveData(t, []byte("the quick brown fox"))
	now := strconv.FormatInt(time.Now().Unix(), 10)
	for _, tc := range []struct {
		header map[string]string
		reason string
	}{
		{map[string]string{"X-0G-Signed-At": now}, "AUTHORIZATION_MISSING"},
		{map[string]string{"X-0G-Signed-At": now, "X-0G-Signature": "0x" + strings.Repeat("ab", 65)}, "AUTHORIZATION_INVALID"},
	} {
		if st, e, _ := ask(t, r, u.DataHash, relaywire.HotRequest{}, tc.header); st != 401 || e.Reason != tc.reason {
			t.Errorf("ask with %v = %d %+v; want 401 %s", tc.header, st, e, tc.reason)
		}
	}
	if got := r.TicketAsks(); len(got) != 0 {
		t.Fatalf("asks %+v; want none recorded", got)
	}
	k, _ := crypto.GenerateKey()
	st := relayauth.Statement{Kind: relayauth.HotDownload, DataHash: u.DataHash, SignedAt: uint64(time.Now().Unix())}
	if code, _, raw := ask(t, r, u.DataHash, relaywire.HotRequest{}, signedHeaders(t, k, st)); code != 200 {
		t.Fatalf("signed ask = %d %s", code, raw)
	}
	if got := r.TicketAsks(); len(got) != 1 || got[0].Anonymous || got[0].User != crypto.PubkeyToAddress(k.PublicKey) {
		t.Fatalf("asks %+v; want the signer's", got)
	}
}

// OnPick chooses the provider a ticket names, an avoided one too, as the
// layout does for an outside reader; a pick naming no node is NO_HOT_NODE.
func TestPickNamesAnAvoidedNode(t *testing.T) {
	r := New(t)
	r.AddHotNode(t, 7)
	r.AddHotNode(t, 8)
	u := r.serveData(t, []byte("the quick brown fox"))
	pick := uint64(7)
	r.OnPick = func(_ *Upload, ask TicketAsk, _ time.Time) uint64 { return pick }
	var a relaywire.HotTicket
	st, _, raw := ask(t, r, u.DataHash, relaywire.HotRequest{Avoid: []relaywire.Decimal{7}}, nil)
	if err := json.Unmarshal(raw, &a); st != 200 || err != nil || a.ProviderID != 7 {
		t.Fatalf("ask avoiding 7 picked 7 = %d %s; want a ticket for provider 7", st, raw)
	}
	pick = 9
	if st, e, _ := ask(t, r, u.DataHash, relaywire.HotRequest{}, nil); st != 503 || e.Reason != "NO_HOT_NODE" {
		t.Fatalf("a pick of no node = %d %+v; want 503 NO_HOT_NODE", st, e)
	}
}

// A refusal's ChangedAt is the answer's changedAt.
func TestRefusalCarriesChangedAt(t *testing.T) {
	r := New(t)
	u := r.serveData(t, []byte("the quick brown fox"))
	r.OnTicket = func(*Upload, TicketAsk) *Refusal {
		return &Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_MISMATCH", ChangedAt: 1000}
	}
	if st, e, _ := ask(t, r, u.DataHash, relaywire.HotRequest{}, nil); st != 401 || e.ChangedAt != 1000 {
		t.Fatalf("refusal = %d %+v; want 401 carrying changedAt 1000", st, e)
	}
}

// signedCall sends method to /v1/files/<hash>/<suffix> signed with k as a
// kind statement at signedAt, ?object=true for a PublishObject, answering
// its status and body.
func signedCall(t *testing.T, r *Relayer, k *ecdsa.PrivateKey, method string, hash common.Hash, suffix string, kind relayauth.Kind, signedAt uint64) (int, []byte) {
	t.Helper()
	url := r.URL() + "/v1/files/" + hex.EncodeToString(hash[:]) + "/" + suffix
	if kind == relayauth.PublishObject {
		url += "?object=true"
	}
	req, _ := http.NewRequest(method, url, nil)
	for h, v := range signedHeaders(t, k, relayauth.Statement{Kind: kind, DataHash: hash, SignedAt: signedAt}) {
		req.Header.Set(h, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

// A change signed at or before changedAt is refused with changedAt, a
// same-state call is a success that writes nothing, and the answer names
// the file, its state and its account.
func TestVisibilityOrdering(t *testing.T) {
	r := New(t)
	k, _ := crypto.GenerateKey()
	user := crypto.PubkeyToAddress(k.PublicKey)
	u := r.serveDataAs(t, user, []byte("the quick brown fox"))
	now := uint64(time.Now().Unix())
	st, raw := signedCall(t, r, k, http.MethodPut, u.DataHash, "public", relayauth.Publish, now)
	var v relaywire.Visibility
	if err := json.Unmarshal(raw, &v); st != 200 || err != nil || v != (relaywire.Visibility{FileID: relaywire.Decimal(u.FileID), Public: true, AccountID: AccountID(user)}) {
		t.Fatalf("publish = %d %s", st, raw)
	}
	st, raw = signedCall(t, r, k, http.MethodDelete, u.DataHash, "public", relayauth.Unpublish, now) // the same second
	var e relaywire.Error
	_ = json.Unmarshal(raw, &e)
	if st != 401 || e.Reason != "AUTHORIZATION_MISMATCH" || e.ChangedAt != int64(now) || !r.Visibility(u.FileID).Public {
		t.Fatalf("unpublish in the same second = %d %+v; want 401 MISMATCH carrying changedAt %d, the file still public", st, e, now)
	}
	if st, _ := signedCall(t, r, k, http.MethodPut, u.DataHash, "public", relayauth.Publish, now+5); st != 200 || r.Visibility(u.FileID).ChangedAt != int64(now) {
		t.Fatalf("a same-state publish = %d, changedAt %d; want success with no write", st, r.Visibility(u.FileID).ChangedAt)
	}
	if st, _ := signedCall(t, r, k, http.MethodPut, u.DataHash, "public", relayauth.PublishObject, now+6); st != 200 ||
		r.Visibility(u.FileID) != (FileVisibility{Public: true, Object: true, ChangedAt: int64(now + 6)}) {
		t.Fatalf("publish as an object = %d, %+v", st, r.Visibility(u.FileID))
	}
	if got := r.VisibilityAsks(); len(got) != 4 || got[3] != (VisibilityAsk{Kind: relayauth.PublishObject, User: user, SignedAt: now + 6, Hash: u.DataHash}) {
		t.Fatalf("asks %+v", got)
	}
}

// A plan applying the change before refusing answers the refusal, the
// change made, as a reply lost after the layout applied it.
func TestVisibilityPlanAppliesThenRefuses(t *testing.T) {
	r := New(t)
	k, _ := crypto.GenerateKey()
	u := r.serveDataAs(t, crypto.PubkeyToAddress(k.PublicKey), []byte("the quick brown fox"))
	r.OnVisibility = func(*Upload, relayauth.Kind) *VisibilityPlan {
		return &VisibilityPlan{Applied: true, Refuse: &Refusal{Status: 503, Code: "Unavailable", Retry: true}}
	}
	if st, _ := signedCall(t, r, k, http.MethodPut, u.DataHash, "public", relayauth.Publish, uint64(time.Now().Unix())); st != 503 || !r.Visibility(u.FileID).Public {
		t.Fatalf("publish = %d, %+v; want 503 with the file public", st, r.Visibility(u.FileID))
	}
}

// Only the signer's own upload of the hash is changed: another user's is
// not found.
func TestVisibilityOfAnotherUsersFileIsNotFound(t *testing.T) {
	r := New(t)
	u := r.serveData(t, []byte("the quick brown fox"))
	k, _ := crypto.GenerateKey()
	if st, _ := signedCall(t, r, k, http.MethodPut, u.DataHash, "public", relayauth.Publish, uint64(time.Now().Unix())); st != 404 || r.Visibility(u.FileID).Public {
		t.Fatalf("publish of another user's file = %d; want 404, nothing changed", st)
	}
}

// EndReadGrants sets the cutoff to its signedAt, capped at the fake's
// clock, and never moves it back; it never touches changedAt.
func TestEndGrantsCutoffNeverMovesBack(t *testing.T) {
	r := New(t)
	k, _ := crypto.GenerateKey()
	u := r.serveDataAs(t, crypto.PubkeyToAddress(k.PublicKey), []byte("the quick brown fox"))
	r.SetVisibility(u.FileID, FileVisibility{Public: true, ChangedAt: 5})
	now := uint64(time.Now().Unix())
	st, raw := signedCall(t, r, k, http.MethodDelete, u.DataHash, "grants", relayauth.EndReadGrants, now)
	var g relaywire.GrantsEnded
	if err := json.Unmarshal(raw, &g); st != 200 || err != nil || g != (relaywire.GrantsEnded{FileID: relaywire.Decimal(u.FileID), GrantsCutoff: int64(now)}) {
		t.Fatalf("end grants = %d %s; want cutoff %d", st, raw, now)
	}
	st, raw = signedCall(t, r, k, http.MethodDelete, u.DataHash, "grants", relayauth.EndReadGrants, now-10)
	if err := json.Unmarshal(raw, &g); st != 200 || err != nil || g.GrantsCutoff != int64(now) {
		t.Fatalf("an older end grants = %d %s; want cutoff still %d", st, raw, now)
	}
	if v := r.Visibility(u.FileID); v != (FileVisibility{Public: true, ChangedAt: 5, GrantsCutoff: int64(now)}) {
		t.Fatalf("row %+v; want the cutoff alone changed", v)
	}
	r.Skew = -time.Minute
	if st, raw = signedCall(t, r, k, http.MethodDelete, u.DataHash, "grants", relayauth.EndReadGrants, now+120); st != 200 || r.Visibility(u.FileID).GrantsCutoff > int64(now)+1 {
		t.Fatalf("end grants signed ahead = %d %s, cutoff %d; want it capped at the fake's clock", st, raw, r.Visibility(u.FileID).GrantsCutoff)
	}
}

// A listing names each file's public and object bits.
func TestListingCarriesVisibility(t *testing.T) {
	r := New(t)
	k, _ := crypto.GenerateKey()
	user := crypto.PubkeyToAddress(k.PublicKey)
	a := r.serveDataAs(t, user, []byte("the quick brown fox"))
	b := r.serveDataAs(t, user, []byte("jumps over the lazy dog"))
	if st, raw := signedCall(t, r, k, http.MethodPut, a.DataHash, "public", relayauth.PublishObject, uint64(time.Now().Unix())); st != 200 {
		t.Fatalf("publish = %d %s", st, raw)
	}
	req, _ := http.NewRequest(http.MethodGet, r.URL()+"/v1/files", nil)
	for h, v := range signedHeaders(t, k, relayauth.Statement{Kind: relayauth.List, SignedAt: uint64(time.Now().Unix())}) {
		req.Header.Set(h, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var l relaywire.Listing
	if err := json.NewDecoder(resp.Body).Decode(&l); err != nil || len(l.Files) != 2 {
		t.Fatalf("listing %+v, %v", l, err)
	}
	for _, f := range l.Files {
		want := uint64(f.FileID) == a.FileID
		if f.Public != want || f.Object != want || uint64(f.FileID) != a.FileID && uint64(f.FileID) != b.FileID {
			t.Errorf("listed %+v; want public and object %v", f, want)
		}
	}
}

// send makes method on path with body and the given headers, answering its
// status.
func send(t *testing.T, r *Relayer, method, path string, body []byte, header map[string]string) int {
	t.Helper()
	req, _ := http.NewRequest(method, r.URL()+path, bytes.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// LB-30: a begin is verified against the Upload statement over the owner and
// label its body names, and a delete against the Delete statement over its
// query's label: a statement signed without them recovers to another signer,
// whose upload is another file and who holds nothing to delete.
func TestOwnerAndLabelAreVerified(t *testing.T) {
	r := New(t)
	k, _ := crypto.GenerateKey()
	me := crypto.PubkeyToAddress(k.PublicKey)
	owner, label := "0193a8f0-6c1e-7a00-8000-00000000000a", []byte("zg-kv")
	sum, _ := datahash.Compute(bytes.NewReader([]byte("abcd")), 4, r.ChunkSize)
	h, size, now := common.Hash(sum.DataHash), int64(4), uint64(time.Now().Unix())
	body, _ := json.Marshal(relaywire.BeginRequest{FileSize: &size, DataHash: relaywire.Hash(h[:]), ChunkHashes: datahash.Pack(sum.Leaves),
		Owner: owner, Label: label})
	signed := relayauth.Statement{Kind: relayauth.Upload, Owner: owner, Label: label, DataHash: h, FileSize: 4, SignedAt: now}
	unlabelled := relayauth.Statement{Kind: relayauth.Upload, DataHash: h, FileSize: 4, SignedAt: now}
	for _, st := range []relayauth.Statement{signed, unlabelled} {
		if code := send(t, r, http.MethodPost, "/v1/uploads", body, signedHeaders(t, k, st)); code != 200 {
			t.Fatalf("begin = %d", code)
		}
	}
	if u := r.Upload(1); u.User != me || u.Owner != owner || !bytes.Equal(u.Label, label) {
		t.Fatalf("upload 1 = %+v; want %s's, for %s, labelled %q", u, me, owner, label)
	}
	if u := r.Upload(2); u == nil || u.User == me {
		t.Fatalf("upload 2 = %+v; want another signer's file", u)
	}
	path := "/v1/files/" + hex.EncodeToString(h[:]) + "?label=" + hex.EncodeToString(label)
	del := relayauth.Statement{Kind: relayauth.Delete, Label: label, DataHash: h, SignedAt: now}
	for _, tc := range []struct {
		path string
		st   relayauth.Statement
		want int
	}{
		{path, relayauth.Statement{Kind: relayauth.Delete, DataHash: h, SignedAt: now}, 404},
		{path + "&expectedFileId=2", del, 404},
		{path + "&expectedFileId=1", del, 200},
	} {
		if code := send(t, r, http.MethodDelete, tc.path, nil, signedHeaders(t, k, tc.st)); code != tc.want {
			t.Errorf("DELETE %s = %d, want %d", tc.path, code, tc.want)
		}
	}
	if u := r.Upload(1); !u.Deleted {
		t.Fatalf("upload 1 = %+v; want it deleted", u)
	}
}
