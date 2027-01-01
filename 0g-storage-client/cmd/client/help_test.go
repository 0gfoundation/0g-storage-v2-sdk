package main

import (
	"bytes"
	"strings"
	"testing"
)

// Asking the client itself for help prints the usage and succeeds: it is the
// first thing a new user types.
func TestHelpPrintsTheUsageAndSucceeds(t *testing.T) {
	for _, arg := range []string{"-h", "-help", "--help", "help"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{arg}, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Errorf("run(%q) = %d, want 0", arg, code)
		}
		if got := stderr.String(); !strings.HasPrefix(got, "Usage:") {
			t.Errorf("run(%q) printed %q, want the usage", arg, got)
		}
	}
}

// An unknown verb, or none, is a usage error: the usage, and exit 2.
func TestAnUnknownOrMissingVerbIsAUsageError(t *testing.T) {
	for _, args := range [][]string{{"nope"}, {}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, strings.NewReader(""), &stdout, &stderr); code != 2 {
			t.Errorf("run(%q) = %d, want 2", args, code)
		}
		if got := stderr.String(); !strings.Contains(got, "Usage:") {
			t.Errorf("run(%q) printed %q, want the usage", args, got)
		}
	}
}

// balance reads the account's standing on the direct path too: its usage
// line names -console, which the Account block describes, and
// -account-service and -chain-id are marked register's, bind-email's and
// unbind-email's alone.
func TestHelpShowsBalanceOnTheAccountModel(t *testing.T) {
	var stdout, stderr bytes.Buffer
	run([]string{"-h"}, strings.NewReader(""), &stdout, &stderr)
	help := stderr.String()
	for _, want := range []string{
		"client balance     -user-key <path> [-console <url>] [-relayer <url>]\n",
		"client bind-email  -wallet-key <path> -email <address>\n",
		"testnet's; balance: while -layout is unset)\n",
		"  -chain-id <id>            the chain id a wallet sign-in names (register,\n",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("client -h lacks %q:\n%s", want, help)
		}
	}
}

// download's help names one way to download, through a relayer, the key
// optional, and no flag of the paths it no longer has.
func TestHelpNamesOneDownload(t *testing.T) {
	var stdout, stderr bytes.Buffer
	run([]string{"-h"}, strings.NewReader(""), &stdout, &stderr)
	help := stderr.String()
	if !strings.Contains(help, "client download    (-hash <hex> | -object <id>) [-user-key <path>] [-grant <grant>] [-owner <account id>] [-relayer <url>] -out <path>\n") {
		t.Errorf("client -h lacks download's one usage line:\n%s", help)
	}
	for _, gone := range []string{"-hot", "-unreachable-cooldown", "-manifest <path> |", "Reads (download)", "Data path (upload, download)"} {
		if strings.Contains(help, gone) {
			t.Errorf("client -h still names %q:\n%s", gone, help)
		}
	}
}

// share is a verb: client share runs it, and the help names its usage line
// and that it goes through a relayer.
func TestHelpNamesShare(t *testing.T) {
	var stdout, stderr bytes.Buffer
	run([]string{"-h"}, strings.NewReader(""), &stdout, &stderr)
	help := stderr.String()
	for _, want := range []string{
		"client share       -hash <hex> [-object] [-expires <duration>] -user-key <path> [-relayer <url>]\n",
		"Relayer (upload, download, delete, list, balance, share, publish, unpublish, end-links, pay-for, stop-paying, grant, revoke, grants, grant-log-reader, log-readers, revoke-log-reader, uploads):\n",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("client -h lacks %q:\n%s", want, help)
		}
	}
	stderr.Reset()
	if code := run([]string{"share"}, strings.NewReader(""), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage: client share") {
		t.Fatalf("client share: exit %d, stderr %q; want share's usage error", code, stderr.String())
	}
}

// publish, unpublish, end-links, pay-for and stop-paying are verbs: client
// <verb> runs each, and the help names their usage lines.
func TestHelpNamesTheVisibilityVerbs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	run([]string{"-h"}, strings.NewReader(""), &stdout, &stderr)
	help := stderr.String()
	for _, want := range []string{
		"client publish     -hash <hex> [-object] [-paid-by owner|<agreement>] -user-key <path> [-relayer <url>]\n",
		"client unpublish   -hash <hex> -user-key <path> [-relayer <url>]\n",
		"client end-links   -hash <hex> -user-key <path> [-relayer <url>]\n",
		"client pay-for     -hash <hex> -owner <account id> [-object] -user-key <path> [-relayer <url>]\n",
		"client stop-paying -hash <hex> -owner <account id> -user-key <path> [-relayer <url>]\n",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("client -h lacks %q:\n%s", want, help)
		}
	}
	for _, verb := range []string{"publish", "unpublish", "end-links", "pay-for", "stop-paying"} {
		stderr.Reset()
		if code := run([]string{verb}, strings.NewReader(""), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage: client "+verb) {
			t.Errorf("client %s: exit %d, stderr %q; want its usage error", verb, code, stderr.String())
		}
	}
}

// LB-31: the help names upload's -owner and -label, delete's -label and
// -expect-file-id, and file-status's -label.
func TestHelpNamesTheLabelFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	run([]string{"-h"}, strings.NewReader(""), &stdout, &stderr)
	help := stderr.String()
	for _, want := range []string{
		"client upload      -file <path> -user-key <path> [-owner <account id>] [-label <text>] [-object] [-public [-paid-by owner]] [-manifest <path>] [-relayer <url>]\n",
		"client file-status (-file <id> | -hash <hex> [-label <text>]) -user-key <path>\n",
		"client delete      (-hash <hex> [-label <text>] [-expect-file-id <id>] | -object <id>) -user-key <path> [-relayer <url>]\n",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("client -h lacks %q:\n%s", want, help)
		}
	}
}
