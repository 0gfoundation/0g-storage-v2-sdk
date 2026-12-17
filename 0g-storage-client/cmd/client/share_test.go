package main

import (
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

func share(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runShare(args, stdout, stderr)
}

// sharedGrant runs share with args and answers the grant, link and expiry
// it printed, one per line.
func sharedGrant(t *testing.T, args ...string) (relayauth.Grant, string, time.Time) {
	t.Helper()
	code, stdout, stderr := runVerb(share, args...)
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if code != 0 || len(lines) != 3 {
		t.Fatalf("share: exit %d, stdout %q, stderr %q; want grant=, link= and expiresAt=", code, stdout, stderr)
	}
	enc, ok1 := strings.CutPrefix(lines[0], "grant=")
	link, ok2 := strings.CutPrefix(lines[1], "link=")
	exp, ok3 := strings.CutPrefix(lines[2], "expiresAt=")
	g, err := relayauth.ParseGrant(enc)
	at, terr := time.Parse(time.RFC3339, exp)
	if !ok1 || !ok2 || !ok3 || err != nil || terr != nil {
		t.Fatalf("share printed %q: %v, %v", stdout, err, terr)
	}
	if want := link[strings.LastIndex(link, "?grant=")+len("?grant="):]; want != enc {
		t.Fatalf("link %s does not carry the grant %s", link, enc)
	}
	if at.Unix() != int64(g.ExpiresAt) {
		t.Fatalf("expiresAt %s; the grant's is %d", at, g.ExpiresAt)
	}
	return g, link, at
}

// share -hash signs a day's Read grant of the file with the key, locally,
// and prints it with the relayer's link for it, the hash in lower-case hex
// without 0x, and when it expires.
func TestShareDefaultsTo24h(t *testing.T) {
	f := relayfake.New(t)
	hexKey, user := testKeyHex(t)
	hash := strings.Repeat("ab", 32)
	g, link, _ := sharedGrant(t, append(relayerArgs(f), "-hash", hash, "-user-key", keyFile(t, hexKey, 0o600))...)
	if g.Object || g.Hash != common.HexToHash(hash) || g.ExpiresAt-g.SignedAt != 86400 {
		t.Fatalf("grant %+v; want a 24-hour Read grant of %s", g, hash)
	}
	if s, _ := g.Signer(relayfake.Domain); s.Hex() != user {
		t.Fatalf("signed by %s; want %s", s, user)
	}
	if !strings.HasPrefix(link, f.URL()+"/v1/files/"+hash+"?grant=") {
		t.Fatalf("link %s; want the relayer's link route for %s", link, hash)
	}
	for _, c := range f.Calls() {
		if c != "info" {
			t.Fatalf("calls %v; want nothing asked of the relayer but its domain", f.Calls())
		}
	}
}

// share -object signs a ReadObject grant of the object id, -expires long.
func TestShareObjectFlag(t *testing.T) {
	f := relayfake.New(t)
	hexKey, _ := testKeyHex(t)
	id := strings.Repeat("cd", 32)
	g, _, _ := sharedGrant(t, append(relayerArgs(f), "-hash", id, "-object", "-expires", "1h", "-user-key", keyFile(t, hexKey, 0o600))...)
	if !g.Object || g.Hash != common.HexToHash(id) || g.ExpiresAt-g.SignedAt != 3600 {
		t.Fatalf("grant %+v; want an hour's ReadObject grant of %s", g, id)
	}
}

// What share cannot sign is the usage error 2, naming why: no -hash, a life
// past 7 days or none, no relayer to name in the link, no key, or a relayer
// of another domain.
func TestShareUsageErrors(t *testing.T) {
	f := relayfake.New(t)
	hexKey, _ := testKeyHex(t)
	key := keyFile(t, hexKey, 0o600)
	hash := strings.Repeat("ab", 32)
	t.Setenv("CLIENT_USER_KEY", "")
	for name, c := range map[string]struct {
		args []string
		says string
	}{
		"no -hash":         {append(relayerArgs(f), "-user-key", key), "usage: client share"},
		"-object alone":    {append(relayerArgs(f), "-object", "-user-key", key), "usage: client share"},
		"a bad -hash":      {append(relayerArgs(f), "-hash", "0x12", "-user-key", key), "-hash"},
		"past 7 days":      {append(relayerArgs(f), "-hash", hash, "-expires", "169h", "-user-key", key), "7 days"},
		"no life":          {append(relayerArgs(f), "-hash", hash, "-expires", "0s", "-user-key", key), "-expires"},
		"under a second":   {append(relayerArgs(f), "-hash", hash, "-expires", "500ms", "-user-key", key), "7 days"},
		"no relayer":       {[]string{"-relayer", "", "-hash", hash, "-user-key", key}, "a share's link names a relayer"},
		"no key":           {append(relayerArgs(f), "-hash", hash), "user key"},
		"another's domain": {[]string{"-relayer", f.URL(), "-chain-id", "1", "-payouts", relayfake.Domain.VerifyingContract.Hex(), "-hash", hash, "-user-key", key}, "-chain-id"},
	} {
		if code, stdout, stderr := runVerb(share, c.args...); code != 2 || stdout != "" || !strings.Contains(stderr, c.says) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want the usage error 2 saying %q", name, code, stdout, stderr, c.says)
		}
	}
}
