package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// keyVerb is what grant, revoke, grants and uploads share: the key that
// signs, whose account they act on, and the path they go by, a relayer (rc)
// or, rc nil, the layout directly.
type keyVerb struct {
	name string
	user string
	key  string
	rc   *relayclient.Client
	tf   transportFlags
}

// grantKeyUsage is the grant verbs' -user-key: only the account's owner or
// an admin manages its grants.
const grantKeyUsage = "path to a 0600 file holding the hex secp256k1 private key of a key of the account's owner or an admin (or CLIENT_USER_KEY)"

// parseKeyVerb registers the transport, relayer and -user-key flags on fs,
// the key's described by keyUsage, beside any the verb registered, parses
// args, and answers the verb; false, with a usage error printed with
// usageLine, for a bad key.
func parseKeyVerb(fs *flag.FlagSet, args []string, usageLine, keyUsage string, stderr io.Writer) (keyVerb, bool) {
	tf := addTransportFlags(fs)
	rf := addRelayerFlags(fs)
	keyPath := fs.String("user-key", "", keyUsage)
	fs.Parse(args)

	v := keyVerb{name: fs.Name(), tf: tf}
	key, parsed, err := loadUserKey(*keyPath)
	if err != nil {
		fmt.Fprintf(stderr, "client %s: %v\n%s\n", v.name, err, usageLine)
		return v, false
	}
	v.key, v.user = key, crypto.PubkeyToAddress(parsed.PublicKey).Hex()
	if v.rc, err = rf.client(parsed); err != nil {
		fmt.Fprintf(stderr, "client %s: %v\n", v.name, err)
		return v, false
	}
	return v, true
}

// grantTarget is a grant's or a revoke's -grantee, an account id, as its
// lowercase canonical form, and its -label; a usage error, printed with
// usageLine, for either malformed.
func grantTarget(name, grantee, labelText, usageLine string, stderr io.Writer) (string, []byte, bool) {
	id, ok := account.CanonicalID(grantee)
	if !ok {
		fmt.Fprintf(stderr, "client %s: -grantee %q: want an account id\n%s\n", name, grantee, usageLine)
		return "", nil, false
	}
	label, err := labelFlag(labelText)
	if err != nil {
		fmt.Fprintf(stderr, "client %s: %v\n%s\n", name, err, usageLine)
		return "", nil, false
	}
	return id, label, true
}

// layout is a transfer client over the layout, presenting the user key,
// for the direct path, and what closes both.
func (v keyVerb) layout() (*transfer.Client, func(), error) {
	opts := transportOptions(v.tf)
	opts.UserKey = v.key
	conn, err := transfer.DialLayout(*v.tf.layout, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("dial %s: %w", *v.tf.layout, err)
	}
	c, err := transfer.NewClient(conn, opts)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return c, func() { c.Close(); conn.Close() }, nil
}

// failed prints err, the verb's failure, and answers its exit code: 2 for
// a relayer of another domain, else 1, a refusal with its hint.
func (v keyVerb) failed(err error, stderr io.Writer) int {
	if otherDomain(stderr, v.name, err) {
		return 2
	}
	fmt.Fprintf(stderr, "client: %s: %v\n", v.name, err)
	fmt.Fprint(stderr, hintLine(v.name, err))
	return 1
}

// runGrant implements:
//
//	client grant -grantee <account id> [-label <text>] [-daily-cap <bytes>] -user-key <path> [-relayer <url>]
//
// It grants the -grantee account uploads labelled -label (unlabelled when
// left out) for the key's account, directly or through a relayer: the
// grantee's keys upload naming the account as the owner (upload -owner),
// and the files are the account's, on its bill and its gates, at most
// -daily-cap bytes a UTC day (0, the default: uncapped). Granted again, the
// cap is replaced. Only a key of the account's owner or an admin manages
// its grants.
func runGrant(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("grant", flag.ExitOnError)
	grantee := fs.String("grantee", "", "the account granted uploads, by its id")
	labelText := fs.String("label", "", labelUsage+", of the uploads granted (default: unlabelled ones)")
	dailyCap := fs.Uint64("daily-cap", 0, "the most bytes the grantee's uploads take a UTC day; 0 is uncapped")
	const usageLine = "usage: client grant -grantee <account id> [-label <text>] [-daily-cap <bytes>] -user-key <path> [-relayer <url>]"
	v, ok := parseKeyVerb(fs, args, usageLine, grantKeyUsage, stderr)
	if !ok {
		return 2
	}
	id, label, ok := grantTarget(v.name, *grantee, *labelText, usageLine, stderr)
	if !ok {
		return 2
	}
	ctx := context.Background()
	var g transfer.UploadGrant
	var err error
	if v.rc != nil {
		g, err = v.rc.GrantUpload(ctx, id, label, *dailyCap)
	} else {
		c, done, derr := v.layout()
		if derr != nil {
			return v.failed(derr, stderr)
		}
		defer done()
		g, err = c.GrantUpload(ctx, nil, v.user, id, label, *dailyCap)
	}
	if err != nil {
		return v.failed(err, stderr)
	}
	capped := "uncapped"
	if g.DailyByteCap > 0 {
		capped = fmt.Sprintf("at most %d bytes a UTC day", g.DailyByteCap)
	}
	fmt.Fprintf(stdout, "client: grant: %s may upload%s for this key's account, %s (granted at %s)\n",
		g.Grantee, labelled(g.Label), capped, time.Unix(g.CreatedAt, 0).UTC().Format(time.RFC3339))
	return 0
}

// runRevoke implements:
//
//	client revoke -grantee <account id> [-label <text>] -user-key <path> [-relayer <url>]
//
// It revokes the key's account's grant to -grantee for -label, directly or
// through a relayer. The files the grantee uploaded stay the account's; it
// stops new uploads only. No such grant is said so, and exits 0.
func runRevoke(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("revoke", flag.ExitOnError)
	grantee := fs.String("grantee", "", "the account whose grant to revoke, by its id")
	labelText := fs.String("label", "", labelUsage+", of the grant (default: the unlabelled one)")
	const usageLine = "usage: client revoke -grantee <account id> [-label <text>] -user-key <path> [-relayer <url>]"
	v, ok := parseKeyVerb(fs, args, usageLine, grantKeyUsage, stderr)
	if !ok {
		return 2
	}
	id, label, ok := grantTarget(v.name, *grantee, *labelText, usageLine, stderr)
	if !ok {
		return 2
	}
	ctx := context.Background()
	var revoked bool
	var err error
	if v.rc != nil {
		revoked, err = v.rc.RevokeUpload(ctx, id, label)
	} else {
		c, done, derr := v.layout()
		if derr != nil {
			return v.failed(derr, stderr)
		}
		defer done()
		revoked, err = c.RevokeUpload(ctx, nil, v.user, id, label)
	}
	if err != nil {
		return v.failed(err, stderr)
	}
	if !revoked {
		fmt.Fprintf(stdout, "client: revoke: %s had no grant%s from this key's account\n", id, labelled(label))
		return 0
	}
	fmt.Fprintf(stdout, "client: revoke: %s may no longer upload%s for this key's account; what it uploaded stays\n", id, labelled(label))
	return 0
}

// runGrants implements:
//
//	client grants -user-key <path> [-relayer <url>]
//
// It prints the upload grants of the key's account, directly or through a
// relayer, as a table: each grantee, label ("-" for unlabelled uploads),
// daily cap, the bytes admitted under it today (UTC) and when it was made.
func runGrants(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("grants", flag.ExitOnError)
	v, ok := parseKeyVerb(fs, args, "usage: client grants -user-key <path> [-relayer <url>]", grantKeyUsage, stderr)
	if !ok {
		return 2
	}
	ctx := context.Background()
	var grants []transfer.UploadGrant
	var err error
	if v.rc != nil {
		grants, err = v.rc.ListUploadGrants(ctx)
	} else {
		c, done, derr := v.layout()
		if derr != nil {
			return v.failed(derr, stderr)
		}
		defer done()
		grants, err = c.ListUploadGrants(ctx, nil, v.user)
	}
	if err != nil {
		return v.failed(err, stderr)
	}
	fmt.Fprint(stdout, describeGrants(grants))
	return 0
}

// describeGrants renders an account's grants as a table, or says there are
// none.
func describeGrants(grants []transfer.UploadGrant) string {
	if len(grants) == 0 {
		return "client: grants: none\n"
	}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "GRANTEE\tLABEL\tDAILY CAP\tUSED TODAY\tGRANTED AT")
	for _, g := range grants {
		label, capped := "-", "uncapped"
		if len(g.Label) > 0 {
			label = fmt.Sprintf("%q", g.Label)
		}
		if g.DailyByteCap > 0 {
			capped = fmt.Sprint(g.DailyByteCap)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\n", g.Grantee, label, capped, g.UsedToday, time.Unix(g.CreatedAt, 0).UTC().Format(time.RFC3339))
	}
	w.Flush()
	return b.String()
}
