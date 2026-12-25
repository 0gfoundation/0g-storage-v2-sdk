package main

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
)

// relayed is a fake relayer: its /v1/info answer (infoStatus, info), its
// answer to anything else (status, body, location), and the requests it
// took.
type relayed struct {
	mu         sync.Mutex
	infoStatus int
	info       string
	status     int
	body       string
	location   string
	requests   []*http.Request
}

func (r *relayed) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.Method == http.MethodGet && req.URL.Path == "/v1/info" {
		w.WriteHeader(r.infoStatus)
		_, _ = w.Write([]byte(r.info))
		return
	}
	r.requests = append(r.requests, req)
	if r.location != "" {
		w.Header().Set("Location", r.location)
	}
	w.WriteHeader(cmp.Or(r.status, http.StatusTeapot))
	_, _ = w.Write([]byte(r.body))
}

// GO-40: cleanup first checks that the relayer's /v1/info names the signing
// domain, then deletes each deletable record through it, signed as a Delete
// of its data hash under zg-kv and expecting file id position + 1, and
// forgets it. A 2xx counts only as the relayer's Deletion of that file id,
// and a 404 only with the relayer's NotFound body. Anything else (no
// relayer info or another domain, a plain or a no-route 404, a redirect, a
// 2xx that is no Deletion of the file, a 500) stops it with nothing
// forgotten: a wrong -relayer deletes and forgets nothing.
func TestCleanupDeletesThroughTheRelayer(t *testing.T) {
	h := common.Hash{0xab, 31: 0xcd}
	d := kvauth.Domain{ChainID: 7, VerifyingContract: common.Address{0xcc}}
	info := func(d kvauth.Domain) string {
		b, err := json.Marshal(relaywire.Info{ChunkSize: 1 << 20, Domain: relaywire.DomainOf(relayauth.Domain(d))})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	notFound := `{"code":"NotFound","reason":"","message":"no such file","retry":false}`
	for _, c := range []struct {
		name       string
		infoStatus int
		info       string
		status     int
		body       string
		location   string
		deletes    int    // DELETE requests the relayer takes
		says       string // in stderr when it fails; "" when it succeeds
	}{
		{"deleted", 200, info(d), http.StatusOK, `{"fileId":"101","deletedAt":1,"deletedNow":true,"erasing":0}`, "", 1, ""},
		{"the relayer's NotFound", 200, info(d), http.StatusNotFound, notFound, "", 1, ""},
		{"no relayer at the URL", http.StatusNotFound, `{"code":"NotFound","reason":"","message":"no route /v1/info","retry":false}`, 0, "", "", 0, "no route"},
		{"another domain", 200, info(kvauth.Domain{ChainID: 8, VerifyingContract: common.Address{0xcc}}), 0, "", "", 0, "domain"},
		{"info that is no Info", 200, "<html>", 0, "", "", 0, "info"},
		{"a plain 404", 200, info(d), http.StatusNotFound, "404 page not found", "", 1, "404 page not found"},
		{"a redirect", 200, info(d), http.StatusMovedPermanently, "", "/v1/files/moved", 1, "/v1/files/moved"},
		{"a 2xx that is no Deletion", 200, info(d), http.StatusOK, "ok", "", 1, "ok"},
		{"a Deletion of another file", 200, info(d), http.StatusOK, `{"fileId":"102","deletedAt":1,"deletedNow":true,"erasing":0}`, "", 1, "102"},
		{"a 500", 200, info(d), http.StatusInternalServerError, "boom", "", 1, "boom"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := &fakenode.Node{
				Deletable: func(*kvinstancev1.DeletableRequest) (*kvinstancev1.DeletableReply, error) {
					return &kvinstancev1.DeletableReply{Entries: []*kvinstancev1.DeletableEntry{{Position: 100, DataHash: h[:]}}}, nil
				},
				Forget: func(*kvinstancev1.ForgetRequest) (*kvinstancev1.ForgetReply, error) {
					return &kvinstancev1.ForgetReply{}, nil
				},
			}
			rl := &relayed{infoStatus: c.infoStatus, info: c.info, status: c.status, body: c.body, location: c.location}
			srv := httptest.NewServer(rl)
			t.Cleanup(srv.Close)
			args := append([]string{"cleanup", "-insecure", "-node", fakenode.Start(t, n), "-owner", owner10, "-relayer", srv.URL + "/"},
				signedBy(t, kvexample.Key(10), d)...)
			code, out, errOut := kvload(t, args...)
			forgets := n.Calls("Forget")
			if len(rl.requests) != c.deletes {
				t.Fatalf("%d requests past /v1/info, want %d", len(rl.requests), c.deletes)
			}
			if c.says != "" {
				if code != exitFailed || len(forgets) != 0 || !strings.Contains(errOut, c.says) {
					t.Fatalf("exit %d, %q, %d forgets; want 1 naming %q, none forgotten", code, errOut, len(forgets), c.says)
				}
				return
			}
			if code != exitOK || out != "deleted 1\n" {
				t.Fatalf("exit %d, stdout %q, stderr %q; want deleted 1", code, out, errOut)
			}
			if len(forgets) != 1 || len(forgets[0].(*kvinstancev1.ForgetRequest).GetPositions()) != 1 || forgets[0].(*kvinstancev1.ForgetRequest).GetPositions()[0] != 100 {
				t.Fatalf("forgets %v, want Forget([100])", forgets)
			}
			req := rl.requests[0]
			if want := "/v1/files/" + hex.EncodeToString(h[:]) + "?label=7a672d6b76&expectedFileId=101"; req.Method != http.MethodDelete || req.RequestURI != want {
				t.Fatalf("%s %s, want DELETE %s", req.Method, req.RequestURI, want)
			}
			signedAt, err := strconv.ParseUint(req.Header.Get("X-0G-Signed-At"), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			sig, err := hex.DecodeString(strings.TrimPrefix(req.Header.Get("X-0G-Signature"), "0x"))
			if err != nil {
				t.Fatal(err)
			}
			st := relayauth.Statement{Kind: relayauth.Delete, Label: []byte("zg-kv"), DataHash: h, SignedAt: signedAt}
			if got, err := relayauth.Recover(relayauth.Domain(d), st, sig); err != nil || got != crypto.PubkeyToAddress(kvexample.Key(10).PublicKey) {
				t.Fatalf("the signature recovers %v, %v; want key 10's address", got, err)
			}
		})
	}
}
