// Package relayfake is a relayer's HTTP API in memory, over a layout it
// models simply, for the tests of the client's relayer mode: it recovers
// every statement's signer and checks it is fresh on its own clock, mints a
// write permission per begin and refuses a part carrying an older one,
// checks each chunk against its leaf, probes a completion with the moved
// map it is given, and records every call. Hooks plan a part's answer and a
// completion's. Hot nodes, each its own server, serve stored files on the
// tickets the fake hands out; the fake itself serves no file, as the
// relayer serves none.
package relayfake

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// Domain is the domain the fake checks statements under: chain 16602's, its
// verifying contract an address standing in for StoragePayouts.
var Domain = relayauth.Domain{ChainID: 16602, VerifyingContract: common.HexToAddress("0x8A3366F6E2F44DaDa740Ea725C24F11a180CCEcD")}

// Upload is an upload as the fake keeps it: the account it is for as its
// begin named it ("" for the signer's own) and its label, each stored
// chunk's position and bytes, the positions issued to the file, and how many
// permissions were minted for it (each begin mints one).
type Upload struct {
	FileID    uint64
	User      common.Address
	Owner     string
	Label     []byte
	DataHash  common.Hash
	Size      int64
	Leaves    []datahash.Hash
	StartPos  uint64
	Stored    map[int]uint64
	Data      map[int][]byte
	Issued    map[uint64]bool
	Minted    int
	Available bool
	Deleted   bool
}

// Refusal is an answer other than success (relayer-design.md §6.5).
type Refusal struct {
	Status       int
	Code, Reason string
	Retry        bool
	RetryAfter   int // seconds; 0 sends none
	Missing      relaywire.ChunkRanges
	// AccountReason, ResetsAt and ConsoleURL are an account refusal's.
	AccountReason string
	ResetsAt      int64
	ConsoleURL    string
	// ChangedAt is an AUTHORIZATION_MISMATCH's changedAt, unix seconds; 0
	// sends none.
	ChangedAt int64
}

// PartPlan is how the fake answers a part: it stores the part's first Store
// chunks (all when nil), each at its reservation position or where Move
// says, waits Delay, then answers success, or Refuse with what it stored, or
// hangs up without an answer.
type PartPlan struct {
	Store  *int
	Move   map[int]uint64
	Delay  time.Duration
	Refuse *Refusal
	HangUp bool
}

// DownloadPlan is how a hot node answers a download: it sends the file's
// bytes before CutAt, an offset, then cuts the connection, as a node whose
// read fails mid-stream does, or with Stall sends nothing more until
// its client goes (a Stall at or before the first byte asked sends the
// headers alone); it names ETag in place of the content's, and with
// IgnoreIfMatch serves whatever If-Match names. Extra follows the file's
// bytes, counted in their Content-Length, or sent chunked, without one.
// Overstate adds to the Content-Length bytes the fake never sends. Flip
// flips the first byte the answer sends, as a faulty node might.
// CutLast cuts the connection after the last byte, before a chunked
// answer's end. Refuse answers a refusal in place of the bytes, HangUp
// hangs up with no answer, as a dead hot node does, and Mute answers
// nothing, headers neither, until its client goes.
type DownloadPlan struct {
	Refuse        *Refusal
	HangUp        bool
	Mute          bool
	CutAt         int64
	CutLast       bool
	Stall         bool
	ETag          string
	IgnoreIfMatch bool
	Extra         []byte
	Chunked       bool
	Overstate     int64
	Flip          bool
}

// Asked is what a download asked for: its Range and If-Match, of the hot
// node of a provider id.
type Asked struct {
	Provider       uint64
	Range, IfMatch string
}

// TicketAsk is what a hot ticket request carried: its signer (zero when
// Anonymous, sent with neither signature header), the providers whose hot
// nodes it avoids, its body's grant, owner, file id and object list, and
// when the fake received it.
type TicketAsk struct {
	User       common.Address
	Anonymous  bool
	Avoid      []uint64
	Grant      string
	Owner      string
	FileID     uint64
	ObjectList []byte
	At         time.Time
}

// FileVisibility is one upload's visibility row as the fake keeps it:
// whether it is public, and as an object; the account that pays for its
// downloads, "" each reader's own, and when the last agreement to pay for it,
// or stop, was signed; when it last changed and its grant cutoff, unix
// seconds, 0 for never and none.
type FileVisibility struct {
	Public, Object bool
	PaidBy         string
	PayerSignedAt  int64
	ChangedAt      int64
	GrantsCutoff   int64
}

// VisibilityAsk is one signed visibility request, or a StopPaying: its
// statement's kind, signer, signedAt, hash and, a publish's, payer.
type VisibilityAsk struct {
	Kind     relayauth.Kind
	User     common.Address
	SignedAt uint64
	Hash     common.Hash
	PaidBy   string
}

// VisibilityPlan answers a visibility request: with Applied the change is
// made as the fake makes it, then Refuse answered, as a reply lost after
// the layout applied it; without, Refuse is answered with nothing changed.
type VisibilityPlan struct {
	Refuse  *Refusal
	Applied bool
}

// AccountID is the account id the fake gives user's account, which it does
// not otherwise know: a UUID ending in the address's last 12 hex digits.
func AccountID(user common.Address) string {
	return "00000000-0000-4000-8000-" + hex.EncodeToString(user[14:])
}

// ListAsk is what a listing asked for: the user who signed it, and its
// query, as sent.
type ListAsk struct {
	User  common.Address
	Query string
}

// HotNode is a hot node the fake hands tickets for: its provider id and its
// own server, which serves a stored file to a GET carrying one of its
// tickets for that file, OnHotGet planning each answer; any other ticket is
// refused 401 TICKET_INVALID.
type HotNode struct {
	ProviderID uint64
	srv        *httptest.Server
}

// URL is the node's base URL, http:// on loopback.
func (n *HotNode) URL() string { return n.srv.URL }

// ticket is a ticket the fake handed out: whose, for which file, at which
// provider's node.
type ticket struct {
	user     common.Address
	hash     common.Hash
	provider uint64
}

// Chunks is a PartPlan's Store of n chunks.
func Chunks(n int) *int { return &n }

// Begin is what a begin asked for.
type Begin struct {
	Resume bool
	Moved  map[int]uint64
}

// Relayer is the fake. Its exported fields are set before the client runs.
// The hooks run while the fake serves a request, holding its lock: they read
// the upload they are given, never the fake's accessors.
type Relayer struct {
	ChunkSize, MaxFileSize, MaxPartBytes int64
	// Skew is the fake's clock ahead of the local one; Drift moves it on
	// while the fake serves.
	Skew  time.Duration
	drift atomic.Int64
	// Corrupt flips a byte of every download.
	Corrupt bool
	OnBegin func(u *Upload)
	// OnBegun may change a begin's answer before it is sent.
	OnBegun func(a *relaywire.Begun)
	// OnWritten may change a part's answer, or what a part that ended early
	// carries, before it is sent.
	OnWritten  func(w *relaywire.Written)
	OnPart     func(u *Upload, from, n int) *PartPlan
	OnComplete func(u *Upload) *Refusal
	// OnTicket may refuse a hot ticket request for u, as ask carried it;
	// nil hands a ticket. The fake keeps no read rule: it serves any stored
	// file to anyone, signed or not, and tests refuse through OnTicket.
	OnTicket func(u *Upload, ask TicketAsk) *Refusal
	// OnPick names the provider a ticket is for, even one ask avoids, as the
	// layout does for an outside reader; a provider no hot node is is 503
	// NO_HOT_NODE. Nil, or 0, names the first hot node added that is not
	// avoided, or refuses 503 NO_HOT_NODE when none is left.
	OnPick func(u *Upload, ask TicketAsk, now time.Time) uint64
	// OnRequest sees every request to the fake first, headers included.
	OnRequest func(req *http.Request)
	// OnVisibility may plan the answer to a visibility request of kind for
	// u; nil, or a nil plan, answers as the relayer does (§5.3).
	OnVisibility func(u *Upload, kind relayauth.Kind) *VisibilityPlan
	// AccountOf names user's account in a visibility answer; nil is
	// AccountID.
	AccountOf func(user common.Address) string
	// OnTicketed may change a ticket's answer before it is sent.
	OnTicketed func(a *relaywire.HotTicket)
	// OnHotGet plans a hot node's answer to a GET of u.
	OnHotGet func(u *Upload, provider uint64) *DownloadPlan
	// Standings are what GET /v1/standing answers, by the signer of its
	// Standing statement; another signer serves, unlimited by a budget.
	// StandingRefuse, when set, answers every signed standing with it
	// instead.
	Standings      map[common.Address]relaywire.Standing
	StandingRefuse *Refusal
	// Prices are what GET /v1/prices answers anyone; PricesRefuse, when
	// set, is answered instead, to the next PricesRefuseTimes requests, or
	// to every one while that is 0.
	Prices            relaywire.Prices
	PricesRefuse      *Refusal
	PricesRefuseTimes int
	// GrantsPage is the most grants GET /v1/grants answers a page; 0 is the
	// relayer's 1,000.
	GrantsPage int
	// LogReadersPage is the most log readers GET /v1/log-readers answers a
	// page; 0 is the relayer's 1,000.
	LogReadersPage int
	// RegistryID is the registry id GET /v1/uploads names.
	RegistryID [16]byte

	mu        sync.Mutex
	uploads   []*Upload
	calls     []string
	begins    []Begin
	completes []map[int]uint64
	partMints []int
	asked     []Asked
	nextPos   uint64
	srv       *httptest.Server
	hot       []*HotNode
	tickets   map[string]ticket
	ticketed  []TicketAsk
	listed    []ListAsk
	vis       map[uint64]*FileVisibility
	visAsked  []VisibilityAsk
	grants    map[common.Address][]relaywire.UploadGrant
	// logReaders are the log readers each signer's account made.
	logReaders map[common.Address][]relaywire.LogReaderGrant
}

// New starts a fake relayer of 4-byte chunks, stopped when t ends.
func New(t testing.TB) *Relayer {
	r := &Relayer{ChunkSize: 4, MaxFileSize: 1 << 30, MaxPartBytes: 256 << 20, tickets: map[string]ticket{}, vis: map[uint64]*FileVisibility{},
		grants: map[common.Address][]relaywire.UploadGrant{}, logReaders: map[common.Address][]relaywire.LogReaderGrant{}}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

// AddHotNode starts a hot node of provider, stopped when t ends; tickets
// are handed for the nodes in the order they were added.
func (r *Relayer) AddHotNode(t testing.TB, provider uint64) *HotNode {
	n := &HotNode{ProviderID: provider}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/files/{hash}", func(w http.ResponseWriter, req *http.Request) { r.hotGet(n, w, req) })
	n.srv = httptest.NewServer(mux)
	t.Cleanup(n.srv.Close)
	r.mu.Lock()
	r.hot = append(r.hot, n)
	r.mu.Unlock()
	return n
}

// TicketAsks are what each hot ticket request asked for.
func (r *Relayer) TicketAsks() []TicketAsk {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ticketed)
}

// ListAsks are what each listing asked for.
func (r *Relayer) ListAsks() []ListAsk {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.listed)
}

// Visibility is the visibility row of file id: the zero row, private, when
// it has none.
func (r *Relayer) Visibility(id uint64) FileVisibility {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v := r.vis[id]; v != nil {
		return *v
	}
	return FileVisibility{}
}

// SetVisibility sets file id's visibility row, a test's starting state.
func (r *Relayer) SetVisibility(id uint64, v FileVisibility) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vis[id] = &v
}

// VisibilityAsks are the signed visibility requests, in order.
func (r *Relayer) VisibilityAsks() []VisibilityAsk {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.visAsked)
}

// URL is the fake's base URL, http:// on loopback.
func (r *Relayer) URL() string { return r.srv.URL }

// Calls are the calls made so far: "info", "begin", "part <from>",
// "complete", "delete", "list", "ticket", "standing", "prices", "publish",
// "unpublish", "end grants", "grant", "revoke", "grants", "uploads",
// "grant log reader", "revoke log reader", "log readers".
func (r *Relayer) Calls() []string { r.mu.Lock(); defer r.mu.Unlock(); return slices.Clone(r.calls) }

// Begins are what each begin asked for.
func (r *Relayer) Begins() []Begin { r.mu.Lock(); defer r.mu.Unlock(); return slices.Clone(r.begins) }

// Completes are the moved maps each completion carried.
func (r *Relayer) Completes() []map[int]uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.completes)
}

// PartMints is the permission each part carried, by the begin that minted it
// (1 the first).
func (r *Relayer) PartMints() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.partMints)
}

// Asked is what each download asked for.
func (r *Relayer) Asked() []Asked { r.mu.Lock(); defer r.mu.Unlock(); return slices.Clone(r.asked) }

// Upload is the upload of file id.
func (r *Relayer) Upload(id uint64) *Upload {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, u := range r.uploads {
		if u.FileID == id {
			return u
		}
	}
	return nil
}

func (r *Relayer) now() time.Time {
	return time.Now().Add(r.Skew + time.Duration(r.drift.Load()))
}

// Drift moves the fake's clock d further ahead of the local one, as a client
// whose clock falls behind mid-upload sees it; safe while the fake serves.
func (r *Relayer) Drift(d time.Duration) { r.drift.Add(int64(d)) }

func (r *Relayer) answer(w http.ResponseWriter, status int, v any, header map[string]string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Date", r.now().UTC().Format(http.TimeFormat))
	for k, val := range header {
		w.Header().Set(k, val)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// refuse answers f; a part that ended early carries what it wrote.
func (r *Relayer) refuse(w http.ResponseWriter, f Refusal, wrote *relaywire.Written) {
	body := relaywire.Error{Code: f.Code, Reason: f.Reason, Message: "refused: " + f.Reason + f.Code, Retry: f.Retry, Missing: f.Missing,
		AccountReason: f.AccountReason, ResetsAt: f.ResetsAt, ConsoleURL: f.ConsoleURL, ChangedAt: f.ChangedAt}
	if wrote != nil {
		body.Stored, body.Moved = wrote.Stored, wrote.Moved
	}
	header := map[string]string{}
	if f.RetryAfter > 0 {
		header["Retry-After"] = strconv.Itoa(f.RetryAfter)
	}
	r.answer(w, f.Status, body, header)
}

// signer recovers who signed the request's statement s, or refuses it as
// stale and answers false. No X-0G-Signature is AUTHORIZATION_MISSING.
func (r *Relayer) signer(w http.ResponseWriter, req *http.Request, s func(signedAt uint64) relayauth.Statement) (common.Address, bool) {
	if req.Header.Get("X-0G-Signature") == "" {
		r.refuse(w, Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_MISSING"}, nil)
		return common.Address{}, false
	}
	at, err := strconv.ParseUint(req.Header.Get("X-0G-Signed-At"), 10, 64)
	sig, herr := hex.DecodeString(strings.TrimPrefix(req.Header.Get("X-0G-Signature"), "0x"))
	if err != nil || herr != nil {
		r.refuse(w, Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_INVALID"}, nil)
		return common.Address{}, false
	}
	if !relayauth.Within(at, r.now(), 15*time.Minute) {
		r.refuse(w, Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_EXPIRED"}, nil)
		return common.Address{}, false
	}
	addr, err := relayauth.Recover(Domain, s(at), sig)
	if err != nil {
		r.refuse(w, Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_INVALID"}, nil)
		return common.Address{}, false
	}
	return addr, true
}

func (r *Relayer) serve(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.OnRequest != nil {
		r.OnRequest(req)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, _ *http.Request) {
		r.calls = append(r.calls, "info")
		r.answer(w, 200, relaywire.Info{ChunkSize: r.ChunkSize, MaxFileSize: r.MaxFileSize, MaxChunksPerFile: 58254,
			MaxPartBytes: r.MaxPartBytes, Replicas: 3, Domain: relaywire.DomainOf(Domain)}, nil)
	})
	mux.HandleFunc("POST /v1/uploads", func(w http.ResponseWriter, req *http.Request) { r.begin(w, req, body) })
	mux.HandleFunc("PUT /v1/uploads/{fileId}/chunks/{from}", func(w http.ResponseWriter, req *http.Request) { r.part(w, req, body) })
	mux.HandleFunc("POST /v1/uploads/{fileId}/complete", func(w http.ResponseWriter, req *http.Request) { r.complete(w, req, body) })
	mux.HandleFunc("DELETE /v1/files/{hash}", r.remove)
	mux.HandleFunc("GET /v1/files", r.list)
	mux.HandleFunc("PUT /v1/files/{hash}/public", func(w http.ResponseWriter, req *http.Request) { r.visibility(w, req, body) })
	mux.HandleFunc("DELETE /v1/files/{hash}/public", func(w http.ResponseWriter, req *http.Request) { r.visibility(w, req, nil) })
	mux.HandleFunc("DELETE /v1/files/{hash}/grants", r.endGrants)
	mux.HandleFunc("DELETE /v1/files/{hash}/payer", r.stopPaying)
	mux.HandleFunc("POST /v1/hot/{hash}", func(w http.ResponseWriter, req *http.Request) { r.ticket(w, req, body) })
	mux.HandleFunc("GET /v1/standing", r.standing)
	mux.HandleFunc("PUT /v1/grants/{grantee}", func(w http.ResponseWriter, req *http.Request) { r.grantUpload(w, req, body) })
	mux.HandleFunc("DELETE /v1/grants/{grantee}", r.revokeUpload)
	mux.HandleFunc("GET /v1/grants", r.listUploadGrants)
	mux.HandleFunc("PUT /v1/log-readers/{reader}", r.grantLogReader)
	mux.HandleFunc("DELETE /v1/log-readers/{reader}", r.revokeLogReader)
	mux.HandleFunc("GET /v1/log-readers", r.listLogReaders)
	mux.HandleFunc("GET /v1/uploads", r.listUploads)
	// A route the relayer does not have is its JSON 404, as the free
	// download and a file's info are.
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { r.refuse(w, Refusal{Status: 404, Code: "NotFound"}, nil) })
	mux.HandleFunc("GET /v1/prices", func(w http.ResponseWriter, _ *http.Request) {
		r.calls = append(r.calls, "prices")
		if f := r.PricesRefuse; f != nil {
			if r.PricesRefuseTimes > 0 {
				if r.PricesRefuseTimes--; r.PricesRefuseTimes == 0 {
					r.PricesRefuse = nil
				}
			}
			r.refuse(w, *f, nil)
			return
		}
		r.answer(w, 200, r.Prices, nil)
	})
	mux.ServeHTTP(w, req)
}

func (r *Relayer) begin(w http.ResponseWriter, req *http.Request, body []byte) {
	r.calls = append(r.calls, "begin")
	var b relaywire.BeginRequest
	if err := json.Unmarshal(body, &b); err != nil || b.FileSize == nil {
		r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
		return
	}
	moved := map[int]uint64(b.Moved)
	if moved == nil {
		moved = map[int]uint64{}
	}
	r.begins = append(r.begins, Begin{Resume: b.Resume, Moved: moved})
	hash := common.Hash(b.DataHash)
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.Upload, Owner: b.Owner, Label: b.Label, DataHash: hash, FileSize: uint64(*b.FileSize), SignedAt: at}
	})
	if !ok {
		return
	}
	var u *Upload
	for _, x := range r.uploads {
		if x.User == user && x.Owner == b.Owner && bytes.Equal(x.Label, b.Label) && x.DataHash == hash && !x.Deleted {
			u = x
		}
	}
	if u == nil {
		leaves, _ := datahash.Unpack(b.ChunkHashes)
		u = &Upload{FileID: uint64(len(r.uploads) + 1), User: user, Owner: b.Owner, Label: b.Label, DataHash: hash, Size: *b.FileSize, Leaves: leaves, StartPos: r.nextPos,
			Stored: map[int]uint64{}, Data: map[int][]byte{}, Issued: map[uint64]bool{}}
		for i := range leaves {
			u.Issued[u.StartPos+uint64(i)] = true
		}
		r.nextPos += uint64(len(leaves))
		r.uploads = append(r.uploads, u)
	}
	if r.OnBegin != nil {
		r.OnBegin(u)
	}
	for _, pos := range moved {
		if !u.Issued[pos] {
			r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument", Reason: "MOVED_INVALID"}, nil)
			return
		}
	}
	// As Begin's probe: chunk 0 absent decides a fresh upload unless the
	// client says it resumes.
	probed := b.Resume || len(moved) > 0 || u.Stored[0] == u.StartPos && u.Data[0] != nil
	missing := make([]bool, len(u.Leaves))
	for i := range missing {
		want, ok := moved[i]
		if !ok {
			want = u.StartPos + uint64(i)
		}
		pos, stored := u.Stored[i]
		missing[i] = !u.Available && (!probed || !stored || pos != want)
	}
	completed := false
	if !u.Available && len(runs(missing)) == 0 && len(u.Leaves) > 0 {
		u.Available, completed = true, true
	}
	// A dedup names no position, as the layout's answers none; a begin that
	// completed the upload names the reservation it completed.
	start := relaywire.Decimal(u.StartPos)
	if u.Available && !completed {
		start = 0
	}
	a := relaywire.Begun{FileID: relaywire.Decimal(u.FileID), StartPos: start, ChunkSize: r.ChunkSize,
		Chunks: len(u.Leaves), Dedup: u.Available, Completed: completed, Missing: runs(missing)}
	if !u.Available {
		u.Minted++
		a.Capability = fmt.Appendf(nil, "cap-%d-%d", u.FileID, u.Minted)
	}
	if r.OnBegun != nil {
		r.OnBegun(&a)
	}
	r.answer(w, 200, a, nil)
}

func (r *Relayer) upload(w http.ResponseWriter, req *http.Request) *Upload {
	id, _ := strconv.ParseUint(req.PathValue("fileId"), 10, 64)
	for _, u := range r.uploads {
		if u.FileID == id && !u.Deleted {
			return u
		}
	}
	r.refuse(w, Refusal{Status: 404, Code: "NotFound"}, nil)
	return nil
}

func (r *Relayer) part(w http.ResponseWriter, req *http.Request, body []byte) {
	from, _ := strconv.Atoi(req.PathValue("from"))
	r.calls = append(r.calls, "part "+strconv.Itoa(from))
	u := r.upload(w, req)
	if u == nil {
		return
	}
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.Upload, Owner: u.Owner, Label: u.Label, DataHash: u.DataHash, FileSize: uint64(u.Size), SignedAt: at}
	})
	if !ok {
		return
	}
	permission, _ := base64.StdEncoding.DecodeString(req.Header.Get("X-0G-Capability"))
	var mint int
	_, _ = fmt.Sscanf(string(permission), "cap-%d-%d", new(uint64), &mint)
	r.partMints = append(r.partMints, mint)
	switch {
	case mint != u.Minted:
		r.refuse(w, Refusal{Status: 409, Code: "FailedPrecondition", Reason: "CAPABILITY_STALE"}, nil)
		return
	case u.Available:
		r.refuse(w, Refusal{Status: 409, Code: "FailedPrecondition", Reason: "NOT_PENDING"}, nil)
		return
	case user != u.User:
		r.refuse(w, Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_MISMATCH"}, nil)
		return
	case req.ContentLength < 0:
		r.refuse(w, Refusal{Status: 411, Code: "InvalidArgument"}, nil)
		return
	}
	n := int((int64(len(body)) + r.ChunkSize - 1) / r.ChunkSize)
	plan := &PartPlan{}
	if r.OnPart != nil {
		if p := r.OnPart(u, from, n); p != nil {
			plan = p
		}
	}
	store := n
	if plan.Store != nil {
		store = min(n, *plan.Store)
	}
	stored := make([]bool, len(u.Leaves))
	moved := relaywire.Moved{}
	wrote := func() *relaywire.Written {
		w := &relaywire.Written{Stored: runs(stored), Moved: moved}
		if r.OnWritten != nil {
			r.OnWritten(w)
		}
		return w
	}
	for k := range store {
		i := from + k
		chunk := body[int64(k)*r.ChunkSize : min(int64(k+1)*r.ChunkSize, int64(len(body)))]
		if datahash.Leaf(chunk) != u.Leaves[i] {
			r.refuse(w, Refusal{Status: 409, Code: "InvalidArgument", Reason: "CHUNK_MISMATCH"}, wrote())
			return
		}
		pos, ok := plan.Move[i]
		if ok {
			u.Issued[pos] = true
			moved[i] = pos
		} else {
			pos = u.StartPos + uint64(i)
		}
		u.Stored[i], u.Data[i], stored[i] = pos, bytes.Clone(chunk), true
	}
	time.Sleep(plan.Delay)
	switch {
	case plan.HangUp:
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close()
	case plan.Refuse != nil:
		r.refuse(w, *plan.Refuse, wrote())
	default:
		r.answer(w, 200, wrote(), nil)
	}
}

func (r *Relayer) complete(w http.ResponseWriter, req *http.Request, body []byte) {
	r.calls = append(r.calls, "complete")
	u := r.upload(w, req)
	if u == nil {
		return
	}
	if _, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.Upload, Owner: u.Owner, Label: u.Label, DataHash: u.DataHash, FileSize: uint64(u.Size), SignedAt: at}
	}); !ok {
		return
	}
	var b relaywire.CompleteRequest
	_ = json.Unmarshal(body, &b)
	at := map[int]uint64(b.Moved)
	if at == nil {
		at = map[int]uint64{}
	}
	r.completes = append(r.completes, at)
	if u.Available {
		r.refuse(w, Refusal{Status: 409, Code: "FailedPrecondition", Reason: "NOT_PENDING"}, nil)
		return
	}
	if r.OnComplete != nil {
		if f := r.OnComplete(u); f != nil {
			r.refuse(w, *f, nil)
			return
		}
	}
	missing := make([]bool, len(u.Leaves))
	for i := range missing {
		want, ok := at[i]
		if !ok {
			want = u.StartPos + uint64(i)
		} else if !u.Issued[want] {
			r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument", Reason: "MOVED_INVALID"}, nil)
			return
		}
		pos, stored := u.Stored[i]
		missing[i] = !stored || pos != want
	}
	if m := runs(missing); len(m) > 0 {
		r.refuse(w, Refusal{Status: 409, Code: "FailedPrecondition", Reason: "INCOMPLETE", Missing: m}, nil)
		return
	}
	u.Available = true
	r.answer(w, 200, relaywire.Completed{FileID: relaywire.Decimal(u.FileID), DataHash: relaywire.Hash(u.DataHash)}, nil)
}

// stored is the available, undeleted, unlabelled upload of hash.
func (r *Relayer) stored(hash string) *Upload {
	for _, u := range r.uploads {
		if hex.EncodeToString(u.DataHash[:]) == hash && len(u.Label) == 0 && u.Available && !u.Deleted {
			return u
		}
	}
	return nil
}

// ticket answers POST /v1/hot/{hash}, signed as a HotDownload or, with
// neither signature header, anonymous, with a ticket for the hot node OnPick
// names, else the first not avoided, as the relayer answers one.
func (r *Relayer) ticket(w http.ResponseWriter, req *http.Request, body []byte) {
	r.calls = append(r.calls, "ticket")
	hash := common.HexToHash(req.PathValue("hash"))
	var b relaywire.HotRequest
	if err := json.Unmarshal(body, &b); err != nil {
		r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
		return
	}
	a := TicketAsk{Anonymous: true, Grant: b.Grant, Owner: b.Owner, FileID: uint64(b.FileID), ObjectList: b.ObjectList, At: r.now()}
	if req.Header.Values("X-0G-Signature") != nil || req.Header.Values("X-0G-Signed-At") != nil {
		user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.HotDownload, DataHash: hash, SignedAt: at}
		})
		if !ok {
			return
		}
		a.User, a.Anonymous = user, false
	}
	for _, id := range b.Avoid {
		a.Avoid = append(a.Avoid, uint64(id))
	}
	r.ticketed = append(r.ticketed, a)
	u := r.stored(req.PathValue("hash"))
	if u == nil {
		r.refuse(w, Refusal{Status: 404, Code: "NotFound"}, nil)
		return
	}
	if r.OnTicket != nil {
		if f := r.OnTicket(u, a); f != nil {
			r.refuse(w, *f, nil)
			return
		}
	}
	i := slices.IndexFunc(r.hot, func(n *HotNode) bool { return !slices.Contains(a.Avoid, n.ProviderID) })
	if r.OnPick != nil {
		if p := r.OnPick(u, a, a.At); p != 0 {
			i = slices.IndexFunc(r.hot, func(n *HotNode) bool { return n.ProviderID == p })
		}
	}
	if i < 0 {
		r.refuse(w, Refusal{Status: 503, Code: "Unavailable", Reason: "NO_HOT_NODE", Retry: true, RetryAfter: 1}, nil)
		return
	}
	n := r.hot[i]
	t := fmt.Sprintf("ticket-%d", len(r.tickets)+1)
	r.tickets[t] = ticket{user: a.User, hash: hash, provider: n.ProviderID}
	ht := relaywire.HotTicket{URL: n.URL() + "/v1/files/" + req.PathValue("hash") + "?ticket=" + t, Ticket: t,
		ProviderID: relaywire.Decimal(n.ProviderID), FileSize: u.Size, MaxBytes: 2 * u.Size, ChunkSize: r.ChunkSize, ExpiresAt: r.now().Add(time.Hour).Unix()}
	if r.OnTicketed != nil {
		r.OnTicketed(&ht)
	}
	r.answer(w, 200, ht, nil)
}

// hotGet serves n's GET of a stored file on one of n's tickets for it.
func (r *Relayer) hotGet(n *HotNode, w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, Asked{Provider: n.ProviderID, Range: req.Header.Get("Range"), IfMatch: req.Header.Get("If-Match")})
	t, ok := r.tickets[req.URL.Query().Get("ticket")]
	if !ok || t.provider != n.ProviderID || hex.EncodeToString(t.hash[:]) != req.PathValue("hash") {
		r.refuse(w, Refusal{Status: 401, Code: "PermissionDenied", Reason: "TICKET_INVALID"}, nil)
		return
	}
	u := r.stored(req.PathValue("hash"))
	if u == nil {
		r.refuse(w, Refusal{Status: 404, Code: "NotFound"}, nil)
		return
	}
	var plan *DownloadPlan
	if r.OnHotGet != nil {
		plan = r.OnHotGet(u, n.ProviderID)
	}
	r.serveFile(w, req, u, plan)
}

// serveFile streams u's bytes, or one byte Range of them, against an
// If-Match naming its ETag, as plan says (nil: in full).
func (r *Relayer) serveFile(w http.ResponseWriter, req *http.Request, u *Upload, plan *DownloadPlan) {
	if plan == nil {
		plan = &DownloadPlan{}
	}
	switch {
	case plan.HangUp:
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close()
		return
	case plan.Refuse != nil:
		r.refuse(w, *plan.Refuse, nil)
		return
	case plan.Mute:
		<-req.Context().Done()
		return
	}
	var data []byte
	for i := range u.Leaves {
		data = append(data, u.Data[i]...)
	}
	if r.Corrupt && len(data) > 0 {
		data[len(data)/2] ^= 0xff
	}
	etag := `"` + req.PathValue("hash") + `"`
	if plan.ETag != "" {
		etag = plan.ETag
	}
	if m := req.Header.Get("If-Match"); m != "" && m != etag && !plan.IgnoreIfMatch {
		r.refuse(w, Refusal{Status: 412, Code: "FailedPrecondition"}, nil)
		return
	}
	from, end, status := int64(0), int64(len(data)), http.StatusOK
	if rg := req.Header.Get("Range"); rg != "" {
		var ok bool
		if from, end, ok = byteRange(rg, end); !ok {
			r.refuse(w, Refusal{Status: 416, Code: "OutOfRange"}, nil)
			return
		}
		status = http.StatusPartialContent
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, end-1, len(data)))
	}
	if plan.Flip && end > from {
		data[from] ^= 0xff
	}
	if !plan.Chunked {
		w.Header().Set("Content-Length", strconv.FormatInt(end-from+int64(len(plan.Extra))+plan.Overstate, 10))
	}
	w.Header().Set("ETag", etag)
	w.WriteHeader(status)
	if plan.Stall && plan.CutAt <= from {
		w.(http.Flusher).Flush()
		<-req.Context().Done()
		return
	}
	if plan.CutAt > from && plan.CutAt < end {
		_, _ = w.Write(data[from:plan.CutAt])
		w.(http.Flusher).Flush()
		if plan.Stall {
			<-req.Context().Done()
			return
		}
		panic(http.ErrAbortHandler) // the connection cut, as a node cuts one
	}
	_, _ = w.Write(append(data[from:end:end], plan.Extra...))
	if plan.CutLast {
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
}

// byteRange reads a Range of one byte range, bytes=first- or
// bytes=first-last, of a file of size bytes: the range [from, end), its end
// clamped to the file's, or not ok.
func byteRange(header string, size int64) (from, end int64, ok bool) {
	first, last, isRange := strings.Cut(strings.TrimPrefix(header, "bytes="), "-")
	from, err := strconv.ParseInt(first, 10, 64)
	if !isRange || err != nil || from < 0 || from >= size {
		return 0, 0, false
	}
	if last == "" {
		return from, size, true
	}
	l, err := strconv.ParseInt(last, 10, 64)
	if err != nil || l < from {
		return 0, 0, false
	}
	return from, min(l+1, size), true
}

// standing answers the signer of the request's Standing statement its
// Standings entry.
func (r *Relayer) standing(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "standing")
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.Standing, SignedAt: at}
	})
	if !ok {
		return
	}
	if r.StandingRefuse != nil {
		r.refuse(w, *r.StandingRefuse, nil)
		return
	}
	a, ok := r.Standings[user]
	if !ok {
		a = relaywire.Standing{AccountID: AccountID(user), Verdict: "serve"}
	}
	r.answer(w, 200, a, nil)
}

// remove is DELETE /v1/files/{hash}?label=&expectedFileId=, signed Delete
// over the label: the signer's upload of the hash under that label, the one
// expected when an id is; 404 when there is none.
func (r *Relayer) remove(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "delete")
	hash := common.HexToHash(req.PathValue("hash"))
	label, err := relaywire.ParseLabel(req.URL.Query().Get("label"))
	if err != nil {
		r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
		return
	}
	expected, _ := strconv.ParseUint(req.URL.Query().Get("expectedFileId"), 10, 64)
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.Delete, Label: label, DataHash: hash, SignedAt: at}
	})
	if !ok {
		return
	}
	for _, u := range r.uploads {
		if u.User == user && bytes.Equal(u.Label, label) && u.DataHash == hash && (expected == 0 || u.FileID == expected) {
			now := !u.Deleted
			u.Deleted = true
			erasing := 0
			if now {
				erasing = len(u.Leaves)
			}
			r.answer(w, 200, relaywire.Deletion{FileID: relaywire.Decimal(u.FileID), DeletedAt: 1_790_000_000, DeletedNow: now, Erasing: uint64(erasing)}, nil)
			return
		}
	}
	r.refuse(w, Refusal{Status: 404, Code: "NotFound"}, nil)
}

// visibility answers PUT /v1/files/{hash}/public, signed Publish or, with
// ?object=true, PublishObject, naming its body's payer, and DELETE, signed
// Unpublish, for the signer's own upload of the hash, ordered as the relayer
// orders them (private-reads-design.md §5.3): a call asking for the current
// state succeeds and writes nothing; a change applies only when signed after
// the row's changedAt, and is AUTHORIZATION_MISMATCH carrying it otherwise.
// Another account pays by its agreement alone (agreedToPay).
func (r *Relayer) visibility(w http.ResponseWriter, req *http.Request, body []byte) {
	kind, public, object := relayauth.Unpublish, false, false
	if req.Method == http.MethodPut {
		r.calls = append(r.calls, "publish")
		switch req.URL.Query().Get("object") {
		case "", "false":
			kind, public = relayauth.Publish, true
		case "true":
			kind, public, object = relayauth.PublishObject, true, true
		default:
			r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
			return
		}
	} else {
		r.calls = append(r.calls, "unpublish")
	}
	var b relaywire.PublishRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &b); err != nil {
			r.refuse(w, Refusal{Status: 400, Code: "InvalidArgument"}, nil)
			return
		}
	}
	u, at, ok := r.visibilityAsk(w, req, kind, b.PaidBy)
	if !ok {
		return
	}
	account := r.accountOf(u.User)
	paidBy := b.PaidBy
	if paidBy == relayauth.PaidByOwner {
		paidBy = account
	}
	other := paidBy != "" && paidBy != account
	var plan VisibilityPlan
	if r.OnVisibility != nil {
		if p := r.OnVisibility(u, kind); p != nil {
			plan = *p
		}
	}
	if plan.Refuse != nil && !plan.Applied {
		r.refuse(w, *plan.Refuse, nil)
		return
	}
	v := r.row(u.FileID)
	if v.Public != public || v.Object != object || v.PaidBy != paidBy || other && v.PayerSignedAt != int64(b.PayerSignedAt) {
		if other && !r.agreedToPay(b, account, u.DataHash, object, v.PayerSignedAt) {
			r.refuse(w, Refusal{Status: 401, Code: "PermissionDenied", Reason: "PAYER_SIGNATURE_INVALID"}, nil)
			return
		}
		if int64(at) <= v.ChangedAt {
			r.refuse(w, Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_MISMATCH", ChangedAt: v.ChangedAt}, nil)
			return
		}
		v.Public, v.Object, v.PaidBy, v.ChangedAt = public, object, paidBy, int64(at)
		if other {
			v.PayerSignedAt = int64(b.PayerSignedAt)
		}
	}
	if plan.Refuse != nil {
		r.refuse(w, *plan.Refuse, nil)
		return
	}
	r.answer(w, 200, relaywire.Visibility{FileID: relaywire.Decimal(u.FileID), Public: v.Public, Object: v.Object, AccountID: account, PaidBy: v.PaidBy}, nil)
}

// accountOf is user's account as the fake names it.
func (r *Relayer) accountOf(user common.Address) string {
	if r.AccountOf != nil {
		return r.AccountOf(user)
	}
	return AccountID(user)
}

// agreedToPay reports whether b carries the agreement of the account it
// names to pay for owner's file of hash (paid-by-design.md §4), signed after
// the last payer's statement on it.
func (r *Relayer) agreedToPay(b relaywire.PublishRequest, owner string, hash common.Hash, object bool, last int64) bool {
	signer, err := relayauth.Recover(Domain, relayauth.Statement{Kind: relayauth.PayForDownloads, Owner: owner, DataHash: hash,
		Object: object, SignedAt: b.PayerSignedAt}, b.PayerSignature)
	return err == nil && r.accountOf(signer) == b.PaidBy && int64(b.PayerSignedAt) > last
}

// stopPaying answers DELETE /v1/files/{hash}/payer?owner=, signed
// StopPaying: the signer's account pays for owner's upload of the hash no
// more, ordered after the last payer's statement on it; with nothing to
// stop, false (paid-by-design.md §4).
func (r *Relayer) stopPaying(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "stop paying")
	hash, owner := common.HexToHash(req.PathValue("hash")), req.URL.Query().Get("owner")
	var at uint64
	user, ok := r.signer(w, req, func(signedAt uint64) relayauth.Statement {
		at = signedAt
		return relayauth.Statement{Kind: relayauth.StopPaying, Owner: owner, DataHash: hash, SignedAt: signedAt}
	})
	if !ok {
		return
	}
	r.visAsked = append(r.visAsked, VisibilityAsk{Kind: relayauth.StopPaying, User: user, SignedAt: at, Hash: hash})
	for _, u := range r.uploads {
		if r.accountOf(u.User) != owner || len(u.Label) != 0 || u.DataHash != hash || u.Deleted || r.row(u.FileID).PaidBy != r.accountOf(user) {
			continue
		}
		v := r.row(u.FileID)
		if int64(at) <= v.PayerSignedAt {
			r.refuse(w, Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_MISMATCH", ChangedAt: v.PayerSignedAt}, nil)
			return
		}
		v.PaidBy, v.PayerSignedAt = "", int64(at)
		r.answer(w, 200, relaywire.PayerStopped{Stopped: true}, nil)
		return
	}
	r.answer(w, 200, relaywire.PayerStopped{}, nil)
}

// endGrants answers DELETE /v1/files/{hash}/grants, signed EndReadGrants,
// for the signer's own upload of the hash: the cutoff moves to the
// statement's signedAt capped at the fake's clock, never back (§6.4).
func (r *Relayer) endGrants(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "end grants")
	u, at, ok := r.visibilityAsk(w, req, relayauth.EndReadGrants, "")
	if !ok {
		return
	}
	var plan VisibilityPlan
	if r.OnVisibility != nil {
		if p := r.OnVisibility(u, relayauth.EndReadGrants); p != nil {
			plan = *p
		}
	}
	if plan.Refuse != nil && !plan.Applied {
		r.refuse(w, *plan.Refuse, nil)
		return
	}
	v := r.row(u.FileID)
	v.GrantsCutoff = max(v.GrantsCutoff, min(int64(at), r.now().Unix()))
	if plan.Refuse != nil {
		r.refuse(w, *plan.Refuse, nil)
		return
	}
	r.answer(w, 200, relaywire.GrantsEnded{FileID: relaywire.Decimal(u.FileID), GrantsCutoff: v.GrantsCutoff}, nil)
}

// visibilityAsk recovers the signer of the request's kind statement, a
// publish's naming paidBy, records the ask, and finds the signer's live
// upload of the hash: false, answered, when it is refused or there is none.
func (r *Relayer) visibilityAsk(w http.ResponseWriter, req *http.Request, kind relayauth.Kind, paidBy string) (*Upload, uint64, bool) {
	hash := common.HexToHash(req.PathValue("hash"))
	var at uint64
	user, ok := r.signer(w, req, func(signedAt uint64) relayauth.Statement {
		at = signedAt
		return relayauth.Statement{Kind: kind, DataHash: hash, PaidBy: paidBy, SignedAt: signedAt}
	})
	if !ok {
		return nil, 0, false
	}
	r.visAsked = append(r.visAsked, VisibilityAsk{Kind: kind, User: user, SignedAt: at, Hash: hash, PaidBy: paidBy})
	for _, u := range r.uploads {
		if u.User == user && len(u.Label) == 0 && u.DataHash == hash && !u.Deleted {
			return u, at, true
		}
	}
	r.refuse(w, Refusal{Status: 404, Code: "NotFound"}, nil)
	return nil, 0, false
}

// row is file id's visibility row, made private when it has none.
func (r *Relayer) row(id uint64) *FileVisibility {
	if r.vis[id] == nil {
		r.vis[id] = &FileVisibility{}
	}
	return r.vis[id]
}

// list is GET /v1/files, signed with a List statement: the signer's
// available unlabelled files, newest first, a page at a time. The fake knows no
// accounts, so a signer's files are those it uploaded.
func (r *Relayer) list(w http.ResponseWriter, req *http.Request) {
	r.calls = append(r.calls, "list")
	user, ok := r.signer(w, req, func(at uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.List, SignedAt: at}
	})
	if !ok {
		return
	}
	r.listed = append(r.listed, ListAsk{User: user, Query: req.URL.RawQuery})
	limit, err := strconv.Atoi(req.URL.Query().Get("limit"))
	if err != nil {
		limit = 100
	}
	before, _ := strconv.ParseUint(req.URL.Query().Get("before"), 10, 64)
	var mine []*Upload
	for _, u := range slices.Backward(r.uploads) {
		if u.User == user && len(u.Label) == 0 && u.Available && !u.Deleted && (before == 0 || u.FileID < before) {
			mine = append(mine, u)
		}
	}
	page := mine[:min(limit, len(mine))]
	a := relaywire.Listing{Files: []relaywire.ListedFile{}}
	for _, u := range page {
		var v FileVisibility
		if p := r.vis[u.FileID]; p != nil {
			v = *p
		}
		a.Files = append(a.Files, relaywire.ListedFile{FileID: relaywire.Decimal(u.FileID), DataHash: relaywire.Hash(u.DataHash),
			FileSize: u.Size, AvailableAt: 1_790_000_000 + int64(u.FileID), Public: v.Public, Object: v.Object, PaidBy: v.PaidBy})
	}
	if len(mine) > limit {
		a.Next = relaywire.Decimal(page[len(page)-1].FileID)
	}
	r.answer(w, 200, a, nil)
}

// runs is the runs of set entries, as half-open ranges.
func runs(set []bool) relaywire.ChunkRanges {
	out := relaywire.ChunkRanges{}
	for i := 0; i < len(set); i++ {
		if !set[i] {
			continue
		}
		j := i + 1
		for j < len(set) && set[j] {
			j++
		}
		out = append(out, relaywire.ChunkRange{From: i, To: j})
		i = j
	}
	return out
}
