package relaywire

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/object"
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

// A part's answer lists what it stored and where chunks moved, [] for none.
func TestWritten(t *testing.T) {
	if got := mustJSON(t, Written{}); got != `{"stored":[],"moved":[]}` {
		t.Errorf("Written{} = %s", got)
	}
}

// A listing's next is present, a decimal, while more may follow, and absent
// on the last page; each file says whether it is public, and as an object.
func TestListing(t *testing.T) {
	page := Listing{Files: []ListedFile{
		{FileID: 9, DataHash: Hash(common.HexToHash("0x01")), FileSize: 10, AvailableAt: 1_700_000_000},
		{FileID: 8, DataHash: Hash(common.HexToHash("0x02")), FileSize: 20, AvailableAt: 1_600_000_000, Public: true, Object: true},
	}, Next: 8}
	if got := mustJSON(t, page); got != `{"files":[{"fileId":"9","dataHash":"`+strings.Repeat("0", 63)+`1","fileSize":10,"availableAt":1700000000,"public":false,"object":false},`+
		`{"fileId":"8","dataHash":"`+strings.Repeat("0", 63)+`2","fileSize":20,"availableAt":1600000000,"public":true,"object":true}],"next":"8"}` {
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
	widest := HotRequest{Avoid: avoid, Grant: strings.Repeat("A", 152), ObjectList: make([]byte, object.MaxListSize), Owner: strings.Repeat("a", 36)}
	if n := len(mustJSON(t, widest)); n > HotRequestLimit {
		t.Errorf("the widest request is %d bytes, past HotRequestLimit %d", n, HotRequestLimit)
	}
}

// A visibility change answers the file, its two bits and its account; ended
// links answer the file and the new cutoff, unix seconds (§8.4).
func TestVisibility(t *testing.T) {
	v := Visibility{FileID: 12, Public: true, AccountID: "acct-1"}
	want := `{"fileId":"12","public":true,"object":false,"accountId":"acct-1"}`
	if got := mustJSON(t, v); got != want {
		t.Errorf("Visibility = %s, want %s", got, want)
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
		`{"accountId":"a","principalId":"","keyId":"","verdict":"serve","reason":"","resetsAt":0}`; got != want {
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
