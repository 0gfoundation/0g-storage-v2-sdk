package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
)

// runShare implements:
//
//	client share -hash <hex> [-object] [-expires <duration>] -user-key <path> [-relayer <url>]
//
// It signs a read grant for the key's account's file with -hash, or with
// -object a grant for the object with that id (its list and the pieces it
// names), locally with the user key (private-reads-design.md §6.1, §12.4),
// lasting -expires (24h by default, at most 7 days), and prints it, the
// relayer's link that carries it, and when both expire:
//
//	grant=<grant>
//	link=<relayer>/v1/files/<hex>?grant=<grant>
//	expiresAt=<RFC3339>
//
// Whoever holds the grant or the link downloads the file until then, billed
// to the account; end-links ends every link of the file sooner. Only the
// relayer's domain is asked, which the grant is signed under: nothing is
// sent. A usage error, a relayer of another domain among them, returns 2;
// any other failure, 1.
func runShare(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("share", flag.ExitOnError)
	relayer := addRelayerFlags(fs)
	hashHex := fs.String("hash", "", "data hash of the file to share (hex), as upload prints it; with -object, the object's id")
	object := fs.Bool("object", false, "share the object with id -hash: its list and every piece it names")
	expires := fs.Duration("expires", relayclient.DefaultShareExpiry, "how long the grant and its link last, at most 168h (7 days)")
	keyPath := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key of a key of the file's account, which signs the grant and pays for its downloads (or CLIENT_USER_KEY)")
	fs.Parse(args)

	const usageLine = "usage: client share -hash <hex> [-object] [-expires <duration>] -user-key <path> [-relayer <url>]"
	if *hashHex == "" {
		fmt.Fprintln(stderr, usageLine)
		return 2
	}
	hash, err := parseHash("hash", *hashHex)
	if err != nil {
		fmt.Fprintf(stderr, "client share: %v\n%s\n", err, usageLine)
		return 2
	}
	// Share reads a zero life as its default: no life is refused here.
	if *expires <= 0 {
		fmt.Fprintf(stderr, "client share: -expires must be positive, at most 168h (7 days)\n%s\n", usageLine)
		return 2
	}
	if relayer.effective() == "" {
		fmt.Fprintf(stderr, "client share: a share's link names a relayer: pass -relayer\n%s\n", usageLine)
		return 2
	}
	_, key, err := loadUserKey(*keyPath)
	if err != nil {
		fmt.Fprintf(stderr, "client share: %v\n%s\n", err, usageLine)
		return 2
	}
	rc, err := relayer.client(key)
	if err != nil {
		fmt.Fprintf(stderr, "client share: %v\n", err)
		return 2
	}

	// One-shot process: a SIGINT just kills it, so a plain background
	// context is fine.
	ctx := context.Background()
	sign := rc.Share
	if *object {
		sign = rc.ShareObject
	}
	link, err := sign(ctx, hash, *expires)
	switch {
	case otherDomain(stderr, "share", err):
		return 2
	case errors.Is(err, relayclient.ErrShareExpiry):
		fmt.Fprintf(stderr, "client share: -expires %s: %v\n%s\n", *expires, err, usageLine)
		return 2
	case err != nil:
		fmt.Fprintf(stderr, "client: share: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "grant=%s\nlink=%s\nexpiresAt=%s\n", link.Grant, link.URL, link.ExpiresAt.UTC().Format(time.RFC3339))
	return 0
}
