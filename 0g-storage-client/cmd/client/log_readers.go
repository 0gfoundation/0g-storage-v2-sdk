package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// logReaderTarget is a log-reader grant's or revoke's -reader, an account
// id, as its lowercase canonical form, and its -label, which it needs; a
// usage error, printed with usageLine, for either missing or malformed.
func logReaderTarget(name, reader, labelText, usageLine string, stderr io.Writer) (string, []byte, bool) {
	id, ok := account.CanonicalID(reader)
	if !ok {
		fmt.Fprintf(stderr, "client %s: -reader %q: want an account id\n%s\n", name, reader, usageLine)
		return "", nil, false
	}
	label, err := labelFlag(labelText)
	if err == nil && label == nil {
		err = fmt.Errorf("-label is needed: a log reader reads one label")
	}
	if err != nil {
		fmt.Fprintf(stderr, "client %s: %v\n%s\n", name, err, usageLine)
		return "", nil, false
	}
	return id, label, true
}

// runGrantLogReader implements:
//
//	client grant-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]
//
// It makes the -reader account the key's account's log reader of -label,
// directly or through a relayer: the reader's keys, each with storage.read,
// may list and settle the account's uploads of the label and read them
// through hot nodes, the reads billed to the account (a KV node's account,
// for one). Only a key of the account's owner or an admin manages its log
// readers.
func runGrantLogReader(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("grant-log-reader", flag.ExitOnError)
	reader := fs.String("reader", "", "the account made a log reader, by its id")
	labelText := fs.String("label", "", labelUsage+", of the uploads it reads")
	const usageLine = "usage: client grant-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]"
	v, ok := parseKeyVerb(fs, args, usageLine, grantKeyUsage, stderr)
	if !ok {
		return 2
	}
	id, label, ok := logReaderTarget(v.name, *reader, *labelText, usageLine, stderr)
	if !ok {
		return 2
	}
	ctx := context.Background()
	var g transfer.LogReaderGrant
	var err error
	if v.rc != nil {
		g, err = v.rc.GrantLogReader(ctx, id, label)
	} else {
		c, done, derr := v.layout()
		if derr != nil {
			return v.failed(derr, stderr)
		}
		defer done()
		g, err = c.GrantLogReader(ctx, nil, v.user, id, label)
	}
	if err != nil {
		return v.failed(err, stderr)
	}
	fmt.Fprintf(stdout, "client: grant-log-reader: %s may list, settle and read this key's account's uploads%s, billed to it (granted at %s)\n",
		g.Reader, labelled(g.Label), time.Unix(g.CreatedAt, 0).UTC().Format(time.RFC3339))
	return 0
}

// runRevokeLogReader implements:
//
//	client revoke-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]
//
// It revokes the key's account's log-reader grant to -reader for -label,
// directly or through a relayer: once it commits, the reader's keys list,
// settle and read none of the account's uploads of the label. No such grant
// is said so, and exits 0.
func runRevokeLogReader(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("revoke-log-reader", flag.ExitOnError)
	reader := fs.String("reader", "", "the log reader to revoke, by its account id")
	labelText := fs.String("label", "", labelUsage+", of the grant")
	const usageLine = "usage: client revoke-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]"
	v, ok := parseKeyVerb(fs, args, usageLine, grantKeyUsage, stderr)
	if !ok {
		return 2
	}
	id, label, ok := logReaderTarget(v.name, *reader, *labelText, usageLine, stderr)
	if !ok {
		return 2
	}
	ctx := context.Background()
	var revoked bool
	var err error
	if v.rc != nil {
		revoked, err = v.rc.RevokeLogReader(ctx, id, label)
	} else {
		c, done, derr := v.layout()
		if derr != nil {
			return v.failed(derr, stderr)
		}
		defer done()
		revoked, err = c.RevokeLogReader(ctx, nil, v.user, id, label)
	}
	if err != nil {
		return v.failed(err, stderr)
	}
	if !revoked {
		fmt.Fprintf(stdout, "client: revoke-log-reader: %s was not this key's account's log reader%s\n", id, labelled(label))
		return 0
	}
	fmt.Fprintf(stdout, "client: revoke-log-reader: %s no longer reads this key's account's uploads%s\n", id, labelled(label))
	return 0
}

// runLogReaders implements:
//
//	client log-readers -user-key <path> [-relayer <url>]
//
// It prints the log readers of the key's account, directly or through a
// relayer, as a table: each reader, label and when it was made.
func runLogReaders(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("log-readers", flag.ExitOnError)
	v, ok := parseKeyVerb(fs, args, "usage: client log-readers -user-key <path> [-relayer <url>]", grantKeyUsage, stderr)
	if !ok {
		return 2
	}
	ctx := context.Background()
	var grants []transfer.LogReaderGrant
	var err error
	if v.rc != nil {
		grants, err = v.rc.ListLogReaders(ctx)
	} else {
		c, done, derr := v.layout()
		if derr != nil {
			return v.failed(derr, stderr)
		}
		defer done()
		grants, err = c.ListLogReaders(ctx, nil, v.user)
	}
	if err != nil {
		return v.failed(err, stderr)
	}
	fmt.Fprint(stdout, describeLogReaders(grants))
	return 0
}

// describeLogReaders renders an account's log readers as a table, or says
// there are none.
func describeLogReaders(grants []transfer.LogReaderGrant) string {
	if len(grants) == 0 {
		return "client: log-readers: none\n"
	}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "READER\tLABEL\tGRANTED AT")
	for _, g := range grants {
		fmt.Fprintf(w, "%s\t%q\t%s\n", g.Reader, g.Label, time.Unix(g.CreatedAt, 0).UTC().Format(time.RFC3339))
	}
	w.Flush()
	return b.String()
}
