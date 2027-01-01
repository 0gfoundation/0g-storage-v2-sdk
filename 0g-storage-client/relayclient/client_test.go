package relayclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/httptransport"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

func testKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := crypto.HexToECDSA(strings.Repeat("77", 32))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// fast waits milliseconds where a client waits seconds.
var fast = Options{Wait: 200 * time.Millisecond, Backoff: time.Millisecond, MaxBackoff: 4 * time.Millisecond, HotWait: 300 * time.Millisecond}

// client is a client of url signing with the test key under the fake's
// domain, opts over fast.
func client(t *testing.T, url string, opts ...func(*Options)) *Client {
	t.Helper()
	o := fast
	for _, f := range opts {
		f(&o)
	}
	c, err := New(url, testKey(t), relayfake.Domain, o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// script serves each request as answer says, counting them.
func script(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) (string, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		answer(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

// scriptSigned is script for requests that are signed: GET /v1/info, which
// a client asks before its first begin or delete, is answered as the fake
// answers it, on the fake's domain, and neither handed to answer nor
// counted.
func scriptSigned(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) (string, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	url, _ := script(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/info" {
			_ = json.NewEncoder(w).Encode(relaywire.Info{ChunkSize: 4, MaxFileSize: 1 << 30, MaxPartBytes: 1 << 20, Domain: relaywire.DomainOf(relayfake.Domain)})
			return
		}
		n.Add(1)
		answer(w, r)
	})
	return url, &n
}

// A relayer is reached over HTTPS, or over plain HTTP on loopback alone,
// where nobody else sees a signed request (relayer-design.md §7.3).
func TestNewRefusesCleartextAwayFromLoopback(t *testing.T) {
	for _, ok := range []string{"https://relayer.example", "https://relayer.example/prefix", "http://127.0.0.1:8080", "http://localhost:8080", "http://[::1]:8080"} {
		if _, err := New(ok, nil, relayfake.Domain, Options{}); err != nil {
			t.Errorf("New(%q) = %v, want it taken", ok, err)
		}
	}
	for _, bad := range []string{"http://relayer.example", "http://10.0.0.11:8080", "ftp://relayer.example", "relayer.example", ""} {
		if _, err := New(bad, nil, relayfake.Domain, Options{}); err == nil {
			t.Errorf("New(%q) took it, want a refusal", bad)
		}
	}
}

func TestInfo(t *testing.T) {
	f := relayfake.New(t)
	got, err := client(t, f.URL()).Info(context.Background())
	if err != nil || got.ChunkSize != 4 || got.MaxFileSize != 1<<30 || got.MaxPartBytes != 256<<20 {
		t.Fatalf("Info = %+v, %v", got, err)
	}
}

// /v1/info naming a chunk size the protocol never uses is the relayer's
// answer malformed: an upload would size its buffers by it.
func TestInfoRefusesAChunkSizeOutsideTheProtocol(t *testing.T) {
	for _, size := range []int64{0, -1, layout.MaxChunkSize + 1} {
		f := relayfake.New(t)
		f.ChunkSize = size
		if got, err := client(t, f.URL()).Info(context.Background()); !errors.Is(err, ErrMalformedAnswer) {
			t.Errorf("Info naming %d-byte chunks = %+v, %v; want ErrMalformedAnswer", size, got, err)
		}
	}
}

// A refusal is an *Error with the answer's status, code, reason, message and
// retry, what a part stored and moved, Retry-After and Date.
func TestRefusalCarriesItsAnswer(t *testing.T) {
	url, _ := scriptSigned(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.Header().Set("Date", "Sun, 01 Nov 2026 00:00:00 GMT")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"InvalidArgument","reason":"CHUNK_MISMATCH","message":"chunk 3","retry":false,"stored":[[0,3]],"moved":[[1,"9007199254740993"]]}`))
	})
	_, err := client(t, url).Delete(context.Background(), make([]byte, 32))
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("Delete = %v, want an *Error", err)
	}
	want := Error{Status: 409, Code: "InvalidArgument", Reason: "CHUNK_MISMATCH", Message: "chunk 3", Stored: relaywire.ChunkRanges{{From: 0, To: 3}},
		Moved: map[int]uint64{1: 9007199254740993}, RetryAfter: 7 * time.Second, Date: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	if e.Status != want.Status || e.Code != want.Code || e.Reason != want.Reason || e.Message != want.Message || e.Retry ||
		len(e.Stored) != 1 || e.Stored[0] != want.Stored[0] || e.Moved[1] != want.Moved[1] || e.RetryAfter != want.RetryAfter || !e.Date.Equal(want.Date) {
		t.Fatalf("Error = %+v, want %+v", *e, want)
	}
	if e.Transient() {
		t.Error("a CHUNK_MISMATCH is transient, want final")
	}
}

// A success answer of another shape is an error, made once.
func TestMalformedAnswer(t *testing.T) {
	url, n := scriptSigned(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"fileId":9,"deletedAt":1790000000,"deletedNow":true,"erasing":2}`)) // a number, not a decimal string
	})
	if _, err := client(t, url).Delete(context.Background(), make([]byte, 32)); err == nil || !strings.Contains(err.Error(), "answer") || n.Load() != 1 {
		t.Fatalf("Delete = %v after %d requests, want the answer refused after one", err, n.Load())
	}
}

// A redirect is refused, not followed: following it would carry the
// signature and the write permission to another server, maybe in the clear.
func TestRedirectRefused(t *testing.T) {
	target, reached := script(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"stored":[[0,1]],"moved":[]}`))
	})
	url, n := script(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+r.URL.Path, http.StatusTemporaryRedirect)
	})
	_, err := client(t, url).Part(context.Background(), transfer.As{}, 4, make([]byte, 32), 1, 0, []byte("cap"), []byte("abcd"))
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusTemporaryRedirect || e.Transient() || !strings.Contains(e.Message, target) {
		t.Fatalf("Part = %v, want the 307 refused, naming where it pointed", err)
	}
	if n.Load() != 1 || reached.Load() != 0 {
		t.Fatalf("%d requests to the relayer, %d to the redirect's target; want 1 and none", n.Load(), reached.Load())
	}
}

// An answer that is not the API's JSON came from something in front of the
// relayer: a proxy's 502 may pass when made again, a 404 page not.
func TestAnswerNotTheAPIs(t *testing.T) {
	for status, transient := range map[int]bool{502: true, 504: true, 404: false} {
		url, _ := script(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("<html>no</html>"))
		})
		_, err := client(t, url, func(o *Options) { o.Wait = -1 }).Info(context.Background())
		var e *Error
		if !errors.As(err, &e) || e.Status != status || e.Transient() != transient {
			t.Errorf("%d: %v, want an *Error, transient %v", status, err, transient)
		}
	}
}

// A request no answer came back to is status 0, which may pass when made
// again; one the caller's context ended is the context's error.
func TestUnanswered(t *testing.T) {
	_, err := client(t, "http://127.0.0.1:1", func(o *Options) { o.Wait = -1 }).Info(context.Background())
	var e *Error
	if !errors.As(err, &e) || e.Status != 0 || !e.Transient() {
		t.Fatalf("Info of a closed port = %v, want status 0, transient", err)
	}
	url, _ := script(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := client(t, url).Info(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Info past its context = %v, want context.DeadlineExceeded", err)
	}
}

// A response's headers are awaited for Options.Timeout and no longer: a
// relayer that never answers is given up on then, as a request no answer
// came back to, long before the caller's own deadline.
func TestTimeoutGivesUpOnASilentRelayer(t *testing.T) {
	url, _ := script(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	_, err := client(t, url, func(o *Options) { o.Timeout, o.Wait = 300*time.Millisecond, -1 }).Info(ctx)
	took := time.Since(start)
	var e *Error
	if !errors.As(err, &e) || e.Status != 0 || took < 300*time.Millisecond || took > 3*time.Second {
		t.Fatalf("Info of a silent relayer = %v after %v, want status 0 after the 300 ms timeout", err, took)
	}
}

// A statement refused as stale corrects the signing clock from the answer's
// Date and is signed again, once; the corrected clock signs what follows.
func TestClockCorrectedFromAStaleRefusal(t *testing.T) {
	f := relayfake.New(t)
	f.Skew = time.Hour
	c := client(t, f.URL())
	if _, _, err := c.UploadFile(context.Background(), bytes.NewReader([]byte("abcdefgh")), 8); err != nil {
		t.Fatal(err)
	}
	if got := f.Calls(); strings.Join(got, ",") != "info,begin,begin,part 0,complete" {
		t.Fatalf("calls = %v, want the begin signed again once and nothing after it", got)
	}
}

// A clock that falls an hour behind mid-upload has the next part refused as
// stale: the clock is corrected from the refusal's Date and the part signed
// again once, and the upload goes on from where it was.
func TestPartSignedAgainWhenTheClockDriftsMidUpload(t *testing.T) {
	f := relayfake.New(t)
	f.OnPart = func(_ *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		if from == 0 {
			f.Drift(time.Hour)
		}
		return nil
	}
	c := client(t, f.URL(), func(o *Options) { o.PartBytes = 8 })
	if _, _, err := c.UploadFile(context.Background(), bytes.NewReader(make([]byte, 16)), 16); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.Calls(), ","); got != "info,begin,part 0,part 2,part 2,complete" {
		t.Fatalf("calls = %s, want the stale part signed again once, nothing before it sent again", got)
	}
}

// A clock already right, refused as stale, is not signed again: the same
// signedAt would be refused again.
func TestStaleRefusalWithTheRightClockNotSignedAgain(t *testing.T) {
	url, n := scriptSigned(t, func(w http.ResponseWriter, r *http.Request) {
		// The relayer's clock agrees with the signer's: its Date is the second
		// the request was signed in, however late in that second it answers.
		at, _ := strconv.ParseInt(r.Header.Get("X-0G-Signed-At"), 10, 64)
		w.Header().Set("Date", time.Unix(at, 0).UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"PermissionDenied","reason":"AUTHORIZATION_EXPIRED","message":"stale","retry":false}`))
	})
	if _, err := client(t, url).Delete(context.Background(), make([]byte, 32)); err == nil || n.Load() != 1 {
		t.Fatalf("Delete = %v after %d requests, want the refusal after one", err, n.Load())
	}
}

// A delete refused as signed before its file, by a clock that lags, is signed
// again at the corrected clock (relayer-design.md §3.4).
func TestDeleteSignedAgainWhenItsClockLags(t *testing.T) {
	ahead := time.Now().Add(5 * time.Second)
	url, n := scriptSigned(t, func(w http.ResponseWriter, r *http.Request) {
		if at, _ := strconv.ParseInt(r.Header.Get("X-0G-Signed-At"), 10, 64); at < ahead.Unix()-1 {
			w.Header().Set("Date", ahead.UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"PermissionDenied","reason":"AUTHORIZATION_MISMATCH","message":"signed before the file","retry":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"fileId":"9","deletedAt":1790000000,"deletedNow":true,"erasing":2}`))
	})
	d, err := client(t, url).Delete(context.Background(), make([]byte, 32))
	if err != nil || n.Load() != 2 || d != (transfer.Deletion{FileID: 9, DeletedAt: time.Unix(1_790_000_000, 0).UTC(), DeletedNow: true, Erasing: 2}) {
		t.Fatalf("Delete = %+v, %v after %d requests; want it signed again once", d, err, n.Load())
	}
}

// What may pass is made again after its Retry-After; what may not, once.
func TestRetriesWhatMayPass(t *testing.T) {
	url, n := script(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"ResourceExhausted","reason":"RATE_LIMITED","message":"slow down","retry":false}`))
	})
	start := time.Now()
	_, err := client(t, url, func(o *Options) { o.Wait = 1500 * time.Millisecond }).Info(context.Background())
	if err == nil || n.Load() != 2 || time.Since(start) < time.Second {
		t.Fatalf("Info = %v after %d requests in %v; want two, a second apart, then the 429", err, n.Load(), time.Since(start))
	}
	url, n = script(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"FailedPrecondition","reason":"CAPABILITY_STALE","message":"stale","retry":false}`))
	})
	if _, err := client(t, url).Info(context.Background()); err == nil || n.Load() != 1 {
		t.Fatalf("Info = %v after %d requests, want one", err, n.Load())
	}
}

// Delete deletes the signer's file through the relayer and reports progress
// when made again; a file it does not have is transfer.ErrNoSuchFile.
func TestDelete(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	data := []byte("abcdefghij")
	_, m, err := c.UploadFile(context.Background(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	h, _ := hex.DecodeString(m.DataHash)
	d, err := c.Delete(context.Background(), h)
	if err != nil || d != (transfer.Deletion{FileID: 1, DeletedAt: time.Unix(1_790_000_000, 0).UTC(), DeletedNow: true, Erasing: 3}) {
		t.Fatalf("Delete = %+v, %v", d, err)
	}
	if d, err := c.Delete(context.Background(), h); err != nil || d.DeletedNow {
		t.Fatalf("Delete again = %+v, %v; want the earlier deletion reported", d, err)
	}
	if _, err := c.Delete(context.Background(), make([]byte, 32)); !errors.Is(err, transfer.ErrNoSuchFile) {
		t.Fatalf("Delete of no file = %v, want transfer.ErrNoSuchFile", err)
	}
	if u := f.Upload(1); u.User != crypto.PubkeyToAddress(testKey(t).PublicKey) {
		t.Fatalf("the upload is %s's, want the key's", u.User)
	}
}

// ListFiles is signed by the client's key (storage-accounts-design.md §6,
// §7): GET /v1/files?limit=2 whose signature recovers, as a List statement,
// to the key, answered with a page of that signer's files, newest first,
// and none of another key's; the page's next reads the rest. A client
// without a key asks nothing.
func TestListFilesIsSignedByTheKey(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	for _, s := range []string{"aaaa", "bbbbbb", "cc"} {
		if _, _, err := c.UploadFile(context.Background(), strings.NewReader(s), int64(len(s))); err != nil {
			t.Fatal(err)
		}
	}
	otherKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(f.URL(), otherKey, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := other.UploadFile(context.Background(), strings.NewReader("dddd"), 4); err != nil {
		t.Fatal(err)
	}
	user := crypto.PubkeyToAddress(testKey(t).PublicKey)
	f.SetVisibility(3, relayfake.FileVisibility{Public: true, Object: true})
	first, err := c.ListFiles(context.Background(), 2, 0)
	if err != nil || len(first.Files) != 2 || first.Files[0].FileID != 3 || first.Files[1].FileID != 2 || first.Next != 2 {
		t.Fatalf("first page = %+v, %v; want files 3 and 2, next 2", first, err)
	}
	if f := first.Files[0]; f.FileSize != 2 || len(f.DataHash) != 32 || !f.AvailableAt.Equal(time.Unix(1_790_000_003, 0)) || !f.Public || !f.Object {
		t.Fatalf("file 3 listed as %+v", f)
	}
	if f := first.Files[1]; f.Public || f.Object {
		t.Fatalf("file 2 listed as %+v; want it private", f)
	}
	last, err := c.ListFiles(context.Background(), 0, first.Next)
	if err != nil || len(last.Files) != 1 || last.Files[0].FileID != 1 || last.Next != 0 {
		t.Fatalf("last page = %+v, %v; want file 1 and no next", last, err)
	}
	if asks := f.ListAsks(); len(asks) != 2 || asks[0] != (relayfake.ListAsk{User: user, Query: "limit=2"}) ||
		asks[1] != (relayfake.ListAsk{User: user, Query: "before=2"}) {
		t.Fatalf("listings asked %+v; want limit=2 then before=2, both signed by %s", asks, user.Hex())
	}

	keyless, err := New(f.URL(), nil, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.Calls())
	if _, err := keyless.ListFiles(context.Background(), 2, 0); err == nil || len(f.Calls()) != before {
		t.Errorf("a keyless ListFiles = %v after %d requests; want an error before any", err, len(f.Calls())-before)
	}
}

// A relayer naming another signing domain than the client's own is refused
// before the client's first begin or delete, naming both: each statement
// would recover to another address there, a key no account holds. The
// client never signs
// under the relayer's domain, and asks for it once.
func TestDomainMismatchRefusedBeforeSigning(t *testing.T) {
	f := relayfake.New(t)
	other := relayauth.Domain{ChainID: 1, VerifyingContract: relayfake.Domain.VerifyingContract}
	c, err := New(f.URL(), testKey(t), other, fast)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _, err = c.UploadFile(ctx, strings.NewReader("abcdefgh"), 8)
	if !errors.Is(err, ErrDomainMismatch) || !strings.Contains(err.Error(), relaywire.DomainOf(relayfake.Domain).String()) ||
		!strings.Contains(err.Error(), relaywire.DomainOf(other).String()) {
		t.Fatalf("UploadFile = %v, want ErrDomainMismatch naming both domains", err)
	}
	if _, err := c.Delete(ctx, make([]byte, 32)); !errors.Is(err, ErrDomainMismatch) {
		t.Fatalf("Delete = %v, want ErrDomainMismatch", err)
	}
	if _, err := c.Begin(ctx, transfer.As{}, 0, make([]byte, 32), nil, false, nil); !errors.Is(err, ErrDomainMismatch) {
		t.Fatalf("Begin = %v, want ErrDomainMismatch", err)
	}
	if got := calls(f); got != "info" {
		t.Fatalf("calls = %s, want /v1/info alone, once, and nothing signed", got)
	}
	// An object's upload asks the limits first, before it hashes anything.
	h := relayfake.New(t)
	ch, err := New(h.URL(), testKey(t), other, fast)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ch.Limits(ctx); !errors.Is(err, ErrDomainMismatch) || calls(h) != "info" {
		t.Fatalf("Limits = %v, calls %s; want ErrDomainMismatch after /v1/info alone", err, calls(h))
	}
	g := relayfake.New(t)
	same := client(t, g.URL())
	for range 2 {
		if _, err := same.Delete(ctx, make([]byte, 32)); !errors.Is(err, transfer.ErrNoSuchFile) {
			t.Fatalf("Delete through a relayer of the client's domain = %v", err)
		}
	}
	if got := calls(g); got != "info,delete,delete" {
		t.Fatalf("calls = %s, want the domain asked once", got)
	}
}

// Without a key a client reads, but signs nothing.
func TestNoKeyNoSignedRequests(t *testing.T) {
	f := relayfake.New(t)
	c, err := New(f.URL(), nil, relayauth.Domain{ChainID: 1}, fast)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Delete(context.Background(), make([]byte, 32)); err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("Delete without a key = %v, want it refused", err)
	}
}

// The fake relayer, as the relayer, serves no free download and no file
// info: both are the API's JSON 404, a route it does not have, even for a
// stored file.
func TestRelayfakeServesNoFreeDownload(t *testing.T) {
	f := relayfake.New(t)
	h := hex.EncodeToString(uploaded(t, f, []byte("the quick brown fox")))
	for _, path := range []string{"/v1/files/" + h, "/v1/files/" + h + "/info"} {
		resp, err := http.Get(f.URL() + path)
		if err != nil {
			t.Fatal(err)
		}
		var e relaywire.Error
		err = json.NewDecoder(resp.Body).Decode(&e)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || err != nil || e.Code != "NotFound" {
			t.Errorf("GET %s = %d %+v, %v; want the JSON 404 NotFound", path, resp.StatusCode, e, err)
		}
	}
	if got := f.Calls(); slices.Contains(got, "download") || slices.Contains(got, "file info") {
		t.Fatalf("calls %v; want neither a download nor a file info served", got)
	}
}

// A 404 on a delete is no such file only when it is the relayer's NotFound
// refusal: a proxy's plain-text 404 is an error, never done, so a caller
// does not forget a file that was never deleted.
func TestDeleteOnlyTheRelayersNotFoundIsNoSuchFile(t *testing.T) {
	for body, noFile := range map[string]bool{
		"404 page not found": false,
		`{"code":"NotFound","reason":"FILE_NOT_FOUND","message":"no such file","retry":false}`: true,
	} {
		url, _ := scriptSigned(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(body))
		})
		c := client(t, url)
		ctx := context.Background()
		if _, err := c.Delete(ctx, make([]byte, 32)); err == nil || errors.Is(err, transfer.ErrNoSuchFile) != noFile {
			t.Errorf("Delete answered %q = %v; want an error, ErrNoSuchFile %v", body, err, noFile)
		}
		if err := c.DeleteLabelled(ctx, []byte("zg-kv"), make([]byte, 32), 0); (err == nil) != noFile || errors.Is(err, transfer.ErrNoSuchFile) {
			t.Errorf("DeleteLabelled answered %q = %v; want nil %v, never ErrNoSuchFile", body, err, noFile)
		}
	}
}

// LB-30: DeleteLabelled deletes the key's file under the label, signed over
// it, when its id is the one expected; another id expected, or no such file,
// answers 404, which is done: nil, the file left alone.
func TestDeleteLabelledTreatsNotFoundAsDone(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	ctx := context.Background()
	data := []byte("abcdefghij")
	id, err := c.UploadLabelled(ctx, "", []byte("zg-kv"), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	h := f.Upload(id).DataHash
	if err := c.DeleteLabelled(ctx, []byte("zg-kv"), h[:], 42); err != nil || f.Upload(id).Deleted {
		t.Fatalf("DeleteLabelled expecting file 42 = %v, deleted %v; want nil and the file kept", err, f.Upload(id).Deleted)
	}
	if err := c.DeleteLabelled(ctx, []byte("zg-kv"), h[:], id); err != nil || !f.Upload(id).Deleted {
		t.Fatalf("DeleteLabelled expecting file %d = %v, deleted %v; want it deleted", id, err, f.Upload(id).Deleted)
	}
	if err := c.DeleteLabelled(ctx, []byte("zg-kv"), make([]byte, 32), 0); err != nil {
		t.Fatalf("DeleteLabelled of no file = %v, want nil", err)
	}
	keyless, err := New(f.URL(), nil, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyless.DeleteLabelled(ctx, []byte("zg-kv"), h[:], id); !errors.Is(err, errNoKey) {
		t.Fatalf("DeleteLabelled without a key = %v, want errNoKey", err)
	}
}

// Requests to the relayer and to hot nodes go through httptransport's
// transport, so a connection that died without a word is replaced. The answer
// to a ping is given pingWait: it waits behind the part being sent, and a
// balancer that buffers the part says nothing until it has all of it.
func TestNewPingsItsConnections(t *testing.T) {
	c, err := New("https://relayer.example", nil, relayauth.Domain{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for name, hc := range map[string]*http.Client{"relayer": c.http, "hot nodes": c.hot} {
		tr, ok := hc.Transport.(*http.Transport)
		if !ok || tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout != httptransport.PingAfter {
			t.Errorf("%s: sent to through a transport that does not ping", name)
		} else if tr.HTTP2.PingTimeout != pingWait {
			t.Errorf("%s: a ping's answer is given %v, want %v", name, tr.HTTP2.PingTimeout, pingWait)
		}
	}
}
