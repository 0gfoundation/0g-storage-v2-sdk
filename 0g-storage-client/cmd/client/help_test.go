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
