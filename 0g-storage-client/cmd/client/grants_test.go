package main

import (
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
)

func grantRun(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runGrant(args, stdout, stderr)
}
func revokeRun(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runRevoke(args, stdout, stderr)
}
func grantsRun(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runGrants(args, stdout, stderr)
}

// testGrantee is the account the CLI's tests grant uploads to.
const testGrantee = "0193a8f0-6c1e-7a00-8000-00000000000b"

// grantArgs are the relayer flags of f and a fresh key's file, and the
// key's address.
func grantArgs(t *testing.T, f *relayfake.Relayer) ([]string, common.Address) {
	hexKey, user := testKeyHex(t)
	return append(relayerArgs(f), "-user-key", keyFile(t, hexKey, 0o600)), common.HexToAddress(user)
}

// granted runs grant with args and the test grant's flags, failing the test
// unless it succeeds.
func granted(t *testing.T, args []string) string {
	t.Helper()
	code, stdout, stderr := runVerb(grantRun, append(args, "-grantee", testGrantee, "-label", "zg-kv", "-daily-cap", "1048576")...)
	if code != 0 {
		t.Fatalf("grant: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	return stdout
}

// GR-28: grant through a relayer: the grantee, label and cap reach the
// relayer signed by the key, and the grant is printed.
func TestGrantOverTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	args, user := grantArgs(t, f)
	if stdout := granted(t, args); !strings.Contains(stdout, testGrantee) || !strings.Contains(stdout, `label="zg-kv"`) || !strings.Contains(stdout, "1048576 bytes a UTC day") {
		t.Errorf("grant printed %q, want the grantee, the label and the cap", stdout)
	}
	got := f.UploadGrants(user)
	if len(got) != 1 || got[0].Grantee != testGrantee || string(got[0].Label) != "zg-kv" || got[0].DailyByteCap != 1048576 {
		t.Fatalf("the relayer holds %+v for the key, want zg-kv to %s capped at 1048576", got, testGrantee)
	}
}

// GR-28: revoke through a relayer ends the grant, and says so; a second
// says there was none.
func TestRevokeOverTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	args, user := grantArgs(t, f)
	granted(t, args)
	code, stdout, stderr := runVerb(revokeRun, append(args, "-grantee", testGrantee, "-label", "zg-kv")...)
	if code != 0 || !strings.Contains(stdout, "no longer upload") || len(f.UploadGrants(user)) != 0 {
		t.Fatalf("revoke: exit %d, stdout %q, stderr %q; want the grant revoked", code, stdout, stderr)
	}
	code, stdout, _ = runVerb(revokeRun, append(args, "-grantee", testGrantee, "-label", "zg-kv")...)
	if code != 0 || !strings.Contains(stdout, "had no grant") {
		t.Errorf("a second revoke: exit %d, stdout %q; want it said there was none", code, stdout)
	}
}

// GR-28: grants prints a table of the account's grants, or says it has
// none.
func TestGrantsPrintsATable(t *testing.T) {
	f := relayfake.New(t)
	args, _ := grantArgs(t, f)
	if code, stdout, _ := runVerb(grantsRun, args...); code != 0 || stdout != "client: grants: none\n" {
		t.Errorf("grants of none: exit %d, stdout %q; want none", code, stdout)
	}
	granted(t, args)
	code, stdout, stderr := runVerb(grantsRun, args...)
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if code != 0 || len(lines) != 2 || strings.Join(strings.Fields(lines[0]), " ") != "GRANTEE LABEL DAILY CAP USED TODAY GRANTED AT" ||
		!strings.HasPrefix(strings.Join(strings.Fields(lines[1]), " "), testGrantee+` "zg-kv" 1048576 0 `) {
		t.Fatalf("grants: exit %d, stdout %q, stderr %q; want a table of the one grant", code, stdout, stderr)
	}
}

// A grant or revoke without a grantee, or naming no account id, or with a
// label past the bound, is a usage error, 2, sending nothing.
func TestGrantFlagsAreChecked(t *testing.T) {
	f := relayfake.New(t)
	args, _ := grantArgs(t, f)
	for _, c := range []struct {
		verb func(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int
		args []string
	}{
		{grantRun, nil},
		{grantRun, []string{"-grantee", "ABC"}},
		{grantRun, []string{"-grantee", testGrantee, "-label", strings.Repeat("x", 33)}},
		{revokeRun, nil},
		{revokeRun, []string{"-grantee", "not-an-account"}},
	} {
		if code, _, stderr := runVerb(c.verb, append(args, c.args...)...); code != 2 || !strings.Contains(stderr, "usage: client ") {
			t.Errorf("%v: exit %d, stderr %q; want a usage error", c.args, code, stderr)
		}
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Errorf("the relayer was called: %v", calls)
	}
}

// The help names grant, revoke and grants, and they go through a relayer.
func TestHelpNamesTheGrantVerbs(t *testing.T) {
	code, _, help := runVerb(func(_ []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
		return run([]string{"-h"}, strings.NewReader(""), stdout, stderr)
	})
	for _, want := range []string{
		"client grant       -grantee <account id> [-label <text>] [-daily-cap <bytes>] -user-key <path> [-relayer <url>]\n",
		"client revoke      -grantee <account id> [-label <text>] -user-key <path> [-relayer <url>]\n",
		"client grants      -user-key <path> [-relayer <url>]\n",
		"Relayer (upload, download, delete, list, balance, share, publish, unpublish, end-links, pay-for, stop-paying, grant, revoke, grants, grant-log-reader, log-readers, revoke-log-reader, uploads):\n",
	} {
		if code != 0 || !strings.Contains(help, want) {
			t.Errorf("client -h lacks %q:\n%s", want, help)
		}
	}
}
