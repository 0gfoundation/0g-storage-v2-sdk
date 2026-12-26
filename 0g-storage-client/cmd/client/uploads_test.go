package main

import (
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

func uploadsRun(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runUploads(args, stdout, stderr)
}

// LU-17: uploads through a relayer prints the key's account's uploads under
// the label as a table, from -from, at most -limit of them, then where the
// page is complete through, the account's state, its erasure mark and the
// registry id; an empty page says so.
func TestUploadsVerb(t *testing.T) {
	f := relayfake.New(t)
	f.RegistryID = [16]byte{0xab}
	file, _, key, user := relayedFile(t, "abcdefgh")
	args := append(relayerArgs(f), "-user-key", key)
	if code, stdout, stderr := runVerb(upload, append(args, "-file", file, "-label", "zg-kv")...); code != 0 {
		t.Fatalf("upload: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr := runVerb(uploadsRun, append(args, "-label", "zg-kv", "-from", "0", "-limit", "4")...)
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if code != 0 || len(lines) != 3 || strings.Join(strings.Fields(lines[0]), " ") != "FILE ID START STATUS SIZE CHUNKS DATA HASH UPLOADER KEY SUBMITTED AT" ||
		!strings.HasPrefix(strings.Join(strings.Fields(lines[1]), " "), "1 0 available 8 2 ") || !strings.Contains(lines[1], " "+user+" ") ||
		lines[2] != "client: uploads: complete through 2; the account is active, erased through 0; registry id ab000000000000000000000000000000" {
		t.Fatalf("uploads: exit %d, stdout %q, stderr %q; want a table of the one upload and the page's pointer", code, stdout, stderr)
	}
	if code, stdout, _ := runVerb(uploadsRun, append(args, "-label", "zg-kv", "-from", "2")...); code != 0 || !strings.HasPrefix(stdout, "client: uploads: none from 2\n") {
		t.Errorf("uploads from 2: exit %d, stdout %q; want none", code, stdout)
	}
	if calls := f.Calls(); calls[len(calls)-1] != "uploads" {
		t.Errorf("calls %v, want the listing last", calls)
	}
}

// A closing or erasing account's page lists nothing and says why.
func TestDescribeUploadsOfAClosingAccount(t *testing.T) {
	got := describeUploads(transfer.UploadListing{CompleteThrough: 9, State: layoutv1.OwnerState_OWNER_STATE_ERASING, ErasedThrough: 5}, 0)
	if want := "client: uploads: none from 0\nclient: uploads: complete through 9; the account is erasing, erased through 5; registry id 00000000000000000000000000000000\n"; got != want {
		t.Errorf("describeUploads = %q, want %q", got, want)
	}
}

// uploads without a label, with one past the bound, or with a limit past
// 32 bits, is a usage error, 2, sending nothing.
func TestUploadsFlagsAreChecked(t *testing.T) {
	f := relayfake.New(t)
	args, _ := grantArgs(t, f)
	for _, extra := range [][]string{nil, {"-label", strings.Repeat("x", 33)}, {"-label", "zg-kv", "-limit", "4294967296"}} {
		if code, _, stderr := runVerb(uploadsRun, append(args, extra...)...); code != 2 || !strings.Contains(stderr, "usage: client uploads") {
			t.Errorf("%v: exit %d, stderr %q; want a usage error", extra, code, stderr)
		}
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Errorf("the relayer was called: %v", calls)
	}
}

// The help names uploads, and it goes through a relayer.
func TestHelpNamesUploads(t *testing.T) {
	code, _, help := runVerb(func(_ []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
		return run([]string{"-h"}, strings.NewReader(""), stdout, stderr)
	})
	for _, want := range []string{
		"client uploads     -label <text> [-from <position>] [-limit <n>] -user-key <path> [-relayer <url>]\n",
		", revoke-log-reader, uploads):\n",
	} {
		if code != 0 || !strings.Contains(help, want) {
			t.Errorf("client -h lacks %q:\n%s", want, help)
		}
	}
}
