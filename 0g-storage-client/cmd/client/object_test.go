package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
)

// objectFake is a fake relayer whose largest file leaves room for pieces of
// 64 bytes, 16 of its 4-byte chunks, not 128: a file of more than 64 bytes
// is an object. A list of three pieces, 156 bytes, fits too.
func objectFake(t *testing.T) *relayfake.Relayer {
	f := relayfake.New(t)
	f.MaxFileSize = 128 + 48 - 1
	return f
}

// objectContent is 150 bytes: three pieces of 64, 64 and 22.
var objectContent = strings.Repeat("0123456789", 15)

// uploadObject uploads content through f as key's, and answers the object
// id it printed.
func uploadObject(t *testing.T, f *relayfake.Relayer, content, key string, flags ...string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "object")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runVerb(upload, append(append(relayerArgs(f), flags...), "-file", file, "-user-key", key)...)
	m := regexp.MustCompile(`^client: upload: object ([0-9a-f]{64}) stored: size=\d+ pieces=\d+\n$`).FindStringSubmatch(stdout)
	if code != 0 || m == nil {
		t.Fatalf("upload: exit %d, stdout %q, stderr %q; want the object's id", code, stdout, stderr)
	}
	return m[1]
}

// upload stores a file bigger than one piece as an object, printing its id,
// and writes no manifest; -object makes any file one, and with -manifest is
// a usage error, as an object has none.
func TestUploadAnObjectThroughTheRelayer(t *testing.T) {
	f := objectFake(t)
	file, manifest, key, user := relayedFile(t, objectContent)
	code, stdout, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...)
	if code != 0 || !regexp.MustCompile(`^client: upload: object [0-9a-f]{64} stored: size=150 pieces=3\n$`).MatchString(stdout) {
		t.Fatalf("upload of 150 bytes: exit %d, stdout %q, stderr %q; want an object of three pieces", code, stdout, stderr)
	}
	if _, err := os.Stat(manifest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat %s = %v, want no manifest: an object is read by its id", manifest, err)
	}
	for id := uint64(1); id <= 4; id++ {
		if u := f.Upload(id); u == nil || !u.Available || u.User.Hex() != user {
			t.Fatalf("file %d = %+v, want the list and each piece stored, the user's", id, u)
		}
	}
	small, _, _, _ := relayedFile(t, "0123456789")
	if code, stdout, _ := runVerb(upload, append(relayerArgs(f), "-object", "-file", small, "-user-key", key)...); code != 0 || !strings.Contains(stdout, "size=10 pieces=1") {
		t.Fatalf("upload -object of 10 bytes: exit %d, stdout %q; want an object of one piece", code, stdout)
	}
	if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-object", "-manifest", manifest, "-file", file, "-user-key", key)...); code != 2 || !strings.Contains(stderr, "manifest") {
		t.Fatalf("upload -object -manifest: exit %d, stderr %q; want the usage error naming the manifest", code, stderr)
	}
}

// download -object writes the object to -out, its list and each piece read
// hot through the relayer, on tickets the key signs for.
func TestDownloadAnObjectThroughTheRelayer(t *testing.T) {
	f := objectFake(t)
	f.AddHotNode(t, 7)
	_, _, key, _ := relayedFile(t, "")
	id := uploadObject(t, f, objectContent, key)
	out := filepath.Join(t.TempDir(), "out")
	var stderr strings.Builder
	if code := runDownload(append(relayerArgs(f), "-object", id, "-user-key", key, "-out", out), &stderr); code != 0 {
		t.Fatalf("download -object: exit %d, %s", code, stderr.String())
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != objectContent {
		t.Fatalf("-out holds %q, %v; want the object", b, err)
	}
}

// An object is one of download's sources: it takes exactly one of -hash
// and -object, and an -object that is not a data hash is a usage error.
func TestDownloadObjectFlagsRefused(t *testing.T) {
	f := relayfake.New(t)
	_, _, key, _ := relayedFile(t, "")
	hash := strings.Repeat("ab", 32)
	out := filepath.Join(t.TempDir(), "out")
	for name, args := range map[string][]string{
		"-hash and -object": {"-hash", hash, "-object", hash, "-out", out},
		"a bad -object":     {"-object", "0x12", "-out", out},
	} {
		var stderr strings.Builder
		if code := runDownload(append(append(relayerArgs(f), "-user-key", key), args...), &stderr); code != 2 {
			t.Errorf("download %s: exit %d, want the usage error 2", name, code)
		}
	}
}

// delete -object reads the list hot, deletes every piece, then the list,
// and says so; run again it reports the earlier delete; an object of none of
// the user's files is exit 1.
func TestDeleteAnObjectThroughTheRelayer(t *testing.T) {
	f := objectFake(t)
	f.AddHotNode(t, 7)
	_, _, key, _ := relayedFile(t, "")
	id := uploadObject(t, f, objectContent, key)
	// The fake erases a file's chunks: the list's 156 bytes are 39, each
	// full piece's 112 bytes 28, the last piece's 70 bytes 18.
	want := "client: delete: object 0x" + id + " deleted (3 pieces and its list); erasing 113 chunks from the storage nodes\n"
	if code, stdout, stderr := runVerb(remove, append(relayerArgs(f), "-object", id, "-user-key", key)...); code != 0 || stdout != want {
		t.Fatalf("delete -object: exit %d, stdout %q, stderr %q; want %q", code, stdout, stderr, want)
	}
	if code, stdout, _ := runVerb(remove, append(relayerArgs(f), "-object", id, "-user-key", key)...); code != 0 || !strings.Contains(stdout, "already deleted at 2026-09-21T") {
		t.Fatalf("delete -object again: exit %d, stdout %q; want the earlier delete", code, stdout)
	}
	if code, _, stderr := runVerb(remove, append(relayerArgs(f), "-object", strings.Repeat("ab", 32), "-user-key", key)...); code != 1 || !strings.Contains(stderr, "no object") {
		t.Fatalf("delete -object of no object: exit %d, stderr %q", code, stderr)
	}
}

// An object is one of delete's sources: it takes exactly one of -hash and
// -object, and an -object that is not a data hash is a usage error.
func TestDeleteObjectFlagsRefused(t *testing.T) {
	_, _, key, _ := relayedFile(t, "")
	hash := strings.Repeat("ab", 32)
	for name, args := range map[string][]string{
		"-hash and -object": {"-hash", hash, "-object", hash},
		"neither":           {},
		"a bad -object":     {"-object", "0x12"},
	} {
		if code, _, _ := runVerb(remove, append(args, "-user-key", key)...); code != 2 {
			t.Errorf("delete %s: exit %d, want the usage error 2", name, code)
		}
	}
}
