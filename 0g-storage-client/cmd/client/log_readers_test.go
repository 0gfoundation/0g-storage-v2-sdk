package main

import (
	"context"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

func grantLogReaderRun(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runGrantLogReader(args, stdout, stderr)
}
func revokeLogReaderRun(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runRevokeLogReader(args, stdout, stderr)
}
func logReadersRun(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runLogReaders(args, stdout, stderr)
}

// LG-20: grant-log-reader, log-readers and revoke-log-reader through a
// relayer: the reader and label reach it signed by the key, the grant is
// printed, the table lists it, and the revoke ends it, a second saying there
// was none.
func TestLogReaderVerbsOverTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	args, user := grantArgs(t, f)
	if code, stdout, _ := runVerb(logReadersRun, args...); code != 0 || stdout != "client: log-readers: none\n" {
		t.Errorf("log-readers of none: exit %d, stdout %q; want none", code, stdout)
	}
	code, stdout, stderr := runVerb(grantLogReaderRun, append(args, "-reader", testGrantee, "-label", "zg-kv")...)
	if code != 0 || !strings.Contains(stdout, testGrantee) || !strings.Contains(stdout, `label="zg-kv"`) {
		t.Fatalf("grant-log-reader: exit %d, stdout %q, stderr %q; want the reader and the label", code, stdout, stderr)
	}
	if got := f.LogReaders(user); len(got) != 1 || got[0].Reader != testGrantee || string(got[0].Label) != "zg-kv" {
		t.Fatalf("the relayer holds %+v for the key, want zg-kv to %s", got, testGrantee)
	}
	code, stdout, stderr = runVerb(logReadersRun, args...)
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if code != 0 || len(lines) != 2 || strings.Join(strings.Fields(lines[0]), " ") != "READER LABEL GRANTED AT" ||
		!strings.HasPrefix(strings.Join(strings.Fields(lines[1]), " "), testGrantee+` "zg-kv" `) {
		t.Fatalf("log-readers: exit %d, stdout %q, stderr %q; want a table of the one grant", code, stdout, stderr)
	}
	code, stdout, stderr = runVerb(revokeLogReaderRun, append(args, "-reader", testGrantee, "-label", "zg-kv")...)
	if code != 0 || !strings.Contains(stdout, "no longer reads") || len(f.LogReaders(user)) != 0 {
		t.Fatalf("revoke-log-reader: exit %d, stdout %q, stderr %q; want the grant revoked", code, stdout, stderr)
	}
	if code, stdout, _ = runVerb(revokeLogReaderRun, append(args, "-reader", testGrantee, "-label", "zg-kv")...); code != 0 || !strings.Contains(stdout, "was not") {
		t.Errorf("a second revoke: exit %d, stdout %q; want it said there was none", code, stdout)
	}
}

// logReaderLayout answers the log-reader RPCs as one account's grants, and
// records the users the requests named.
type logReaderLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu      sync.Mutex
	users   []string
	readers []*layoutv1.LogReader
}

func (l *logReaderLayout) GrantLogReader(_ context.Context, req *layoutv1.GrantLogReaderRequest) (*layoutv1.GrantLogReaderResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.users = append(l.users, req.GetUser())
	l.readers = append(l.readers, &layoutv1.LogReader{Reader: req.GetReader(), Label: req.GetLabel(), CreatedAt: 1_793_354_400})
	return &layoutv1.GrantLogReaderResponse{CreatedAt: 1_793_354_400}, nil
}

func (l *logReaderLayout) ListLogReaders(_ context.Context, req *layoutv1.ListLogReadersRequest) (*layoutv1.ListLogReadersResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.users = append(l.users, req.GetUser())
	return &layoutv1.ListLogReadersResponse{Readers: l.readers}, nil
}

func (l *logReaderLayout) RevokeLogReader(_ context.Context, req *layoutv1.RevokeLogReaderRequest) (*layoutv1.RevokeLogReaderResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.users = append(l.users, req.GetUser())
	if len(l.readers) == 0 {
		return nil, status.Error(codes.PermissionDenied, "log readers are managed by the account's owner or admins")
	}
	l.readers = nil
	return &layoutv1.RevokeLogReaderResponse{Revoked: true}, nil
}

// LG-20: the three verbs go to the layout directly without a relayer, each
// as the key's user; a refusal is the verb's failure, exit 1.
func TestLogReaderVerbsDirect(t *testing.T) {
	l := &logReaderLayout{}
	hexKey, user := testKeyHex(t)
	args := []string{"-layout", serveFakeLayout(t, l), "-insecure-transport", "-relayer", "", "-user-key", keyFile(t, hexKey, 0o600)}
	if code, stdout, stderr := runVerb(grantLogReaderRun, append(args, "-reader", testGrantee, "-label", "zg-kv")...); code != 0 || !strings.Contains(stdout, testGrantee) {
		t.Fatalf("grant-log-reader: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, stdout, stderr := runVerb(logReadersRun, args...); code != 0 || !strings.Contains(stdout, testGrantee+`  "zg-kv"`) {
		t.Fatalf("log-readers: exit %d, stdout %q, stderr %q; want the grant", code, stdout, stderr)
	}
	if code, stdout, stderr := runVerb(revokeLogReaderRun, append(args, "-reader", testGrantee, "-label", "zg-kv")...); code != 0 || !strings.Contains(stdout, "no longer reads") {
		t.Fatalf("revoke-log-reader: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, _, stderr := runVerb(revokeLogReaderRun, append(args, "-reader", testGrantee, "-label", "zg-kv")...); code != 1 || !strings.Contains(stderr, "owner or admins") {
		t.Fatalf("a refused revoke: exit %d, stderr %q; want 1 with the layout's message", code, stderr)
	}
	for i, u := range l.users {
		if u != user {
			t.Errorf("request %d named user %q, want the key's %s", i, u, user)
		}
	}
}

// LG-20: a grant or revoke without a reader, naming no account id, without
// a label or with one past the bound, is a usage error, 2, sending nothing.
func TestLogReaderFlagsAreChecked(t *testing.T) {
	f := relayfake.New(t)
	args, _ := grantArgs(t, f)
	for _, c := range []struct {
		verb func(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int
		args []string
	}{
		{grantLogReaderRun, []string{"-label", "zg-kv"}},
		{grantLogReaderRun, []string{"-reader", "ABC", "-label", "zg-kv"}},
		{grantLogReaderRun, []string{"-reader", testGrantee}},
		{grantLogReaderRun, []string{"-reader", testGrantee, "-label", strings.Repeat("x", 33)}},
		{revokeLogReaderRun, []string{"-label", "zg-kv"}},
		{revokeLogReaderRun, []string{"-reader", testGrantee}},
	} {
		if code, _, stderr := runVerb(c.verb, append(args, c.args...)...); code != 2 || !strings.Contains(stderr, "usage: client ") {
			t.Errorf("%v: exit %d, stderr %q; want a usage error", c.args, code, stderr)
		}
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Errorf("the relayer was called: %v", calls)
	}
}

// LG-20: the help names the three verbs, and they go through a relayer.
func TestHelpNamesTheLogReaderVerbs(t *testing.T) {
	code, _, help := runVerb(func(_ []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
		return run([]string{"-h"}, strings.NewReader(""), stdout, stderr)
	})
	for _, want := range []string{
		"client grant-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]\n",
		"client log-readers -user-key <path> [-relayer <url>]\n",
		"client revoke-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]\n",
		"grant, revoke, grants, grant-log-reader, log-readers, revoke-log-reader, uploads):\n",
	} {
		if code != 0 || !strings.Contains(help, want) {
			t.Errorf("client -h lacks %q:\n%s", want, help)
		}
	}
}
