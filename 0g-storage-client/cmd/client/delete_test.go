package main

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// deleteLayout answers every DeleteFile with resp, or err when set, and
// records the requests.
type deleteLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu   sync.Mutex
	reqs []*layoutv1.DeleteFileRequest
	resp *layoutv1.DeleteFileResponse
	err  error
}

func (l *deleteLayout) DeleteFile(_ context.Context, req *layoutv1.DeleteFileRequest) (*layoutv1.DeleteFileResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reqs = append(l.reqs, req)
	return l.resp, l.err
}

// serveFakeLayout serves srv, a fake layout, plaintext and returns its
// address, which a verb reaches with -insecure-transport.
func serveFakeLayout(t *testing.T, srv layoutv1.LayoutServiceServer) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	return lis.Addr().String()
}

// runDeleteAgainst runs the delete verb for hash against l, as the owner of
// a fresh key, and returns its exit code, its output, and the key's address.
func runDeleteAgainst(t *testing.T, l *deleteLayout, hash string) (code int, stdout, stderr, user string) {
	t.Helper()
	key, user := testKeyHex(t)
	var out, errOut strings.Builder
	code = runDelete([]string{"-layout", serveFakeLayout(t, l), "-insecure-transport",
		"-hash", hash, "-user-key", keyFile(t, key, 0o600)}, &out, &errOut)
	return code, out.String(), errOut.String(), user
}

// The verb deletes the caller's own file, naming the key's address and the
// hash, and prints what the layout answered.
func TestDeleteDeletesTheCallersFile(t *testing.T) {
	hash := strings.Repeat("5b", 32)
	l := &deleteLayout{resp: &layoutv1.DeleteFileResponse{FileId: 4109, DeletedAt: 1_793_354_400, DeletedNow: true, Erasing: 3}}
	code, stdout, stderr, user := runDeleteAgainst(t, l, hash)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	if want := "client: delete: 0x" + hash + " deleted (file 4109); erasing 3 chunks from the storage nodes\n"; stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
	if len(l.reqs) != 1 || l.reqs[0].GetUser() != user || hex.EncodeToString(l.reqs[0].GetDataHash()) != hash {
		t.Fatalf("requests = %v, want one naming %s and the hash", l.reqs, user)
	}
}

// No file with the hash is exit 1, saying so.
func TestDeleteOfNoSuchFileExitsOne(t *testing.T) {
	l := &deleteLayout{err: status.Error(codes.NotFound, "no file with this hash")}
	code, stdout, stderr, _ := runDeleteAgainst(t, l, strings.Repeat("ab", 32))
	if code != 1 || stdout != "" || !strings.Contains(stderr, "no file with this hash") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1 and no file with this hash", code, stdout, stderr)
	}
}

// delete -object reads the object's list through the relayer's hot reader,
// so with no relayer, -relayer "" or a -layout of its own and no -relayer,
// it is the usage error 2, before any of the object's files is deleted; delete -hash still
// goes direct.
func TestDeleteObjectNeedsARelayer(t *testing.T) {
	l := &deleteLayout{resp: &layoutv1.DeleteFileResponse{FileId: 7, DeletedNow: true}}
	addr := serveFakeLayout(t, l)
	key, _ := testKeyHex(t)
	path := keyFile(t, key, 0o600)
	id := strings.Repeat("ab", 32)
	for name, args := range map[string][]string{
		"-relayer \"\"":        {"-relayer", "", "-layout", addr, "-insecure-transport"},
		"a -layout of its own": {"-layout", addr, "-insecure-transport"},
	} {
		var stdout, stderr strings.Builder
		code := runDelete(append(args, "-object", id, "-user-key", path), &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "-object reads the object's list, which needs a relayer") {
			t.Errorf("%s: exit %d, stderr %q; want the usage error 2 naming the relayer", name, code, stderr.String())
		}
	}
	if len(l.reqs) != 0 {
		t.Fatalf("the layout saw %d deletes, want none", len(l.reqs))
	}
	var stdout, stderr strings.Builder
	if code := runDelete([]string{"-layout", addr, "-insecure-transport", "-hash", id, "-user-key", path}, &stdout, &stderr); code != 0 || len(l.reqs) != 1 {
		t.Fatalf("delete -hash direct: exit %d, stderr %q, %d deletes; want it deleted directly", code, stderr.String(), len(l.reqs))
	}
}

// A delete needs a well-formed hash and a key, refused before any dial.
func TestDeleteUsageErrors(t *testing.T) {
	t.Setenv("CLIENT_USER_KEY", "")
	for name, args := range map[string][]string{
		"no hash":    {},
		"short hash": {"-hash", "abcd"},
		"no key":     {"-hash", strings.Repeat("ab", 32)},
	} {
		var stdout, stderr strings.Builder
		if code := runDelete(append([]string{"-layout", "127.0.0.1:1", "-insecure-transport"}, args...), &stdout, &stderr); code != 2 {
			t.Errorf("%s: exit %d, stderr %q; want the usage error 2", name, code, stderr.String())
		}
	}
}

// delete's -user-key is a key of the account holding the file, whichever of
// its keys uploaded it (the layout deletes the account's file), not the key
// of the address that uploaded it.
func TestDeleteHelpNamesTheAccount(t *testing.T) {
	if os.Getenv("ZG_DELETE_HELP") == "1" {
		// The child: -h prints delete's flags and exits 0.
		os.Exit(runDelete([]string{"-h"}, os.Stdout, os.Stderr))
	}
	child := exec.Command(os.Args[0], "-test.run=^TestDeleteHelpNamesTheAccount$")
	child.Env = append(os.Environ(), "ZG_DELETE_HELP=1")
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	if help := string(out); !strings.Contains(help, "whose account holds the file") || strings.Contains(help, "uploaded the file") {
		t.Errorf("client delete -h: %q; want -user-key the key whose account holds the file", help)
	}
}

// LB-31: delete -label -expect-file-id names the label, its UTF-8 bytes, and
// the file id expected: to the layout directly, and to the relayer, which
// deletes the labelled file it uploaded. -label with -object, whose pieces
// are unlabelled, is the usage error 2.
func TestDeleteFlagsLabelExpect(t *testing.T) {
	hash := strings.Repeat("5b", 32)
	l := &deleteLayout{resp: &layoutv1.DeleteFileResponse{FileId: 42, DeletedNow: true}}
	key, _ := testKeyHex(t)
	var out, errOut strings.Builder
	code := runDelete([]string{"-layout", serveFakeLayout(t, l), "-insecure-transport", "-hash", hash, "-user-key", keyFile(t, key, 0o600),
		"-label", "zg-kv", "-expect-file-id", "42"}, &out, &errOut)
	if code != 0 || len(l.reqs) != 1 || string(l.reqs[0].GetLabel()) != "zg-kv" || l.reqs[0].GetExpectedFileId() != 42 {
		t.Fatalf("direct: exit %d, stderr %q, requests %v; want one labelled zg-kv expecting file 42", code, errOut.String(), l.reqs)
	}

	f := relayfake.New(t)
	file, manifest, path, _ := relayedFile(t, "delete me, labelled")
	if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", path, "-label", "zg-kv")...); code != 0 {
		t.Fatalf("labelled upload: exit %d, %s", code, stderr)
	}
	m, err := transfer.LoadManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	args := append(relayerArgs(f), "-hash", m.DataHash, "-user-key", path, "-label", "zg-kv")
	if code, _, _ := runVerb(remove, append(args, "-expect-file-id", "2")...); code != 1 || f.Upload(1).Deleted {
		t.Fatalf("relayed, expecting file 2: exit %d, deleted %v; want 1 and the file kept", code, f.Upload(1).Deleted)
	}
	if code, stdout, stderr := runVerb(remove, append(args, "-expect-file-id", "1")...); code != 0 || !f.Upload(1).Deleted || !strings.Contains(stdout, "deleted (file 1)") {
		t.Fatalf("relayed, expecting file 1: exit %d, stdout %q, stderr %q; want it deleted", code, stdout, stderr)
	}
	if code, _, stderr := runVerb(remove, append(relayerArgs(f), "-object", m.DataHash, "-user-key", path, "-label", "zg-kv")...); code != 2 {
		t.Fatalf("-object with -label: exit %d, stderr %q; want the usage error 2", code, stderr)
	}
}
