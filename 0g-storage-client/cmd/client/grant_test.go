package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// testOwner is an account id, as a public link's ?owner= names it.
const testOwner = "0b5e8c3a-6f0e-4c1e-9a43-2f1d7e3b9c11"

// signedGrant is a day's grant of hash (a ReadObject one when object),
// signed with the hex key under the fake's domain, encoded.
func signedGrant(t *testing.T, hexKey string, object bool, hash string) string {
	t.Helper()
	k, err := crypto.HexToECDSA(hexKey)
	if err != nil {
		t.Fatal(err)
	}
	now := uint64(time.Now().Unix())
	g, err := relayauth.SignGrant(relayfake.Domain, object, common.HexToHash(hash), now, now+86400, k)
	if err != nil {
		t.Fatal(err)
	}
	return g.Encode()
}

// uploadedFile uploads content through f with a fresh key, and answers
// the key's hex, its file, and the file's data hash.
func uploadedFile(t *testing.T, f *relayfake.Relayer, content string) (hexKey, key, hash string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	hexKey, _ = testKeyHex(t)
	key = keyFile(t, hexKey, 0o600)
	if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...); code != 0 {
		t.Fatalf("upload: exit %d, %s", code, stderr)
	}
	m, err := transfer.LoadManifest(file + ".manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	return hexKey, key, m.DataHash
}

// download -grant and -owner send both in the ticket request's body, here
// with no key: an outside reader of a shared file.
func TestDownloadSendsGrantAndOwner(t *testing.T) {
	f := relayfake.New(t)
	f.AddHotNode(t, 7)
	hexKey, _, hash := uploadedFile(t, f, "the quick brown fox")
	grant := signedGrant(t, hexKey, false, hash)
	t.Setenv("CLIENT_USER_KEY", "")
	out := filepath.Join(t.TempDir(), "out")
	if code, stderr := download(append(relayerArgs(f), "-hash", hash, "-grant", grant, "-owner", testOwner, "-out", out)...); code != 0 {
		t.Fatalf("download: exit %d, %s", code, stderr)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "the quick brown fox" {
		t.Fatalf("-out holds %q, %v", b, err)
	}
	if got := f.TicketAsks(); len(got) != 1 || !got[0].Anonymous || got[0].Grant != grant || got[0].Owner != testOwner {
		t.Fatalf("tickets %+v; want one, anonymous, with the grant and the owner", got)
	}
}

// A malformed -grant (padded, in the standard alphabet, cut short) is the
// usage error naming -grant, before anything is asked of the relayer.
func TestDownloadMalformedGrantIsAUsageError(t *testing.T) {
	f := relayfake.New(t)
	hexKey, key, hash := uploadedFile(t, f, "abcd")
	grant := signedGrant(t, hexKey, false, hash)
	out := filepath.Join(t.TempDir(), "out")
	for name, g := range map[string]string{
		"padded":            grant[:len(grant)-1] + "=",
		"standard alphabet": "+" + grant[1:],
		"cut short":         grant[:len(grant)-1],
	} {
		code, stderr := download(append(relayerArgs(f), "-user-key", key, "-hash", hash, "-grant", g, "-out", out)...)
		if code != 2 || !strings.Contains(stderr, "-grant") {
			t.Errorf("%s: exit %d, stderr %q; want the usage error 2 naming -grant", name, code, stderr)
		}
	}
	if got := f.TicketAsks(); len(got) != 0 {
		t.Fatalf("tickets %+v; want none asked", got)
	}
}

// download -object -grant sends an object's grant with the list's ticket
// request, and with each piece's beside the list's bytes, which the grant
// opens the piece by.
func TestObjectDownloadSendsListPerPiece(t *testing.T) {
	f := objectFake(t)
	f.AddHotNode(t, 7)
	hexKey, _ := testKeyHex(t)
	id := uploadObject(t, f, objectContent, keyFile(t, hexKey, 0o600))
	grant := signedGrant(t, hexKey, true, id)
	t.Setenv("CLIENT_USER_KEY", "")
	out := filepath.Join(t.TempDir(), "out")
	if code, stderr := download(append(relayerArgs(f), "-object", id, "-grant", grant, "-out", out)...); code != 0 {
		t.Fatalf("download -object: exit %d, %s", code, stderr)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != objectContent {
		t.Fatalf("-out holds %q, %v; want the object", b, err)
	}
	asks := f.TicketAsks()
	if len(asks) != 4 || asks[0].Grant != grant || asks[0].ObjectList != nil {
		t.Fatalf("tickets %+v; want the list's, with the grant and no list, then three pieces'", asks)
	}
	var list []byte
	for fid := uint64(1); f.Upload(fid) != nil; fid++ {
		if u := f.Upload(fid); u.DataHash == common.HexToHash(id) {
			for i := range u.Leaves {
				list = append(list, u.Data[i]...)
			}
		}
	}
	if len(list) == 0 {
		t.Fatal("no list stored under the object id")
	}
	for i, a := range asks[1:] {
		if a.Grant != grant || !bytes.Equal(a.ObjectList, list) {
			t.Errorf("piece %d's ask %+v; want the grant and the list's bytes", i, a)
		}
	}
}
