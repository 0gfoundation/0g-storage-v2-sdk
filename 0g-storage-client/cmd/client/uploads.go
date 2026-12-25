package main

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// runUploads implements:
//
//	client uploads -label <text> [-from <position>] [-limit <n>] -user-key <path> [-relayer <url>]
//
// It prints one page of the key's account's uploads under -label, in
// first-position order from position -from (0 by default), unfinished ones
// included, at most -limit of them (0, the default: the layout's page),
// directly or through a relayer, as a table: each file id, first position,
// status, size, chunks, data hash, uploader account and key, and when the
// layout admitted it. A last line says where the page is complete through,
// the next page's -from, the account's state, how far its latest erasure
// reached and the registry id.
func runUploads(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("uploads", flag.ExitOnError)
	labelText := fs.String("label", "", labelUsage+", of the uploads listed")
	from := fs.Uint64("from", 0, "the first position listed")
	limit := fs.Uint("limit", 0, "the most uploads listed; 0 is the layout's page")
	const usageLine = "usage: client uploads -label <text> [-from <position>] [-limit <n>] -user-key <path> [-relayer <url>]"
	v, ok := parseKeyVerb(fs, args, usageLine,
		"path to a 0600 file holding the hex secp256k1 private key of a key of the account (or CLIENT_USER_KEY)", stderr)
	if !ok {
		return 2
	}
	label, err := labelFlag(*labelText)
	if err == nil && len(label) == 0 {
		err = fmt.Errorf("-label is required: a listing names a label")
	}
	if err == nil && *limit > 1<<32-1 {
		err = fmt.Errorf("-limit is at most %d", uint32(1<<32-1))
	}
	if err != nil {
		fmt.Fprintf(stderr, "client %s: %v\n%s\n", v.name, err, usageLine)
		return 2
	}
	ctx := context.Background()
	var l transfer.UploadListing
	if v.rc != nil {
		l, err = v.rc.ListUploads(ctx, label, *from, uint32(*limit))
	} else {
		c, done, derr := v.layout()
		if derr != nil {
			return v.failed(derr, stderr)
		}
		defer done()
		l, err = c.ListUploads(ctx, nil, v.user, "", label, *from, uint32(*limit))
	}
	if err != nil {
		return v.failed(err, stderr)
	}
	fmt.Fprint(stdout, describeUploads(l, *from))
	return 0
}

// describeUploads renders a page of uploads listed from position from as a
// table, or says it holds none, then the page's pointer, the account's
// state and erasure mark, and the registry id.
func describeUploads(l transfer.UploadListing, from uint64) string {
	var b strings.Builder
	if len(l.Uploads) == 0 {
		fmt.Fprintf(&b, "client: uploads: none from %d\n", from)
	} else {
		w := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "FILE ID\tSTART\tSTATUS\tSIZE\tCHUNKS\tDATA HASH\tUPLOADER\tKEY\tSUBMITTED AT")
		for _, u := range l.Uploads {
			status := relaywire.UploadPending
			if u.Available {
				status = relaywire.UploadAvailable
			}
			fmt.Fprintf(w, "%d\t%d\t%s\t%d\t%d\t%s\t%s\t%s\t%s\n", u.FileID, u.StartPos, status, u.FileSize, len(u.ChunkHashes),
				hex.EncodeToString(u.DataHash[:]), u.UploaderAccount, u.UploaderKey.Hex(), time.Unix(u.SubmittedAt, 0).UTC().Format(time.RFC3339))
		}
		w.Flush()
	}
	state, _ := relaywire.OwnerStateName(l.State)
	fmt.Fprintf(&b, "client: uploads: complete through %d; the account is %s, erased through %d; registry id %s\n",
		l.CompleteThrough, state, l.ErasedThrough, hex.EncodeToString(l.RegistryID[:]))
	return b.String()
}
