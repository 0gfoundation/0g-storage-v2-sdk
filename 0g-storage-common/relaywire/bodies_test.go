package relaywire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/object"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// mustJSON is v's JSON.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A begin's answer spells its file and position as decimals, its permission
// in base64, leaves the permission out on a dedup, and says whether the
// begin completed the upload.
func TestBegun(t *testing.T) {
	got := mustJSON(t, Begun{FileID: 1 << 60, StartPos: 41, ChunkSize: 1024, Chunks: 3, Capability: []byte("cap"), Missing: ChunkRanges{{From: 1, To: 3}}})
	if want := `{"fileId":"1152921504606846976","startPos":"41","chunkSize":1024,"chunks":3,"dedup":false,"completed":false,"capability":"Y2Fw","missing":[[1,3]]}`; got != want {
		t.Errorf("Begun = %s\nwant %s", got, want)
	}
	if got := mustJSON(t, Begun{FileID: 5, Dedup: true}); got != `{"fileId":"5","startPos":"0","chunkSize":0,"chunks":0,"dedup":true,"completed":false,"missing":[]}` {
		t.Errorf("a dedup = %s, want no capability and no chunk missing", got)
	}
	if got := mustJSON(t, Begun{FileID: 5, StartPos: 4, Dedup: true, Completed: true}); got != `{"fileId":"5","startPos":"4","chunkSize":0,"chunks":0,"dedup":true,"completed":true,"missing":[]}` {
		t.Errorf("a begin that completed the upload = %s, want completed", got)
	}
}

// A begin's body leaves resume and the moved map out unless it resumes, and
// tells a missing size from 0.
func TestBeginRequest(t *testing.T) {
	size := int64(10)
	if got := mustJSON(t, BeginRequest{FileSize: &size, ChunkHashes: []byte{1}}); got != `{"fileSize":10,"dataHash":"`+strings.Repeat("0", 64)+`","chunkHashes":"AQ=="}` {
		t.Errorf("a fresh begin = %s", got)
	}
	if got := mustJSON(t, BeginRequest{FileSize: &size, Resume: true, Moved: Moved{1: 9}}); !strings.HasSuffix(got, `"resume":true,"moved":[[1,"9"]]}`) {
		t.Errorf("a resume = %s, want resume and the moved map", got)
	}
	var req BeginRequest
	if err := json.Unmarshal([]byte(`{"dataHash":"`+strings.Repeat("ab", 32)+`"}`), &req); err != nil || req.FileSize != nil {
		t.Errorf("a begin without a size decoded as %+v, %v", req, err)
	}
}

// LB-27: a begin names its owner and label only when it has them, the label
// as lower-case hex; a label in any other spelling is refused.
func TestBeginRequestOwnerAndLabel(t *testing.T) {
	size := int64(10)
	owner := "0193a8f0-6c1e-7a00-8000-00000000000a"
	got := mustJSON(t, BeginRequest{FileSize: &size, Owner: owner, Label: Label("zg-kv")})
	if !strings.HasSuffix(got, `"owner":"`+owner+`","label":"7a672d6b76"}`) {
		t.Errorf("a begin for an owner, labelled = %s", got)
	}
	if got := mustJSON(t, BeginRequest{FileSize: &size}); strings.Contains(got, "owner") || strings.Contains(got, "label") {
		t.Errorf("a begin of one's own, unlabelled = %s, want neither owner nor label", got)
	}
	var req BeginRequest
	if err := json.Unmarshal([]byte(`{"owner":"`+owner+`","label":"7a672d6b76"}`), &req); err != nil || req.Owner != owner || string(req.Label) != "zg-kv" {
		t.Errorf("decoded %+v, %v; want the owner and the label zg-kv", req, err)
	}
	if err := json.Unmarshal([]byte(`{"label":"ZZ"}`), &req); err == nil {
		t.Error(`the label "ZZ" was read`)
	}
}

// A part's answer lists what it stored and where chunks moved, [] for none.
func TestWritten(t *testing.T) {
	if got := mustJSON(t, Written{}); got != `{"stored":[],"moved":[]}` {
		t.Errorf("Written{} = %s", got)
	}
}

// A listing's next is present, a decimal, while more may follow, and absent
// on the last page; each file says whether it is public, as an object, and
// who pays for its downloads.
func TestListing(t *testing.T) {
	page := Listing{Files: []ListedFile{
		{FileID: 9, DataHash: Hash(common.HexToHash("0x01")), FileSize: 10, AvailableAt: 1_700_000_000},
		{FileID: 8, DataHash: Hash(common.HexToHash("0x02")), FileSize: 20, AvailableAt: 1_600_000_000, Public: true, Object: true, PaidBy: "acct-1"},
	}, Next: 8}
	if got := mustJSON(t, page); got != `{"files":[{"fileId":"9","dataHash":"`+strings.Repeat("0", 63)+`1","fileSize":10,"availableAt":1700000000,"public":false,"object":false,"paidBy":""},`+
		`{"fileId":"8","dataHash":"`+strings.Repeat("0", 63)+`2","fileSize":20,"availableAt":1600000000,"public":true,"object":true,"paidBy":"acct-1"}],"next":"8"}` {
		t.Errorf("a page = %s", got)
	}
	if got := mustJSON(t, Listing{Files: []ListedFile{}}); got != `{"files":[]}` {
		t.Errorf("the last page = %s, want no next", got)
	}
	var l Listing
	if err := json.Unmarshal([]byte(`{"files":[{"fileId":"9","dataHash":"zz","fileSize":10,"availableAt":1}]}`), &l); err == nil {
		t.Errorf("a listed file of no data hash decoded as %+v", l)
	}
}

// A refusal carries code, reason, message and retry; stored and moved only
// when set, empty ones as [], as a part that ended early answers; missing
// only on INCOMPLETE; an account's reason, resets_at and console only on an
// account refusal; changedAt only on a visibility change out of order.
func TestErrorBody(t *testing.T) {
	if got := mustJSON(t, Error{Code: "InvalidArgument", Message: "no body"}); got != `{"code":"InvalidArgument","reason":"","message":"no body","retry":false}` {
		t.Errorf("a plain refusal = %s", got)
	}
	ended := Error{Code: "Unavailable", Reason: "DRAINING", Message: "draining", Retry: true, Stored: ChunkRanges{}, Moved: Moved{}}
	if got := mustJSON(t, ended); got != `{"code":"Unavailable","reason":"DRAINING","message":"draining","retry":true,"stored":[],"moved":[]}` {
		t.Errorf("a part ended with nothing stored = %s", got)
	}
	if got := mustJSON(t, Error{Code: "FailedPrecondition", Reason: "INCOMPLETE", Missing: ChunkRanges{{From: 2, To: 4}}}); !strings.HasSuffix(got, `"retry":false,"missing":[[2,4]]}`) {
		t.Errorf("INCOMPLETE = %s, want its missing chunks", got)
	}
	account := Error{Code: "FailedPrecondition", Reason: "ACCOUNT", Message: "no funds", AccountReason: "no_funds", ResetsAt: 1767225600, ConsoleURL: "https://console.example"}
	if got := mustJSON(t, account); !strings.HasSuffix(got, `"retry":false,"accountReason":"no_funds","resetsAt":1767225600,"consoleUrl":"https://console.example"}`) {
		t.Errorf("an account refusal = %s, want its account reason, resets_at and console", got)
	}
	mismatch := Error{Code: "Unauthenticated", Reason: "AUTHORIZATION_MISMATCH", Message: "re-sign", ChangedAt: 1766000600}
	if got := mustJSON(t, mismatch); got != `{"code":"Unauthenticated","reason":"AUTHORIZATION_MISMATCH","message":"re-sign","retry":false,"changedAt":1766000600}` {
		t.Errorf("a visibility change out of order = %s, want its changedAt", got)
	}
}

// A refusal is read only whole: an answer without code, reason, message or
// retry is not the API's, but something's in front of the relayer.
func TestErrorBodyRead(t *testing.T) {
	var e Error
	if err := json.Unmarshal([]byte(`{"code":"InvalidArgument","reason":"CHUNK_MISMATCH","message":"chunk 3","retry":false,"stored":[[0,3]],"moved":[[1,"7"]]}`), &e); err != nil ||
		e.Reason != "CHUNK_MISMATCH" || len(e.Stored) != 1 || e.Moved[1] != 7 || e.Missing != nil {
		t.Errorf("read %+v, %v", e, err)
	}
	if err := json.Unmarshal([]byte(`{"code":"FailedPrecondition","reason":"ACCOUNT","message":"m","retry":false,"accountReason":"key_budget","resetsAt":1767225600,"consoleUrl":"https://console.example"}`), &e); err != nil ||
		e.AccountReason != "key_budget" || e.ResetsAt != 1767225600 || e.ConsoleURL != "https://console.example" {
		t.Errorf("read an account refusal %+v, %v", e, err)
	}
	if err := json.Unmarshal([]byte(`{"code":"Unauthenticated","reason":"AUTHORIZATION_MISMATCH","message":"m","retry":false,"changedAt":1766000600}`), &e); err != nil || e.ChangedAt != 1766000600 {
		t.Errorf("read a mismatch %+v, %v; want changedAt 1766000600", e, err)
	}
	if err := json.Unmarshal([]byte(`{"code":"Unauthenticated","reason":"AUTHORIZATION_MISMATCH","message":"m","retry":false}`), &e); err != nil || e.ChangedAt != 0 {
		t.Errorf("read a mismatch without changedAt as %+v, %v; want 0", e, err)
	}
	for _, bad := range []string{`{"code":"Unknown","reason":"","message":"x"}`, `{"reason":"","message":"x","retry":true}`, `{"message":"Bad Gateway"}`, `[]`} {
		if err := json.Unmarshal([]byte(bad), &e); err == nil {
			t.Errorf("read %s as a refusal", bad)
		}
	}
}

// /v1/info names the signing domain: relayauth's name and version, the
// chain's id and StoragePayouts, EIP-55.
func TestDomainOf(t *testing.T) {
	payouts := common.HexToAddress("0x8a3366f6e2f44dada740ea725c24f11a180ccecd")
	got := mustJSON(t, DomainOf(relayauth.Domain{ChainID: 16602, VerifyingContract: payouts}))
	if want := `{"name":"0G Storage","version":"1","chainId":16602,"verifyingContract":"0x8A3366F6E2F44DaDa740Ea725C24F11a180CCEcD"}`; got != want {
		t.Errorf("DomainOf = %s\nwant %s", got, want)
	}
}

// A domain /v1/info names is the client's when its name, version, chain and
// StoragePayouts are, the address in either case; String names its chain and
// StoragePayouts, and its name and version when they are not relayauth's.
func TestDomainIs(t *testing.T) {
	payouts := common.HexToAddress("0x8a3366f6e2f44dada740ea725c24f11a180ccecd")
	mine := relayauth.Domain{ChainID: 16602, VerifyingContract: payouts}
	named := DomainOf(mine)
	lower := named
	lower.VerifyingContract = strings.ToLower(named.VerifyingContract)
	for _, d := range []Domain{named, lower} {
		if !d.Is(mine) {
			t.Errorf("%+v is not %+v", d, mine)
		}
	}
	for _, change := range []func(*Domain){
		func(d *Domain) { d.ChainID = 1 },
		func(d *Domain) { d.VerifyingContract = "0x0000000000000000000000000000000000000001" },
		func(d *Domain) { d.VerifyingContract = "" },
		func(d *Domain) { d.Name = "0G Storage Settlement" },
		func(d *Domain) { d.Version = "2" },
	} {
		d := named
		change(&d)
		if d.Is(mine) {
			t.Errorf("%+v taken for %+v", d, mine)
		}
	}
	if got := named.String(); got != "chain 16602, StoragePayouts 0x8A3366F6E2F44DaDa740Ea725C24F11a180CCEcD" {
		t.Errorf("String = %q", got)
	}
	other := named
	other.Version = "2"
	if got := other.String(); !strings.HasSuffix(got, `("0G Storage" version "2")`) {
		t.Errorf("String of another version = %q, want it named", got)
	}
}

// A hot ticket's request names the providers to avoid as decimals, and may
// carry a grant, an object's list (standard base64, as encoding/json writes
// bytes) and the owner to read from; each is left out when empty
// (private-reads-design.md §8.1).
func TestHotRequest(t *testing.T) {
	if got := mustJSON(t, HotRequest{}); got != `{}` {
		t.Errorf("HotRequest{} = %s, want {}", got)
	}
	if got := mustJSON(t, HotRequest{Avoid: []Decimal{3, 1 << 60}}); got != `{"avoid":["3","1152921504606846976"]}` {
		t.Errorf("an avoid list = %s", got)
	}
	grant := strings.Repeat("A", 152)
	req := HotRequest{Avoid: []Decimal{7}, Grant: grant, ObjectList: []byte{0xfb, 0xff}, Owner: "0b1c6a43-5f0e-4f4e-9d36-6c2f8a4b1e01"}
	want := `{"avoid":["7"],"grant":"` + grant + `","objectList":"+/8=","owner":"0b1c6a43-5f0e-4f4e-9d36-6c2f8a4b1e01"}`
	if got := mustJSON(t, req); got != want {
		t.Errorf("a full request = %s, want %s", got, want)
	}
	var back HotRequest
	if err := json.Unmarshal([]byte(want), &back); err != nil || back.Grant != grant || !bytes.Equal(back.ObjectList, req.ObjectList) ||
		back.Owner != req.Owner || len(back.Avoid) != 1 || back.Avoid[0] != 7 {
		t.Errorf("decoded %+v, %v", back, err)
	}
}

// LG-18: a log reader's ticket ask names the owner and one file by id, as a
// decimal (kv-replay design S6); the id is left out when 0.
func TestHotRequestFileID(t *testing.T) {
	const owner = "0b1c6a43-5f0e-4f4e-9d36-6c2f8a4b1e01"
	req := HotRequest{Owner: owner, FileID: 1 << 60}
	want := `{"owner":"` + owner + `","fileId":"1152921504606846976"}`
	if got := mustJSON(t, req); got != want {
		t.Errorf("a file-id ask = %s, want %s", got, want)
	}
	var back HotRequest
	if err := json.Unmarshal([]byte(want), &back); err != nil || back.FileID != 1<<60 || back.Owner != owner {
		t.Errorf("decoded %+v, %v", back, err)
	}
	if err := json.Unmarshal([]byte(`{"fileId":12}`), &back); err == nil {
		t.Error("a file id as a number was read")
	}
}

// The body's cap fits the widest request: 64 avoided ids at their widest, a
// grant, a list of MaxListSize bytes and an owner's id (§8.1).
func TestHotRequestLimitFitsAFullList(t *testing.T) {
	if HotRequestLimit != 430_844 {
		t.Fatalf("HotRequestLimit = %d, want 430844", HotRequestLimit)
	}
	avoid := make([]Decimal, 64)
	for i := range avoid {
		avoid[i] = Decimal(^uint64(0) - uint64(i))
	}
	widest := HotRequest{Avoid: avoid, Grant: strings.Repeat("A", 152), ObjectList: make([]byte, object.MaxListSize), Owner: strings.Repeat("a", 36),
		FileID: Decimal(^uint64(0))}
	if n := len(mustJSON(t, widest)); n > HotRequestLimit {
		t.Errorf("the widest request is %d bytes, past HotRequestLimit %d", n, HotRequestLimit)
	}
}

// A visibility change answers the file, its two bits, its account and who pays
// for its downloads; a publish asks for a payer, or none, each reader, with
// another account's agreement; a stop answers whether there was one; ended
// links answer the file and the new cutoff, unix seconds (§8.4).
func TestVisibility(t *testing.T) {
	v := Visibility{FileID: 12, Public: true, AccountID: "acct-1", PaidBy: "acct-1"}
	want := `{"fileId":"12","public":true,"object":false,"accountId":"acct-1","paidBy":"acct-1"}`
	if got := mustJSON(t, v); got != want {
		t.Errorf("Visibility = %s, want %s", got, want)
	}
	if got := mustJSON(t, PublishRequest{}) + mustJSON(t, PublishRequest{PaidBy: "owner"}); got != `{}{"paidBy":"owner"}` {
		t.Errorf("PublishRequest = %s, want {} and the payer", got)
	}
	agreed := PublishRequest{PaidBy: "acct-2", PayerSignedAt: 1766000000, PayerSignature: []byte{0xab, 0x01}}
	const agreedJSON = `{"paidBy":"acct-2","payerSignedAt":1766000000,"payerSignature":"0xab01"}`
	if got := mustJSON(t, agreed); got != agreedJSON {
		t.Errorf("PublishRequest with an agreement = %s, want %s", got, agreedJSON)
	}
	if got := mustJSON(t, PayerStopped{Stopped: true}) + mustJSON(t, PayerStopped{}); got != `{"stopped":true}{"stopped":false}` {
		t.Errorf("PayerStopped = %s", got)
	}
	var back Visibility
	if err := json.Unmarshal([]byte(want), &back); err != nil || back != v {
		t.Errorf("decoded %+v, %v; want %+v", back, err, v)
	}
	g := GrantsEnded{FileID: 12, GrantsCutoff: 1766000000}
	if got := mustJSON(t, g); got != `{"fileId":"12","grantsCutoff":1766000000}` {
		t.Errorf("GrantsEnded = %s", got)
	}
}

// GR-26: a grant's body spells its cap as a decimal; a grant answers its
// grantee, label, cap and when it was made, and a listing its grants, []
// for none, with more only while it is true; a revoke says whether there
// was a grant.
func TestUploadGrantBodies(t *testing.T) {
	var req GrantRequest
	if err := json.Unmarshal([]byte(`{"dailyByteCap":"1048576"}`), &req); err != nil || req.DailyByteCap != 1<<20 {
		t.Errorf("a grant's body decoded as %+v, %v; want the cap 1048576", req, err)
	}
	if err := json.Unmarshal([]byte(`{"dailyByteCap":1048576}`), &req); err == nil {
		t.Error("a cap as a number was read")
	}
	owner := "0193a8f0-6c1e-7a00-8000-00000000000b"
	g := UploadGrant{Grantee: owner, Label: Label("zg-kv"), DailyByteCap: 1 << 20, CreatedAt: 1766000000, UsedToday: 4096}
	want := `{"grantee":"` + owner + `","label":"7a672d6b76","dailyByteCap":"1048576","createdAt":1766000000,"usedToday":"4096"}`
	if got := mustJSON(t, g); got != want {
		t.Errorf("UploadGrant = %s\nwant %s", got, want)
	}
	var back UploadGrant
	if err := json.Unmarshal([]byte(want), &back); err != nil || back.Grantee != owner || string(back.Label) != "zg-kv" || back.UsedToday != 4096 {
		t.Errorf("decoded %+v, %v; want %+v", back, err, g)
	}
	if got := mustJSON(t, UploadGrants{Grants: []UploadGrant{{Grantee: owner}}, More: true}); got != `{"grants":[{"grantee":"`+owner+`","label":"","dailyByteCap":"0","createdAt":0,"usedToday":"0"}],"more":true}` {
		t.Errorf("a page with more = %s", got)
	}
	if got := mustJSON(t, UploadGrants{Grants: []UploadGrant{}}); got != `{"grants":[]}` {
		t.Errorf("the last page = %s, want no more", got)
	}
	if got := mustJSON(t, GrantRevoked{}); got != `{"revoked":false}` {
		t.Errorf("GrantRevoked = %s", got)
	}
}

// LG-17: a log-reader grant answers its reader, label and when it was first
// made; a listing its grants, [] for none, with more only while it is true;
// a revoke says whether there was a grant.
func TestLogReaderBodies(t *testing.T) {
	reader := "0193a8f0-6c1e-7a00-8000-00000000000b"
	g := LogReaderGrant{Reader: reader, Label: Label("zg-kv"), CreatedAt: 1766000000}
	want := `{"reader":"` + reader + `","label":"7a672d6b76","createdAt":1766000000}`
	if got := mustJSON(t, g); got != want {
		t.Errorf("LogReaderGrant = %s\nwant %s", got, want)
	}
	var back LogReaderGrant
	if err := json.Unmarshal([]byte(want), &back); err != nil || back.Reader != reader || string(back.Label) != "zg-kv" || back.CreatedAt != g.CreatedAt {
		t.Errorf("decoded %+v, %v; want %+v", back, err, g)
	}
	if got := mustJSON(t, LogReaders{Readers: []LogReaderGrant{{Reader: reader}}, More: true}); got != `{"readers":[{"reader":"`+reader+`","label":"","createdAt":0}],"more":true}` {
		t.Errorf("a page with more = %s", got)
	}
	if got := mustJSON(t, LogReaders{Readers: []LogReaderGrant{}}); got != `{"readers":[]}` {
		t.Errorf("the last page = %s, want no more", got)
	}
	if got := mustJSON(t, LogReaderRevoked{Revoked: true}); got != `{"revoked":true}` {
		t.Errorf("LogReaderRevoked = %s", got)
	}
}

// A hot ticket's answer spells its provider id as a decimal, and its sizes,
// its byte cap (after the file's size) and expiry as numbers.
func TestHotTicket(t *testing.T) {
	got := mustJSON(t, HotTicket{URL: "https://hot.example/v1/files/ab?ticket=T", Ticket: "T", ProviderID: 1 << 60,
		FileSize: 2500, MaxBytes: 5000, ChunkSize: 1024, ExpiresAt: 1_762_003_600})
	if want := `{"url":"https://hot.example/v1/files/ab?ticket=T","ticket":"T","providerId":"1152921504606846976","fileSize":2500,"maxBytes":5000,"chunkSize":1024,"expiresAt":1762003600}`; got != want {
		t.Errorf("HotTicket = %s\nwant %s", got, want)
	}
}

// A standing carries its allowance only when a budget bounds the signer:
// absent is no key at all, which differs from an allowance of 0
// (storage-accounts-design.md S15).
func TestStandingOmitsAnAbsentAllowance(t *testing.T) {
	if got, want := mustJSON(t, Standing{AccountID: "a", Verdict: "serve"}),
		`{"accountId":"a","principalId":"","keyId":"","verdict":"serve","reason":"","resetsAt":0,"unpaidSince":0,"reclaimAt":0,"emailBound":false}`; got != want {
		t.Errorf("Standing without an allowance = %s\nwant %s", got, want)
	}
	zero := int64(0)
	if got := mustJSON(t, Standing{AllowanceMicros: &zero}); !strings.Contains(got, `"allowanceMicros":0`) {
		t.Errorf("Standing with an allowance of 0 = %s, want \"allowanceMicros\":0", got)
	}
	var s Standing
	if err := json.Unmarshal([]byte(`{"allowanceMicros":5000000}`), &s); err != nil || s.AllowanceMicros == nil || *s.AllowanceMicros != 5_000_000 {
		t.Errorf(`{"allowanceMicros":5000000} decodes to %v (%v), want 5000000`, s.AllowanceMicros, err)
	}
	s = Standing{}
	if err := json.Unmarshal([]byte(`{}`), &s); err != nil || s.AllowanceMicros != nil {
		t.Errorf("{} decodes to %v (%v), want nil", s.AllowanceMicros, err)
	}
}

// An unpaid account's standing says since when and from when its data may be
// erased, in unix seconds, and whether an email is bound to warn anyone.
func TestStandingUnpaid(t *testing.T) {
	got := mustJSON(t, Standing{UnpaidSince: 1_800_000_000, ReclaimAt: 1_800_007_200, EmailBound: true})
	if want := `"unpaidSince":1800000000,"reclaimAt":1800007200,"emailBound":true`; !strings.Contains(got, want) {
		t.Errorf("an unpaid standing = %s, want %s in it", got, want)
	}
}

// The payer's figures are in a standing only when given, under "payer": an
// owner of a self-paying account sees them, anyone else none, not even
// zeros.
func TestStandingPayer(t *testing.T) {
	p := &PayerStanding{PayerID: "0190a2b4-0000-7000-8000-0000000000aa", LiveMicros: 10_000_000, RecurringMicros: 864_000, RunwaySecs: 1_000_000}
	figures := `{"payerId":"0190a2b4-0000-7000-8000-0000000000aa","liveMicros":10000000,"recurringMicros":864000,"runwaySecs":1000000,"lasts":false}`
	if got := mustJSON(t, p); got != figures {
		t.Errorf("PayerStanding = %s", got)
	}
	if got := mustJSON(t, Standing{Payer: p}); !strings.HasSuffix(got, `,"payer":`+figures+`}`) {
		t.Errorf("a standing with the payer's figures = %s, want them under \"payer\"", got)
	}
	if got := mustJSON(t, Standing{}); strings.Contains(got, "payer") {
		t.Errorf("a standing without the payer's figures = %s, want no payer", got)
	}
}

// The prices are numbers in micro-USD, storage per copy, with the copies
// each byte is held in (storage-accounts-design.md §9, §13).
func TestPricesBody(t *testing.T) {
	if got, want := mustJSON(t, Prices{13_700, 50_000, 5}), `{"storageMicrosPerTibHour":13700,"hotMicrosPerGib":50000,"replicas":5}`; got != want {
		t.Errorf("Prices = %s\nwant %s", got, want)
	}
}

// LU-17: an upload listing spells its ids as decimals, its chunk hashes in
// base64, its state active, closing or erasing, each upload's status pending
// or available, and its registry id as 32 lowercase hex digits; RX-05: no
// upload names positions. It reads back as written.
func TestUploadListingJSON(t *testing.T) {
	owner := "0193a8f0-6c1e-7a00-8000-00000000000a"
	key := "0x00000000000000000000000000000000000000B2"
	l := UploadListing{Uploads: []ListedUpload{
		{FileID: 11, StartPos: 10, Status: UploadPending, UploaderAccount: owner, UploaderKey: key, FileSize: 5,
			DataHash: Hash(common.HexToHash("0x01")), ChunkHashes: []byte("leaf"), SubmittedAt: 1_793_354_400},
		{FileID: 1 << 60, StartPos: 1<<60 - 1, Status: UploadAvailable, UploaderAccount: owner, UploaderKey: key, FileSize: 8,
			DataHash: Hash(common.HexToHash("0x02")), ChunkHashes: []byte("leaf"), SubmittedAt: 1_793_354_401},
	}, CompleteThrough: 1 << 60, State: OwnerActive, ErasedThrough: 7, RegistryID: "0102030405060708090a0b0c0d0e0f10"}
	row := func(id, start, status, hash string, size, at int) string {
		return fmt.Sprintf(`{"fileId":%q,"startPos":%q,"status":%q,"uploaderAccount":%q,"uploaderKey":%q,"fileSize":%d,"dataHash":"%s%s",`+
			`"chunkHashes":"bGVhZg==","submittedAt":%d}`, id, start, status, owner, key, size, strings.Repeat("0", 63), hash, at)
	}
	want := `{"uploads":[` + row("11", "10", "pending", "1", 5, 1793354400) + "," +
		row("1152921504606846976", "1152921504606846975", "available", "2", 8, 1793354401) +
		`],"completeThrough":"1152921504606846976","state":"active","erasedThrough":"7","registryId":"0102030405060708090a0b0c0d0e0f10"}`
	if got := mustJSON(t, l); got != want {
		t.Fatalf("UploadListing = %s\nwant %s", got, want)
	}
	var back UploadListing
	if err := json.Unmarshal([]byte(want), &back); err != nil || !reflect.DeepEqual(back, l) {
		t.Errorf("decoded %+v, %v; want %+v", back, err, l)
	}
}

// LU-17: a listing names an owner state active, closing or erasing and an
// upload's status pending or available, and nothing else; its registry id
// is 32 lowercase hex digits.
func TestUploadListingNames(t *testing.T) {
	for s, name := range map[layoutv1.OwnerState]string{layoutv1.OwnerState_OWNER_STATE_ACTIVE: "active",
		layoutv1.OwnerState_OWNER_STATE_CLOSING: "closing", layoutv1.OwnerState_OWNER_STATE_ERASING: "erasing"} {
		if got, ok := OwnerStateName(s); !ok || got != name {
			t.Errorf("OwnerStateName(%v) = %q, %v; want %q", s, got, ok, name)
		}
		if got, err := ParseOwnerState(name); err != nil || got != s {
			t.Errorf("ParseOwnerState(%q) = %v, %v; want %v", name, got, err, s)
		}
	}
	for s, name := range map[layoutv1.FileStatus]string{layoutv1.FileStatus_FILE_STATUS_PENDING: "pending", layoutv1.FileStatus_FILE_STATUS_AVAILABLE: "available"} {
		if got, ok := UploadStatusName(s); !ok || got != name {
			t.Errorf("UploadStatusName(%v) = %q, %v; want %q", s, got, ok, name)
		}
		if got, err := ParseUploadStatus(name); err != nil || got != s {
			t.Errorf("ParseUploadStatus(%q) = %v, %v; want %v", name, got, err, s)
		}
	}
	if _, ok := OwnerStateName(layoutv1.OwnerState_OWNER_STATE_UNSPECIFIED); ok {
		t.Error("an unspecified owner state has a name")
	}
	if _, ok := UploadStatusName(layoutv1.FileStatus_FILE_STATUS_UNSPECIFIED); ok {
		t.Error("an unspecified status has a name")
	}
	for _, bad := range []string{"", "Active", "deleted"} {
		if _, err := ParseOwnerState(bad); err == nil {
			t.Errorf("ParseOwnerState(%q) read", bad)
		}
		if _, err := ParseUploadStatus(bad); err == nil {
			t.Errorf("ParseUploadStatus(%q) read", bad)
		}
	}
	id := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	if got, err := ParseRegistryID("0102030405060708090a0b0c0d0e0f10"); err != nil || got != id {
		t.Errorf("ParseRegistryID = %x, %v; want %x", got, err, id)
	}
	for _, bad := range []string{"", "0102030405060708090a0b0c0d0e0f", "0102030405060708090A0B0C0D0E0F10", "0x02030405060708090a0b0c0d0e0f10"} {
		if _, err := ParseRegistryID(bad); err == nil {
			t.Errorf("ParseRegistryID(%q) read", bad)
		}
	}
}
