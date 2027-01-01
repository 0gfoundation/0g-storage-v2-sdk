package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// agreementLabel begins the line pay-for prints its agreement on; publish's
// -paid-by takes the agreement with it or without.
const agreementLabel = "agreement="

// addOwnerFlag registers pay-for's and stop-paying's -owner on fs.
func addOwnerFlag(fs *flag.FlagSet) *string {
	return fs.String("owner", "", "the id of the account that holds the file, as its publish and its public link name it")
}

// ownerNamed checks owner, -owner's value, printing the verb's usage error
// when it is no account id.
func ownerNamed(verb, owner, usageLine string, stderr io.Writer) bool {
	if id, ok := account.CanonicalID(owner); !ok || id != owner {
		fmt.Fprintf(stderr, "client %s: -owner %q: want the id of the account that holds the file\n%s\n", verb, owner, usageLine)
		return false
	}
	return true
}

// runPayFor implements:
//
//	client pay-for -hash <hex> -owner <account id> [-object] -user-key <path> [-relayer <url>]
//
// It signs, locally with the user key, that the key's account pays for the
// downloads of -owner's file with -hash, or with -object of the object with
// that id, its list and every piece it names (paid-by-design.md §4), and
// prints the agreement, which that account publishes with, by client publish
// -paid-by, within 15 minutes. Nothing changes before that. The relayer is
// asked only which account the key is of. A usage error returns 2; any other
// failure, 1.
func runPayFor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pay-for", flag.ExitOnError)
	owner := addOwnerFlag(fs)
	object := fs.Bool("object", false, "pay for the object with id -hash: its list and every piece it names")
	const usageLine = "usage: client pay-for -hash <hex> -owner <account id> [-object] -user-key <path> [-relayer <url>]"
	v, ok := parseFileVerb(fs, args, usageLine, relayclient.Options{}, stderr)
	if !ok || !ownerNamed(v.name, *owner, usageLine, stderr) {
		return 2
	}
	if v.rc == nil {
		fmt.Fprintf(stderr, "client pay-for: a relayer says which account the key is of: pass -relayer\n%s\n", usageLine)
		return 2
	}
	p, err := v.rc.PayForDownloads(context.Background(), *owner, v.hash, *object)
	if err != nil {
		return v.failed(err, stderr)
	}
	what := ""
	if *object {
		what = "object "
	}
	fmt.Fprintf(stdout, "client: pay-for: account %s pays for the downloads of %s0x%x of account %s once that account publishes it with this agreement, within 15 minutes:\n"+agreementLabel+"%s\n",
		p.Account, what, v.hash, *owner, p)
	return 0
}

// runStopPaying implements:
//
//	client stop-paying -hash <hex> -owner <account id> -user-key <path> [-relayer <url>]
//
// The key's account pays for the downloads of -owner's public file, or
// object, with -hash no more, directly or through a relayer: each reader
// pays from then on (§4). An account that was not paying changes nothing,
// which it says, and exits 0.
func runStopPaying(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("stop-paying", flag.ExitOnError)
	owner := addOwnerFlag(fs)
	const usageLine = "usage: client stop-paying -hash <hex> -owner <account id> -user-key <path> [-relayer <url>]"
	v, ok := parseFileVerb(fs, args, usageLine, relayclient.Options{}, stderr)
	if !ok || !ownerNamed(v.name, *owner, usageLine, stderr) {
		return 2
	}
	stopped, err := v.stopPaying(context.Background(), *owner)
	if err != nil {
		return v.failed(err, stderr)
	}
	said := "your account was not paying for it: nothing changed. An agreement it signed that is not used yet works until 15 minutes after it was signed"
	if stopped {
		said = "your account pays for its downloads no more: each reader pays for its own"
	}
	fmt.Fprintf(stdout, "client: stop-paying: 0x%x: %s\n", v.hash, said)
	return 0
}

// stopPaying stops v's key's account paying for owner's file by v's path.
func (v fileVerb) stopPaying(ctx context.Context, owner string) (bool, error) {
	if v.rc != nil {
		return v.rc.StopPaying(ctx, owner, v.hash)
	}
	conn, opts, err := v.layout()
	if err != nil {
		return false, err
	}
	defer conn.Close()
	return transfer.StopPaying(ctx, conn, v.user, owner, v.hash, opts)
}
