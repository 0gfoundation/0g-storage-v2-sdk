package main

import (
	"cmp"
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// maxListLimit is the largest page of an account's files the layout
// answers (ListFilesRequest).
const maxListLimit = 1000

// runList implements:
//
//	client list [-user-key <path>] [-limit <n>] [-before <id>] [-relayer <url>]
//
// It prints the stored files of the user key's account, whichever of the
// account's keys uploaded them, newest first, one per line with its
// visibility (private, public or object)
// (storage-accounts-design.md §7). -limit caps the page (1 to 1000; unset,
// the layout's 100) and -before, the next page's value a listing printed,
// lists only the files below that id. A page with more after it ends with
// that -before. Pending uploads and deleted files are not listed. The
// listing shows an account, so the key proves itself: the layout's
// ListFiles over a connection bound to it, or the relayer with -relayer,
// signed with it. A usage error returns 2; a failed listing, 1.
func runList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	tf := addTransportFlags(fs)
	rf := addRelayerFlags(fs)
	keyPath := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key whose account's files to list (or CLIENT_USER_KEY)")
	limit := fs.Uint("limit", 0, "the most files to list, 1 to 1000 (default: the layout's, 100)")
	before := fs.Uint64("before", 0, "list only the files below this id, as a page printed it for the next")
	fs.Parse(args)

	const usageLine = "usage: client list [-user-key <path>] [-limit <n>] [-before <id>] [-relayer <url>]"
	key, parsed, err := loadUserKey(*keyPath)
	if err != nil {
		fmt.Fprintf(stderr, "client list: %v\n%s\n", err, usageLine)
		return 2
	}
	if *limit > maxListLimit {
		fmt.Fprintf(stderr, "client list: -limit is at most %d\n%s\n", maxListLimit, usageLine)
		return 2
	}
	rc, err := rf.client(parsed)
	if err != nil {
		fmt.Fprintf(stderr, "client list: %v\n", err)
		return 2
	}

	// One-shot process: a SIGINT just kills it, so a plain background context
	// is fine.
	ctx := context.Background()
	var l transfer.Listing
	if rc != nil {
		l, err = rc.ListFiles(ctx, uint32(*limit), *before)
	} else {
		opts := transportOptions(tf)
		opts.UserKey = key
		conn, derr := transfer.DialLayout(*tf.layout, opts)
		if derr != nil {
			fmt.Fprintf(stderr, "client: list: dial %s: %v\n", *tf.layout, derr)
			return 1
		}
		defer conn.Close()
		l, err = transfer.ListFiles(ctx, conn, crypto.PubkeyToAddress(parsed.PublicKey).Hex(), uint32(*limit), *before, opts)
	}
	if otherDomain(stderr, "list", err) {
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "client: list: %v\n", err)
		fmt.Fprint(stderr, hintLine("list", err))
		return 1
	}
	fmt.Fprint(stdout, describeListing(l))
	return 0
}

// describeListing renders a page of an account's files, one line each with
// its visibility, and the -before of the next page when more follow.
func describeListing(l transfer.Listing) string {
	if len(l.Files) == 0 {
		return "client: list: no files\n"
	}
	var out string
	for _, f := range l.Files {
		out += fmt.Sprintf("client: list: fileId=%d dataHash=%s size=%d availableAt=%s visibility=%s\n",
			f.FileID, hex.EncodeToString(f.DataHash), f.FileSize, f.AvailableAt.UTC().Format(time.RFC3339), visibilityOf(f))
	}
	if l.Next != 0 {
		out += fmt.Sprintf("client: list: more: -before %d\n", l.Next)
	}
	return out
}

// visibilityOf is a listed file's visibility (private-reads-design.md
// §5.1): "object" when published as an object's list, which opens its
// pieces too, "public" when published alone, each with who pays for its
// downloads, an account's id or "readers"; else "private".
func visibilityOf(f transfer.ListedFile) string {
	if !f.Public {
		return "private"
	}
	v := "public"
	if f.Object {
		v = "object"
	}
	return v + " paidBy=" + cmp.Or(f.PaidBy, "readers")
}
