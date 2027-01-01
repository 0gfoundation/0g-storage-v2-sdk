package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// paidByUsage describes the -paid-by flag of upload -public, and of publish
// but for another account's agreement.
const paidByUsage = "who pays for the file's downloads: owner, the file's account; without it each reader pays, and an unsigned download or a plain link is refused"

// setEmpty reports whether name was given on fs's command line with nothing
// in it, as a script's unset variable leaves it: never the choice that
// leaving the flag out is.
func setEmpty(fs *flag.FlagSet, name string) bool {
	empty := false
	fs.Visit(func(f *flag.Flag) { empty = empty || f.Name == name && f.Value.String() == "" })
	return empty
}

// fileVerb is what publish, unpublish, end-links, pay-for and stop-paying
// share: the file they name, the key that signs, and the path they go by, a
// relayer (rc) or, rc nil, the layout directly.
type fileVerb struct {
	name string
	hash []byte
	user string
	key  string
	rc   *relayclient.Client
	tf   transportFlags
}

// parseFileVerb registers the transport, relayer, -hash and -user-key flags
// on fs, beside any the verb registered, parses args, and answers the verb;
// false, with a usage error printed with usageLine, for a missing or
// malformed flag. opts are the relayer client's.
func parseFileVerb(fs *flag.FlagSet, args []string, usageLine string, opts relayclient.Options, stderr io.Writer) (fileVerb, bool) {
	tf := addTransportFlags(fs)
	rf := addRelayerFlags(fs)
	hashHex := fs.String("hash", "", "data hash of the file (hex), as upload and hash print it; for an object, its id")
	keyPath := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key of a key of the file's account, or for pay-for and stop-paying of the account that pays (or CLIENT_USER_KEY)")
	fs.Parse(args)

	v := fileVerb{name: fs.Name(), tf: tf}
	if *hashHex == "" {
		fmt.Fprintln(stderr, usageLine)
		return v, false
	}
	var err error
	if v.hash, err = parseHash("hash", *hashHex); err != nil {
		fmt.Fprintf(stderr, "client %s: %v\n%s\n", v.name, err, usageLine)
		return v, false
	}
	key, parsed, err := loadUserKey(*keyPath)
	if err != nil {
		fmt.Fprintf(stderr, "client %s: %v\n%s\n", v.name, err, usageLine)
		return v, false
	}
	v.key, v.user = key, crypto.PubkeyToAddress(parsed.PublicKey).Hex()
	if v.rc, err = rf.clientWith(parsed, opts); err != nil {
		fmt.Fprintf(stderr, "client %s: %v\n", v.name, err)
		return v, false
	}
	return v, true
}

// layout dials the layout for the direct path, presenting the user key.
func (v fileVerb) layout() (*grpc.ClientConn, transfer.Options, error) {
	opts := transportOptions(v.tf)
	opts.UserKey = v.key
	conn, err := transfer.DialLayout(*v.tf.layout, opts)
	if err != nil {
		return nil, opts, fmt.Errorf("dial %s: %w", *v.tf.layout, err)
	}
	return conn, opts, nil
}

// failed prints err, the verb's failure, and answers its exit code: 2 for a
// relayer of another domain, else 1, no such file said so, a refusal with
// its hint.
func (v fileVerb) failed(err error, stderr io.Writer) int {
	switch {
	case otherDomain(stderr, v.name, err):
		return 2
	case errors.Is(err, transfer.ErrNoSuchFile):
		fmt.Fprintf(stderr, "client: %s: 0x%x: no file of this key's account with this hash\n", v.name, v.hash)
	default:
		fmt.Fprintf(stderr, "client: %s: %v\n", v.name, err)
		fmt.Fprint(stderr, hintLine(v.name, err))
	}
	return 1
}

// runPublish implements:
//
//	client publish -hash <hex> [-object] [-paid-by owner|<agreement>] -user-key <path> [-relayer <url>]
//
// It makes the key's account's file with -hash public, or with -object the
// object with that id, its list and every piece it names, directly or
// through a relayer (private-reads-design.md §5.2, §6.3): anyone downloads
// it, paid for by the account with -paid-by owner, by another account with
// the agreement that account's pay-for printed, else by each reader
// (paid-by-design.md §1). When an account pays, it prints through a relayer
// the file's link too, which names its account as the owner; the direct path
// names no relayer, so it prints none. When readers pay, a plain link is
// refused, so it prints how one downloads the file.
func runPublish(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("publish", flag.ExitOnError)
	object := fs.Bool("object", false, "publish the object with id -hash: its list and every piece it names")
	paidBy := fs.String("paid-by", "", paidByUsage+"; or another account's agreement, as its client pay-for printed it, for that account to pay")
	const usageLine = "usage: client publish -hash <hex> [-object] [-paid-by owner|<agreement>] -user-key <path> [-relayer <url>]"
	v, ok := parseFileVerb(fs, args, usageLine, relayclient.Options{}, stderr)
	if !ok {
		return 2
	}
	agreement, whole := strings.CutPrefix(*paidBy, agreementLabel) // pay-for's line, copied whole
	payer, err := relayauth.ParsePayer(agreement)
	if err != nil || setEmpty(fs, "paid-by") || whole && payer.SignedAt == 0 {
		fmt.Fprintf(stderr, "client publish: -paid-by %q: want %s, or an agreement as client pay-for printed it; leave it out for each reader to pay\n%s\n",
			*paidBy, relayauth.PaidByOwner, usageLine)
		return 2
	}
	p, err := v.publish(context.Background(), *object, payer)
	if err != nil {
		return v.failed(err, stderr)
	}
	fmt.Fprint(stdout, describePublished(v.hash, p))
	return 0
}

// publish makes v's file public, as an object with object, paid for by
// payer, by v's path.
func (v fileVerb) publish(ctx context.Context, object bool, payer transfer.Payer) (relayclient.Published, error) {
	if v.rc != nil {
		return publishFile(ctx, v.rc, nil, transfer.Options{}, v.user, v.hash, object, payer)
	}
	conn, opts, err := v.layout()
	if err != nil {
		return relayclient.Published{}, err
	}
	defer conn.Close()
	return publishFile(ctx, nil, conn, opts, v.user, v.hash, object, payer)
}

// publishFile makes user's file with hash public, as an object with
// object, paid for by payer, through rc, or with rc nil directly over conn
// with opts.
func publishFile(ctx context.Context, rc *relayclient.Client, conn grpc.ClientConnInterface, opts transfer.Options, user string, hash []byte, object bool, payer transfer.Payer) (relayclient.Published, error) {
	switch {
	case rc != nil && object:
		return rc.PublishObject(ctx, hash, payer)
	case rc != nil:
		return rc.SetPublic(ctx, hash, true, payer)
	}
	vis, err := transfer.SetFileVisibility(ctx, conn, user, hash, true, object, payer, opts)
	return relayclient.Published{Visibility: vis}, err
}

// runUnpublish implements:
//
//	client unpublish -hash <hex> -user-key <path> [-relayer <url>]
//
// It makes the key's account's file with -hash private again, directly or
// through a relayer, published as a file or an object (§5.2): tickets
// already issued serve until they expire, but no new reader gets one.
func runUnpublish(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("unpublish", flag.ExitOnError)
	v, ok := parseFileVerb(fs, args, "usage: client unpublish -hash <hex> -user-key <path> [-relayer <url>]", relayclient.Options{}, stderr)
	if !ok {
		return 2
	}
	vis, err := v.unpublish(context.Background())
	if err != nil {
		return v.failed(err, stderr)
	}
	fmt.Fprintf(stdout, "client: unpublish: 0x%x is private (file %d)\n", v.hash, vis.FileID)
	return 0
}

// unpublish makes v's file private by v's path.
func (v fileVerb) unpublish(ctx context.Context) (transfer.Visibility, error) {
	if v.rc != nil {
		p, err := v.rc.SetPublic(ctx, v.hash, false)
		return p.Visibility, err
	}
	conn, opts, err := v.layout()
	if err != nil {
		return transfer.Visibility{}, err
	}
	defer conn.Close()
	return transfer.SetFileVisibility(ctx, conn, v.user, v.hash, false, false, transfer.ReadersPay, opts)
}

// runEndLinks implements:
//
//	client end-links -hash <hex> -user-key <path> [-relayer <url>]
//
// It ends every link, every read grant, signed so far for the key's
// account's file with -hash, directly or through a relayer (§6.4), and
// prints the cutoff: grants signed at or before it read nothing more.
// Tickets already issued serve until they expire. Through a relayer the
// cutoff is this clock's signedAt, so a deployment clock ahead of this one
// is warned of on stderr: grants signed in that gap still open the file.
func runEndLinks(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("end-links", flag.ExitOnError)
	warn := relayclient.Options{Warn: func(msg string) { fmt.Fprintf(stderr, "client: end-links: warning: %s\n", msg) }}
	v, ok := parseFileVerb(fs, args, "usage: client end-links -hash <hex> -user-key <path> [-relayer <url>]", warn, stderr)
	if !ok {
		return 2
	}
	g, err := v.endLinks(context.Background())
	if err != nil {
		return v.failed(err, stderr)
	}
	fmt.Fprintf(stdout, "client: end-links: 0x%x: links signed at or before %s no longer open it (file %d)\n", v.hash, g.Cutoff.UTC().Format(time.RFC3339), g.FileID)
	return 0
}

// endLinks ends v's file's links by v's path.
func (v fileVerb) endLinks(ctx context.Context) (transfer.GrantsEnded, error) {
	if v.rc != nil {
		return v.rc.EndLinks(ctx, v.hash)
	}
	conn, opts, err := v.layout()
	if err != nil {
		return transfer.GrantsEnded{}, err
	}
	defer conn.Close()
	return transfer.EndReadGrants(ctx, conn, v.user, v.hash, opts)
}

// describePublished renders a publish's outcome and who pays for its
// downloads, then its link on a line of its own when it has one, or, when
// readers pay, how one downloads it.
func describePublished(hash []byte, p relayclient.Published) string {
	as, what, pays := "", "-hash", "the account pays for its downloads"
	if p.Object {
		as, what = " as an object", "-object"
	}
	switch p.PaidBy {
	case "":
		pays = "each reader pays for its own downloads"
	case p.AccountID:
	default:
		pays = "account " + p.PaidBy + " pays for its downloads"
	}
	s := fmt.Sprintf("client: publish: 0x%x is public%s (file %d, account %s): %s\n", hash, as, p.FileID, p.AccountID, pays)
	if p.PaidBy == "" {
		s += fmt.Sprintf("client: publish: a reader runs client download %s %x -owner %s -user-key <its key>\n", what, hash, p.AccountID)
	}
	if p.Link != "" {
		s += "link=" + p.Link + "\n"
	}
	return s
}

// afterUpload publishes what an upload stored, the file's data hash or,
// object true, the object's id, and answers the exit code; nil without
// -public. It runs on a completed upload and on a dedup, never on one not
// yet available.
type afterUpload func(hash []byte, object bool) int

// publishAfter is the afterUpload of upload -public by publish, printing
// the publish's outcome to stdout. A publish that fails exits 1 saying the
// file is stored and private: the same upload run again dedups and
// publishes it (private-reads-design.md §5.1).
func publishAfter(publish func(hash []byte, object bool) (relayclient.Published, error), stdout, stderr io.Writer) afterUpload {
	return func(hash []byte, object bool) int {
		p, err := publish(hash, object)
		if err != nil {
			fmt.Fprintf(stderr, "client: upload: 0x%x is stored and private: publish: %v\n", hash, err)
			fmt.Fprint(stderr, hintLine("upload", err))
			fmt.Fprintln(stderr, "client: upload: run the same upload with -public again, or client publish, to publish it")
			return 1
		}
		fmt.Fprint(stdout, describePublished(hash, p))
		return 0
	}
}
