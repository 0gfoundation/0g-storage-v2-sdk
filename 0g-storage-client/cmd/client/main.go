// Command client is the 0g-storage-client CLI: upload and download files
// against a running 0G Storage cluster via its layout service.
//
// Usage:
//
//	client upload      -file <path> -user-key <path> [-owner <account id>] [-label <text>] [-object] [-public [-paid-by owner]] [-manifest <path>] [-relayer <url>]
//	client download    (-hash <hex> | -object <id>) [-user-key <path>] [-grant <grant>] [-owner <account id>] [-relayer <url>] -out <path>
//	client hash        -file <path>
//	client file-status (-file <id> | -hash <hex> [-label <text>]) -user-key <path>
//	client delete      (-hash <hex> [-label <text>] [-expect-file-id <id>] | -object <id>) -user-key <path> [-relayer <url>]
//	client list        [-user-key <path>] [-limit <n>] [-before <id>] [-relayer <url>]
//	client share       -hash <hex> [-object] [-expires <duration>] -user-key <path> [-relayer <url>]
//	client publish     -hash <hex> [-object] [-paid-by owner|<agreement>] -user-key <path> [-relayer <url>]
//	client unpublish   -hash <hex> -user-key <path> [-relayer <url>]
//	client end-links   -hash <hex> -user-key <path> [-relayer <url>]
//	client pay-for     -hash <hex> -owner <account id> [-object] -user-key <path> [-relayer <url>]
//	client stop-paying -hash <hex> -owner <account id> -user-key <path> [-relayer <url>]
//	client grant       -grantee <account id> [-label <text>] [-daily-cap <bytes>] -user-key <path> [-relayer <url>]
//	client revoke      -grantee <account id> [-label <text>] -user-key <path> [-relayer <url>]
//	client grants      -user-key <path> [-relayer <url>]
//	client grant-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]
//	client log-readers -user-key <path> [-relayer <url>]
//	client revoke-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]
//	client uploads     -label <text> [-from <position>] [-limit <n>] -user-key <path> [-relayer <url>]
//	client address     -user-key <path>
//	client balance     -user-key <path> [-console <url>] [-relayer <url>]
//	client register    (-email <address> | -wallet-key <path> | -mgmt-key <path>) [-account <id>] [-principal <id>] (-user-key <path> | -wallet-as-key) [-name <name>]
//	client bind-email  -wallet-key <path> -email <address>
//	client unbind-email -wallet-key <path> -email <address>
//	client version
//
// upload chunks -file per the cluster's layout and writes each chunk to 0G
// Storage, billed to the account of the -user-key. It goes through the
// layout service's dedup/resume-aware path (SubmitUpload/CompleteUpload,
// transfer.UploadFile): an identical file already stored server-side is
// detected as a no-write "dedup" hit, an interrupted prior upload for the
// same content resumes at its existing positions, and the manifest is saved
// (on a dedup hit, the one the client computed while hashing). A successful upload
// prints the file's data hash. download reads a file by that data hash from
// hot nodes, through a relayer, each file on a ticket the key signs for, or
// an anonymous one without a key (links and public files an account pays for
// only), billed per byte to the file's account, or to the key's for a public
// file whose readers pay (-grant passes a grant share printed, -owner
// the account a public link names), checks
// it against the hash and writes it at -out; a refused one names why, and
// nothing else is tried in its place. hash prints a file's data
// hash under the network's chunk size without uploading it. file-status looks
// up one of the user key's account's files by its id and prints its
// metadata and availability, or, by a data hash, the account's file holding
// an available copy of that content. delete deletes the caller's own file with
// a data hash: it can no longer be downloaded and stops being billed, and its
// copies are erased from the storage nodes; run again, it reports how far
// that erasure has got. list prints the stored files of the user key's
// account, newest first, a page at a time, each with its visibility. share
// signs a read grant of one of them (with -object, of an object) locally
// with the user key and prints it and the relayer's link that carries it:
// whoever holds either downloads the file until it expires, a day by
// default, billed to the account; end-links ends every link of a file
// signed so far. publish makes one of the account's files (with -object, an
// object) downloadable by anyone, each reader paying for its own downloads,
// or with -paid-by the account (owner) or another one (its agreement) paying
// for them all, when it prints through a relayer the link that names the
// account as the owner; unpublish makes it private again; upload -public
// publishes what it stored. pay-for prints the key's account's agreement to
// pay for another account's file, and stop-paying ends that. A file bigger
// than one piece (4 GiB at 1 MiB chunks), or any file with -object, is
// stored as an object instead: ordinary files, its pieces, and one more,
// its piece list, whose data hash is the object id upload prints; download
// -object and delete -object read and delete it by that id, and it writes
// no manifest. grant lets another account's keys upload files, under a
// label, that the key's account owns and pays for (upload -owner names
// it), capped at a daily byte count or not; revoke ends a grant, and grants
// lists the account's. grant-log-reader makes another account the key's
// account's log reader of a label: its keys list, settle and read the
// account's uploads of the label, billed to the account (a KV node's
// account, for one); revoke-log-reader ends that, and log-readers lists the
// account's. uploads prints a page of the account's uploads under
// a label, in position order, unfinished ones included, and where the page
// is complete through. With -relayer, upload, delete, list, balance,
// publish, unpublish, end-links, grant, revoke, grants, grant-log-reader,
// log-readers, revoke-log-reader and uploads go
// through a relayer over HTTPS instead: an upload sends each byte once, and the
// relayer writes the replicas; every request that changes state is signed
// with the user key under -chain-id and -payouts.
// download always goes through one. address prints the address a user key
// controls, by which the key is registered in its account. balance prints
// the standing of the user key's account, from the layout or, with
// -relayer, the relayer: serving with what its budgets leave, or stopped, why
// and until when, and where to top up when it has no funds; while it is
// unpaid, from when its files may be erased; that no email is bound, when
// none is; then the prices. register signs in to the 0G account service
// (-account-service) by an emailed code or a wallet (-wallet-key), or takes a console management key instead (-mgmt-key or
// CLIENT_MGMT_KEY, with -account and -principal), generates a new storage
// key, saves it at -user-key, a path that must not exist yet, and registers
// it in the signed-in user's personal account, or -account, as their own
// principal, or -principal: the key a user then passes as -user-key.
// -wallet-as-key registers the wallet itself instead, with a warning. A
// refused registration removes the file; one whose outcome is unknown keeps
// it and says how to find out. bind-email signs in with a wallet
// (-wallet-key) and binds -email, by the code mailed to it, as the email of
// the wallet's user, who is then warned before unpaid data is erased.
// unbind-email removes -email from the wallet's user: an address bound with
// the wrong wallet is unbound with it, then bound with the right one.
// version prints the build's version: a release's (deploy/release.sh sets
// it), or dev.
//
// The verbs that dial the layout service reach the testnet's unless -layout
// names another. Each verb owns its own flag set, parsed after the verb
// itself (os.Args[1]); there are no global flags. An unknown or missing verb
// prints usage to stderr and exits with status 2.
//
// This is a one-shot process: it runs to completion or calls log.Fatalf on
// the first error. There is no graceful-shutdown machinery — a SIGINT simply
// kills it, same as any short-lived CLI.
package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// Version is the build's version: dev, or the release's, which
// deploy/release.sh sets with -ldflags "-X main.Version=VERSION".
var Version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run runs the verb args name, reading what the user types from stdin, and
// returns the exit code: 2 for a usage error, 0 for help.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		usage(stderr)
		return 2
	}
	switch verb := args[0]; verb {
	case "upload":
		return runUpload(args[1:], stdout, stderr)
	case "download":
		return runDownload(args[1:], stderr)
	case "hash":
		return runHash(args[1:], stderr)
	case "file-status":
		return runFileStatus(args[1:], stdout, stderr)
	case "delete":
		return runDelete(args[1:], stdout, stderr)
	case "list":
		return runList(args[1:], stdout, stderr)
	case "share":
		return runShare(args[1:], stdout, stderr)
	case "publish":
		return runPublish(args[1:], stdout, stderr)
	case "unpublish":
		return runUnpublish(args[1:], stdout, stderr)
	case "end-links":
		return runEndLinks(args[1:], stdout, stderr)
	case "pay-for":
		return runPayFor(args[1:], stdout, stderr)
	case "stop-paying":
		return runStopPaying(args[1:], stdout, stderr)
	case "grant":
		return runGrant(args[1:], stdout, stderr)
	case "revoke":
		return runRevoke(args[1:], stdout, stderr)
	case "grants":
		return runGrants(args[1:], stdout, stderr)
	case "grant-log-reader":
		return runGrantLogReader(args[1:], stdout, stderr)
	case "log-readers":
		return runLogReaders(args[1:], stdout, stderr)
	case "revoke-log-reader":
		return runRevokeLogReader(args[1:], stdout, stderr)
	case "uploads":
		return runUploads(args[1:], stdout, stderr)
	case "address":
		return runAddress(args[1:], stdout, stderr)
	case "balance":
		return runBalance(args[1:], stdout, stderr)
	case "register":
		return runRegister(args[1:], stdin, stdout, stderr)
	case "bind-email":
		return runBindEmail(args[1:], stdin, stdout, stderr)
	case "unbind-email":
		return runUnbindEmail(args[1:], stdout, stderr)
	case "version":
		return runVersion(args[1:], stdout, stderr)
	case "-h", "-help", "--help", "help":
		usage(stderr)
		return 0
	default:
		fmt.Fprintf(stderr, "client: unknown verb %q\n\n", verb)
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  client upload      -file <path> -user-key <path> [-owner <account id>] [-label <text>] [-object] [-public [-paid-by owner]] [-manifest <path>] [-relayer <url>]
  client download    (-hash <hex> | -object <id>) [-user-key <path>] [-grant <grant>] [-owner <account id>] [-relayer <url>] -out <path>
  client hash        -file <path>
  client file-status (-file <id> | -hash <hex> [-label <text>]) -user-key <path>
  client delete      (-hash <hex> [-label <text>] [-expect-file-id <id>] | -object <id>) -user-key <path> [-relayer <url>]
  client list        [-user-key <path>] [-limit <n>] [-before <id>] [-relayer <url>]
  client share       -hash <hex> [-object] [-expires <duration>] -user-key <path> [-relayer <url>]
  client publish     -hash <hex> [-object] [-paid-by owner|<agreement>] -user-key <path> [-relayer <url>]
  client unpublish   -hash <hex> -user-key <path> [-relayer <url>]
  client end-links   -hash <hex> -user-key <path> [-relayer <url>]
  client pay-for     -hash <hex> -owner <account id> [-object] -user-key <path> [-relayer <url>]
  client stop-paying -hash <hex> -owner <account id> -user-key <path> [-relayer <url>]
  client grant       -grantee <account id> [-label <text>] [-daily-cap <bytes>] -user-key <path> [-relayer <url>]
  client revoke      -grantee <account id> [-label <text>] -user-key <path> [-relayer <url>]
  client grants      -user-key <path> [-relayer <url>]
  client grant-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]
  client log-readers -user-key <path> [-relayer <url>]
  client revoke-log-reader -reader <account id> -label <text> -user-key <path> [-relayer <url>]
  client uploads     -label <text> [-from <position>] [-limit <n>] -user-key <path> [-relayer <url>]
  client address     -user-key <path>
  client balance     -user-key <path> [-console <url>] [-relayer <url>]
  client register    (-email <address> | -wallet-key <path> | -mgmt-key <path>) [-account <id>] [-principal <id>] (-user-key <path> | -wallet-as-key) [-name <name>]
  client bind-email  -wallet-key <path> -email <address>
  client unbind-email -wallet-key <path> -email <address>
  client version

Data path (upload):
  -rpc-timeout <duration>   deadline of each chunk Write/Read, plus its
                            payload's time at -min-transfer-rate
  -min-transfer-rate <B/s>  slowest link a chunk is given time for

Transport (every verb that dials the layout, secure by default):
  -layout <addr>            the layout service: host, host:port, https://host
                            or https://host:port, the port 443 when absent
                            (default: the testnet's)
  -service-address <eip55>  layout service on-chain identity the server's TLS
                            binding is verified against (default: the testnet's)
  -insecure-transport       dial the layout service and nodes over plaintext,
                            skipping verification (dev only)

Relayer (upload, download, delete, list, balance, share, publish, unpublish, end-links, pay-for, stop-paying, grant, revoke, grants, grant-log-reader, log-readers, revoke-log-reader, uploads):
  -relayer <url>            go through this relayer: https://host, or http:// for
                            a loopback host; empty is the direct path, which
                            download, share and pay-for have not (default: the
                            testnet's, while -layout is unset)
  -chain-id <id>            the chain id relayed requests are signed under
                            (default: the testnet's)
  -payouts <eip55>          the StoragePayouts relayed requests are signed
                            under (default: the testnet's)

Account (register, bind-email, unbind-email, balance):
  -account-service <url>    the 0G account service: https://host[:port], or
                            http:// for a loopback host (register, bind-email,
                            unbind-email; default: the testnet's)
  -console <url>            the 0G account console, where accounts and keys
                            are managed and accounts topped up (default: the
                            testnet's; balance: while -layout is unset)
  -chain-id <id>            the chain id a wallet sign-in names (register,
                            bind-email, unbind-email; default: the testnet's)
`)
}

// runVersion prints the build's version. An argument is a usage error: 2.
func runVersion(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "usage: client version")
		return 2
	}
	fmt.Fprintln(stdout, Version)
	return 0
}

// defaultManifestPath returns the manifest path used when -manifest is not
// given on upload: the source file's path with ".manifest.json" appended.
func defaultManifestPath(file string) string {
	return file + ".manifest.json"
}

// testnetServiceAddress is the testnet layout service's on-chain identity:
// StoragePayouts' layoutServiceSigner. Every layout dial checks the
// server's TLS cert binds to it, so an impostor at -layout is refused. It is
// the -service-address default; another deployment passes its own.
const testnetServiceAddress = "0x829827341a449f9B23356fC5627747C756C20616"

// testnetLayout is the testnet layout service's public address: a load
// balancer on port 443 that passes TLS through to the layout, so the identity
// check against -service-address is the layout's own. It is the -layout
// default; another deployment passes its own.
const testnetLayout = "galileo-storage-v2-layout.0g.ai"

// testnetAccountService is the testnet's 0G account service, where register
// signs in and registers keys: the -account-service default.
const testnetAccountService = "https://galileo-account-server.0g.ai"

// testnetConsole is the testnet's 0G account console, where accounts and
// keys are managed: the -console default.
const testnetConsole = "https://galileo-account.0g.ai"

// transportFlags holds the layout's address and the two transport knobs every
// verb that dials it shares (secure by default). They are registered on each
// verb's own FlagSet by addTransportFlags (kept DRY, mirroring layoutctl)
// rather than as globals, because each verb parses its own args after the
// verb token.
type transportFlags struct {
	layout      *string
	serviceAddr *string
	insecure    *bool
}

// addTransportFlags registers -layout, -service-address and
// -insecure-transport on fs and returns their bound pointers. -layout is the
// layout service's address as transfer.DialLayout reads it, the testnet's by
// default. -service-address is the layout service's on-chain identity
// (EIP-55 hex); the secure default verifies the layout server's TLS binding
// against it. -insecure-transport dials plaintext for BOTH the layout service
// and the storage nodes (dev only).
func addTransportFlags(fs *flag.FlagSet) transportFlags {
	return transportFlags{
		layout:      fs.String("layout", testnetLayout, "layout service address: host, host:port, https://host or https://host:port, the port 443 when absent; the default is the testnet's"),
		serviceAddr: fs.String("service-address", testnetServiceAddress, "layout service on-chain identity address (EIP-55 hex); the default is the testnet's"),
		insecure:    fs.Bool("insecure-transport", false, "dial the layout service and storage nodes over plaintext, skipping TLS identity verification (dev only)"),
	}
}

// transportOptions builds the transfer.Options carrying the transport policy.
// The SAME options drive DialLayout (which verifies the layout server against
// LayoutServiceAddress) and the node dials inside Upload/Download/UploadFile,
// so -insecure-transport flips both to plaintext together and a secure run
// verifies every hop.
func transportOptions(tf transportFlags) transfer.Options {
	return transfer.Options{
		LayoutServiceAddress: *tf.serviceAddr,
		InsecureTransport:    *tf.insecure,
	}
}

// dataPathFlags holds the data path's deadline knobs, registered on the verbs
// that move chunks (upload, download).
type dataPathFlags struct {
	rpcTimeout      *time.Duration
	minTransferRate *int64
}

// addDataPathFlags registers -rpc-timeout and -min-transfer-rate on fs. Unset,
// each stays zero, which selects its transfer default.
func addDataPathFlags(fs *flag.FlagSet) dataPathFlags {
	return dataPathFlags{
		rpcTimeout:      fs.Duration("rpc-timeout", 0, fmt.Sprintf("deadline of each chunk Write/Read before its payload's allowance (default %v)", transfer.DefaultRPCTimeout)),
		minTransferRate: fs.Int64("min-transfer-rate", 0, fmt.Sprintf("slowest link, in bytes per second, a chunk Write/Read is given time for (default %d)", transfer.DefaultMinTransferRate)),
	}
}

// apply sets the flags' values on opts.
func (d dataPathFlags) apply(opts *transfer.Options) {
	opts.RPCTimeout = *d.rpcTimeout
	opts.MinTransferRate = *d.minTransferRate
}

// resolveUserKey returns the user key for a billed upload and the address it
// controls, which names the key to the layout: the upload is billed to the
// key's account. Only the holder of an address's key can write as it, so the
// address is never given separately.
//
// -user-key is a PATH, never the key itself, and the file must not be group- or
// world-readable. A key passed inline on a command line leaks locally before any
// network call — it is in ps output for every user on the box, in shell history,
// and in any process-listing telemetry — and TLS does nothing about that. The
// key material itself never leaves this process either way: it signs locally —
// a TLS cert binding, a relayed request — and only signatures are transmitted.
//
// CLIENT_USER_KEY takes the hex directly, because an environment variable is
// not world-readable the way argv is; it is the form a CI runner or a
// container secret naturally provides.
func resolveUserKey(keyPath string) (key, user string, err error) {
	key, parsed, err := loadUserKey(keyPath)
	if err != nil {
		return "", "", err
	}
	return key, crypto.PubkeyToAddress(parsed.PublicKey).Hex(), nil
}

// loadUserKey reads the user key resolveUserKey describes, as given and parsed.
func loadUserKey(keyPath string) (key string, parsed *ecdsa.PrivateKey, err error) {
	if keyPath != "" {
		if key, err = readKeyFile("-user-key", keyPath); err != nil {
			return "", nil, err
		}
	} else {
		key = strings.TrimSpace(os.Getenv("CLIENT_USER_KEY"))
	}
	if key == "" {
		return "", nil, errors.New("a user key is required (-user-key <path> or CLIENT_USER_KEY): " +
			"register one with client register")
	}
	if parsed, err = crypto.HexToECDSA(strings.TrimPrefix(key, "0x")); err != nil {
		// Never echo the value, not even its length.
		return "", nil, errors.New("user key is not a valid hex secp256k1 private key")
	}
	return key, parsed, nil
}

// optionalUserKey is the user key loadUserKey reads, or nil when neither
// -user-key nor CLIENT_USER_KEY is set: an anonymous download.
func optionalUserKey(keyPath string) (*ecdsa.PrivateKey, error) {
	if keyPath == "" && strings.TrimSpace(os.Getenv("CLIENT_USER_KEY")) == "" {
		return nil, nil
	}
	_, key, err := loadUserKey(keyPath)
	return key, err
}

// readKeyFile reads a hex key from the 0600 file at path, given by the flag
// name, which its errors name, refusing anything a group or the world can
// read. By the time a request succeeds off a mode-0644 private key the
// leak has already happened, so this stops rather than warns. A path that
// is itself a key is refused naming the flag alone: every later error
// would echo it.
func readKeyFile(name, path string) (string, error) {
	if isInlineSecret(path) {
		return "", fmt.Errorf("%s takes the path of a 0600 file holding the key, not the key itself: "+
			"argv is world-readable, so treat this key as leaked", name)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, path, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("%s %s has mode %#o: a private key file must not be "+
			"group- or world-readable (chmod 600)", name, path, perm)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, path, err)
	}
	return strings.TrimSpace(string(b)), nil
}

// isInlineSecret says whether v is a secret rather than a path: a 64-digit
// hex private key, with or without 0x, or a management key.
func isInlineSecret(v string) bool {
	v = strings.TrimSpace(v)
	if register.IsMgmtKey(v) {
		return true
	}
	h := strings.TrimPrefix(strings.TrimPrefix(v, "0x"), "0X")
	if len(h) != 64 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}

// runUpload implements:
//
//	client upload -file <path> -user-key <path> [-owner <account id>] [-label <text>] [-object] [-public [-paid-by owner]] [-manifest <path>] [-relayer <url>]
//
// Every upload is billed to the user key's account, or to -owner's, which
// needs that account's upload grant, and goes through
// transfer.UploadFile's dedup/resume-aware path; see runUploadFile. With
// -relayer it goes through the relayer instead; see runRelayedUpload. A file
// bigger than one piece, or any file with -object, is stored as an object
// instead, directly or through the relayer; see runObjectUpload. With
// -public, what it stored is then published on the same path, as publish
// does (private-reads-design.md §12.4): a publish that fails leaves the file
// stored and private, exit 1, and the same upload run again dedups and
// publishes it. With -owner or -label the file is one file, never an object,
// under that label: objects and publishing address unlabelled files of the
// key's own account alone, so neither -object nor -public goes with them. It returns the process exit code for usage errors; later
// failures of a direct upload of a file exit through log.Fatalf, or fatal
// for a refused request, which adds what to do about an account refusal.
func runUpload(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("upload", flag.ExitOnError)
	tf := addTransportFlags(fs)
	rf := addRelayerFlags(fs)
	filePath := fs.String("file", "", "path of the file to upload")
	manifestPath := fs.String("manifest", "", "path to write the manifest (default <file>.manifest.json)")
	asked := fs.Bool("object", false, "store the file as an object, pieces named by a piece list, whatever its size; a file bigger than one piece always is one")
	userKey := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key whose account the upload is billed to (or CLIENT_USER_KEY). Never pass a key inline — argv is world-readable")
	public := fs.Bool("public", false, "once the upload is stored, make it public (as an object when it is stored as one), as client publish does")
	paidBy := fs.String("paid-by", "", "with -public, "+paidByUsage)
	owner := fs.String("owner", "", "the account id the file is for and billed to (default: the user key's own account); another account's needs its upload grant")
	labelText := fs.String("label", "", labelUsage+": a labelled file is a file of its own beside an unlabelled one of the same content")
	df := addDataPathFlags(fs)
	fs.Parse(args)

	const usageLine = "usage: client upload -file <path> -user-key <path> [-owner <account id>] [-label <text>] [-object] [-public [-paid-by owner]] [-manifest <path>] [-relayer <url>]"
	if *filePath == "" {
		fmt.Fprintln(stderr, usageLine)
		return 2
	}
	label, err := labelFlag(*labelText)
	if err != nil {
		fmt.Fprintf(stderr, "client upload: %v\n%s\n", err, usageLine)
		return 2
	}
	as := transfer.As{Owner: *owner, Label: label}
	labelled := as.Owner != "" || as.Label != nil
	if labelled && (*asked || *public) {
		fmt.Fprintln(stderr, "client upload: -owner and -label make one file of that owner's under that label: not with -object or -public\n"+usageLine)
		return 2
	}
	payer := transfer.ReadersPay
	switch {
	case *paidBy == "" && !setEmpty(fs, "paid-by"):
	case !*public:
		err = errors.New("-paid-by goes with -public")
	case *paidBy == relayauth.PaidByOwner:
		payer = transfer.OwnerPays
	default:
		err = fmt.Errorf("-paid-by %q: want %s, or leave it out for each reader to pay; another account agrees once the file is stored, for client publish", *paidBy, relayauth.PaidByOwner)
	}
	if err != nil {
		fmt.Fprintf(stderr, "client upload: %v\n%s\n", err, usageLine)
		return 2
	}
	if *asked && *manifestPath != "" {
		fmt.Fprintln(stderr, "client upload: an object writes no manifest: it is read by its id\n"+usageLine)
		return 2
	}
	// A file stored as an object writes none of the manifest asked for.
	unwritten := *manifestPath
	key, parsed, err := loadUserKey(*userKey)
	if err != nil {
		fmt.Fprintf(stderr, "client upload: %v\n", err)
		return 2
	}
	user := crypto.PubkeyToAddress(parsed.PublicKey).Hex()
	rc, err := rf.client(parsed)
	if err != nil {
		fmt.Fprintf(stderr, "client upload: %v\n", err)
		return 2
	}
	if *manifestPath == "" {
		*manifestPath = defaultManifestPath(*filePath)
	}

	f, err := os.Open(*filePath)
	if err != nil {
		log.Fatalf("client: upload: open %s: %v", *filePath, err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		log.Fatalf("client: upload: stat %s: %v", *filePath, err)
	}
	// One-shot process: a SIGINT just kills it, so a plain background context
	// is fine — there is nothing to gracefully unwind mid-upload.
	ctx := context.Background()
	if rc != nil {
		var after afterUpload
		if *public {
			after = publishAfter(func(hash []byte, object bool) (relayclient.Published, error) {
				return publishFile(ctx, rc, nil, transfer.Options{}, user, hash, object, payer)
			}, stdout, stderr)
		}
		obj, err := asObject(ctx, rc, st.Size(), *asked)
		obj = obj && !labelled
		switch {
		case otherDomain(stderr, "upload", err):
			return 2
		case err != nil:
			fmt.Fprintf(stderr, "client: upload: %v\n", err)
			fmt.Fprint(stderr, hintLine("upload", err))
			return 1
		case obj:
			return runObjectUpload(ctx, rc, f, st.Size(), unwritten, stdout, stderr, after)
		}
		return runRelayedUpload(ctx, rc, f, st.Size(), as, *manifestPath, stdout, stderr, after)
	}

	opts := transportOptions(tf)
	df.apply(&opts)
	opts.UserKey = key

	conn, err := transfer.DialLayout(*tf.layout, opts)
	if err != nil {
		log.Fatalf("client: upload: dial %s: %v", *tf.layout, err)
	}
	defer conn.Close()
	c, err := transfer.NewClient(conn, opts)
	if err != nil {
		log.Fatalf("client: upload: %v", err)
	}
	defer c.Close()
	var after afterUpload
	if *public {
		after = publishAfter(func(hash []byte, object bool) (relayclient.Published, error) {
			return publishFile(ctx, nil, conn, opts, user, hash, object, payer)
		}, stdout, stderr)
	}
	obj, err := asObject(ctx, c.Files(user), st.Size(), *asked)
	if err != nil {
		fatal("upload", err)
	}
	if obj && !labelled {
		return runObjectUpload(ctx, c.Files(user), f, st.Size(), unwritten, stdout, stderr, after)
	}
	return runUploadFile(ctx, c, user, f, st.Size(), as, *manifestPath, after)
}

// labelUsage describes a -label flag: CLI labels are text.
var labelUsage = fmt.Sprintf("the file's label, UTF-8 text of at most %d bytes", layout.MaxLabelSize)

// labelFlag is a -label flag's text as the label's bytes, nil for none; a
// label longer than layout.MaxLabelSize bytes is an error.
func labelFlag(text string) ([]byte, error) {
	if len(text) > layout.MaxLabelSize {
		return nil, fmt.Errorf("-label is at most %d bytes, not %d", layout.MaxLabelSize, len(text))
	}
	if text == "" {
		return nil, nil
	}
	return []byte(text), nil
}

// runUploadFile drives the upload path (transfer.UploadFileAs, for as) and prints
// its one-line outcome. The manifest is saved to manifestPath whenever
// UploadFile produced one, including the ErrNotAvailable case, so a manual
// retry has the file's chunking and hashes on hand. A dedup hit saves the
// manifest the client computed while hashing (see saveDedupManifest). A dedup
// hit or a successful upload is handed to after, if any, and answers its
// exit code, else 0; ErrNotAvailable answers 1 (the caller can retry later);
// any other error is fatal.
func runUploadFile(ctx context.Context, c *transfer.Client, user string, f *os.File, size int64, as transfer.As, manifestPath string, after afterUpload) int {
	fileID, m, err := c.UploadFileAs(ctx, user, f, size, as)

	var notAvail transfer.ErrNotAvailable
	if errors.As(err, &notAvail) {
		if serr := m.Save(manifestPath); serr != nil {
			log.Printf("client: upload: save manifest %s after not-yet-available: %v", manifestPath, serr)
		}
		fmt.Println(describeUploadFileOutcome(fileID, m, err))
		return 1
	}
	if err != nil {
		fatal("upload", err)
	}

	if isDedupManifest(m) {
		// Nothing was written, but -manifest must describe the file stored
		// under this content, not keep whatever was at the path.
		if serr := saveDedupManifest(m, manifestPath); serr != nil {
			log.Printf("client: upload: %v", serr)
		}
		fmt.Println(describeDedup(fileID, m))
		return afterStored(m, after, os.Stderr)
	}
	if serr := m.Save(manifestPath); serr != nil {
		log.Fatalf("client: upload: %v", serr)
	}
	fmt.Println(describeUploadFileOutcome(fileID, m, nil))
	return afterStored(m, after, os.Stderr)
}

// saveDedupManifest saves at path m, the manifest a dedup hit's client
// computed while hashing: its data hash commits to the chunk size, the size
// and the leaves, so it is the stored file's, and no lookup is needed. When
// the save fails, a valid manifest of this content already at path stays;
// anything else there is removed, since it may describe other content. The
// error says which.
func saveDedupManifest(m transfer.Manifest, path string) error {
	err := m.Save(path)
	if err == nil {
		return nil
	}
	switch kept, _, rerr := keepManifestOf(path, m.DataHash); {
	case kept:
		return fmt.Errorf("%w; kept the one at %s, which describes this content", err, path)
	case rerr != nil:
		return fmt.Errorf("%w; nor could the one at %s be removed: %v", err, path, rerr)
	}
	return fmt.Errorf("%w; none left at %s", err, path)
}

// keepManifestOf leaves at path a valid manifest of content dataHash (kept),
// and removes anything else there (removed), which may describe other
// content; err is a removal that failed.
func keepManifestOf(path, dataHash string) (kept, removed bool, err error) {
	if old, lerr := transfer.LoadManifest(path); lerr == nil && dataHash != "" && strings.EqualFold(old.DataHash, dataHash) && old.Validate() == nil {
		return true, false, nil
	}
	switch err := os.Remove(path); {
	case errors.Is(err, fs.ErrNotExist):
		return false, false, nil
	case err != nil:
		return false, false, err
	}
	return false, true, nil
}

// isDedupManifest reports whether m is a dedup hit's manifest: an upload
// that found the content already stored, and wrote nothing.
func isDedupManifest(m transfer.Manifest) bool {
	return m.Dedup
}

// describeUploadFileOutcome renders the one-line CLI summary of a
// transfer.UploadFile call: fileId plus dedup / available / not yet
// available (the last with a compact failure summary), and the data hash —
// what the account's keys download the file by.
func describeUploadFileOutcome(fileID uint64, m transfer.Manifest, err error) string {
	var notAvail transfer.ErrNotAvailable
	if errors.As(err, &notAvail) {
		return fmt.Sprintf("client: upload: fileId=%d not yet available: %d failing position(s): %s%s",
			fileID, len(notAvail.Failures), summarizeFailures(notAvail.Failures), dataHashSuffix(m))
	}
	if isDedupManifest(m) {
		return describeDedup(fileID, m)
	}
	chunks, _ := transfer.NumChunks(m.FileSize, m.ChunkSize)
	return fmt.Sprintf("client: upload: fileId=%d available: chunks=%d%s", fileID, chunks, dataHashSuffix(m))
}

// describeDedup renders a dedup hit on fileID, with the data hash of m, the
// stored file's manifest.
func describeDedup(fileID uint64, m transfer.Manifest) string {
	return fmt.Sprintf("client: upload: fileId=%d dedup (identical file already stored)%s", fileID, dataHashSuffix(m))
}

// dataHashSuffix renders m's data hash as " dataHash=<hex>".
func dataHashSuffix(m transfer.Manifest) string {
	return " dataHash=" + m.DataHash
}

// summarizeFailures renders up to 3 probe failures compactly, eliding the
// rest behind a count so the one-line CLI summary stays short even for a
// file with many failing positions.
func summarizeFailures(fails []transfer.ProbeFailureInfo) string {
	const maxShown = 3
	shown := fails
	if len(shown) > maxShown {
		shown = shown[:maxShown]
	}
	parts := make([]string, 0, len(shown)+1)
	for _, f := range shown {
		state := f.State
		switch {
		case f.Unreachable:
			state = "unreachable"
		case f.EpochBehind:
			state = "epoch-behind"
		case f.HashMismatch:
			state = "hash-mismatch"
		}
		parts = append(parts, fmt.Sprintf("pos=%d@%s:%s", f.Position, f.Endpoint, state))
	}
	if rest := len(fails) - len(shown); rest > 0 {
		parts = append(parts, fmt.Sprintf("...and %d more", rest))
	}
	return strings.Join(parts, ", ")
}

// runDownload implements: client download (-hash <hex> | -object <id>)
// [-user-key <path>] [-grant <grant>] [-owner <account id>] [-relayer <url>]
// -out <path>. Every download is a hot
// download through the relayer: the file, or the object's list and each of
// its pieces (readObject), read from hot nodes on tickets the user key signs
// for, or anonymous ones without a key (links and public files an account
// pays for only), billed per byte as relayclient's Hot says, and checked
// against its data hash. Chunks are written as they arrive, so memory stays
// bounded whatever the file size, to a file beside -out that becomes -out
// only once the whole file is written (see writeDownload). A usage error
// returns 2; a failed download exits 1, naming why, and leaves no -out file
// behind, nor changes one already there. Nothing else is tried in its
// place: there is no other path.
func runDownload(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("download", flag.ExitOnError)
	relayer := addRelayerFlags(fs)
	hashHex := fs.String("hash", "", "data hash of the file (hex), as upload and hash print it")
	objectHex := fs.String("object", "", "id of an object (hex), as upload prints it")
	outPath := fs.String("out", "", "path to write the downloaded file")
	keyPath := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key the ticket requests are signed with (or CLIENT_USER_KEY); without one the download is anonymous: links and public files an account pays for only")
	grant := fs.String("grant", "", "a read grant, as share prints it after grant=: it opens its signer's file, or object, which its signer's account pays for")
	owner := fs.String("owner", "", "the account id to read the file from, as a public link names it after ?owner=")
	fs.Parse(args)

	const usageLine = "usage: client download (-hash <hex> | -object <id>) [-user-key <path>] [-grant <grant>] [-owner <account id>] [-relayer <url>] -out <path>"
	if *outPath == "" {
		fmt.Fprintln(stderr, usageLine)
		return 2
	}
	if given := btoi(*hashHex != "") + btoi(*objectHex != ""); given != 1 {
		fmt.Fprintln(stderr, "client download: give exactly one of -hash and -object\n"+usageLine)
		return 2
	}
	// Every download goes through a relayer: there is no direct path.
	if relayer.effective() == "" {
		fmt.Fprintln(stderr, "client download: a download needs a relayer: -relayer \"\" names none\n"+usageLine)
		return 2
	}
	if *grant != "" {
		if _, err := relayauth.ParseGrant(*grant); err != nil {
			fmt.Fprintf(stderr, "client download: -grant: %v\n%s\n", err, usageLine)
			return 2
		}
	}
	key, err := optionalUserKey(*keyPath)
	if err != nil {
		fmt.Fprintf(stderr, "client download: %v\n%s\n", err, usageLine)
		return 2
	}
	rc, err := relayer.client(key)
	if err != nil {
		fmt.Fprintf(stderr, "client download: %v\n", err)
		return 2
	}
	var dataHash, objectID []byte
	for _, h := range []struct {
		flag, hex string
		out       *[]byte
	}{{"hash", *hashHex, &dataHash}, {"object", *objectHex, &objectID}} {
		if h.hex == "" {
			continue
		}
		b, err := parseHash(h.flag, h.hex)
		if err != nil {
			fmt.Fprintf(stderr, "client download: %v\n", err)
			return 2
		}
		*h.out = b
	}

	// One-shot process: a SIGINT just kills it, so a plain background context
	// is fine — there is nothing to gracefully unwind mid-download.
	ctx := context.Background()
	files := rc.HotWith(relayclient.Access{Grant: *grant, Owner: *owner})
	fetch := func(w io.Writer) error { return readFile(ctx, files, dataHash, w) }
	if objectID != nil {
		fetch = func(w io.Writer) error { return readObject(ctx, files, objectID, w) }
	}
	written, err := writeDownload(*outPath, fetch)
	switch {
	case otherDomain(stderr, "download", err):
		return 2
	case err != nil:
		fmt.Fprintf(stderr, "client: download: %v\n", err)
		fmt.Fprint(stderr, hintLine("download", err))
		return 1
	}

	fmt.Printf("client: download complete: wrote %d bytes to %s\n", written, *outPath)
	return 0
}

// writeDownload runs fetch into a temporary file beside path, renames it to
// path once fetch succeeds, and returns the bytes written. Until then path is
// untouched: a failed fetch removes the temporary file, and a killed process
// leaves it (.<name>.download-*), never a truncated file at path. The file is
// created 0600, as os.CreateTemp creates it.
func writeDownload(path string, fetch func(io.Writer) error) (written int64, err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".download-*")
	if err != nil {
		return 0, fmt.Errorf("create a file beside %s: %w", path, err)
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if err = fetch(tmp); err != nil {
		return 0, err
	}
	if written, err = tmp.Seek(0, io.SeekCurrent); err != nil {
		return 0, fmt.Errorf("%s: %w", tmp.Name(), err)
	}
	if err = tmp.Close(); err != nil {
		return 0, fmt.Errorf("close %s: %w", tmp.Name(), err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return 0, fmt.Errorf("move %s to %s: %w", tmp.Name(), path, err)
	}
	return written, nil
}

// runHash implements: client hash -file <path>. It prints the file's data
// hash under the network's chunk size, without uploading anything: the hash a
// download by hash takes. A usage error returns 2.
func runHash(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("hash", flag.ExitOnError)
	tf := addTransportFlags(fs)
	path := fs.String("file", "", "path of the file to hash")
	fs.Parse(args)
	if *path == "" {
		fmt.Fprintln(stderr, "usage: client hash -file <path>")
		return 2
	}

	opts := transportOptions(tf)
	conn, err := transfer.DialLayout(*tf.layout, opts)
	if err != nil {
		log.Fatalf("client: hash: dial %s: %v", *tf.layout, err)
	}
	defer conn.Close()
	chunkSize, err := placement.New(conn).ChunkSize(context.Background())
	if err != nil {
		log.Fatalf("client: hash: chunk size: %v", err)
	}
	f, err := os.Open(*path)
	if err != nil {
		log.Fatalf("client: hash: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		log.Fatalf("client: hash: %v", err)
	}
	res, err := datahash.Compute(f, st.Size(), chunkSize)
	if err != nil {
		log.Fatalf("client: hash: %v", err)
	}
	fmt.Println(hex.EncodeToString(res.DataHash[:]))
	return 0
}

// runAddress implements: client address -user-key <path>. It prints the
// address the key controls, never the key. A missing or unusable key is a
// usage error, 2.
func runAddress(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("address", flag.ExitOnError)
	userKey := fs.String("user-key", "", "path to a 0600 file holding a hex secp256k1 private key (or CLIENT_USER_KEY)")
	fs.Parse(args)

	_, user, err := resolveUserKey(*userKey)
	if err != nil {
		fmt.Fprintf(stderr, "client address: %v\n", err)
		return 2
	}
	fmt.Fprintln(stdout, user)
	return 0
}

// parseAddress reads the address flag name was given. A mixed-case one must
// carry its EIP-55 checksum, which is what catches a mistyped address; one in
// a single case carries none.
func parseAddress(name, s string) (common.Address, error) {
	if !common.IsHexAddress(s) {
		return common.Address{}, fmt.Errorf("-%s %q is not an address", name, s)
	}
	a := common.HexToAddress(s)
	digits := s[len(s)-2*common.AddressLength:]
	if digits != strings.ToLower(digits) && digits != strings.ToUpper(digits) && digits != a.Hex()[2:] {
		return common.Address{}, fmt.Errorf("-%s %s fails its EIP-55 checksum: is it mistyped?", name, s)
	}
	return a, nil
}

// parseHash decodes the flag -name: a data hash in hex, 0x-prefixed or
// not, as an object's id is.
func parseHash(name, h string) ([]byte, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(h, "0x"))
	if err != nil || len(b) != datahash.Size {
		return nil, fmt.Errorf("-%s must be %d hex characters (a %d-byte data hash)", name, 2*datahash.Size, datahash.Size)
	}
	return b, nil
}

// btoi is 1 for true, 0 for false: a flag given, counted.
func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// runFileStatus implements: client file-status (-file <id> | -hash <hex>
// [-label <text>]) -user-key <path>. It asks as the key, and a lookup answers
// only the key's own account's files (private-reads-design.md §4.6, §12.4):
// by id that file's metadata and status, whether PENDING or AVAILABLE; by
// hash, the content and the account's file holding an AVAILABLE copy of it
// under -label (unlabelled files when it is left out). A usage
// error returns 2; a failed lookup returns 1, a NotFound saying that only
// the account's own files are answered.
func runFileStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("file-status", flag.ExitOnError)
	tf := addTransportFlags(fs)
	keyPath := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key whose account's file to show (or CLIENT_USER_KEY)")
	fileID := fs.Uint64("file", 0, "file id returned by a prior upload")
	hashHex := fs.String("hash", "", "data hash of the file (hex), as upload and hash print it")
	labelText := fs.String("label", "", labelUsage+", to look -hash up under (default: unlabelled files)")
	fs.Parse(args)

	const usageLine = "usage: client file-status (-file <id> | -hash <hex> [-label <text>]) -user-key <path>"
	if (*fileID == 0) == (*hashHex == "") {
		fmt.Fprintln(stderr, "client file-status: give exactly one of -file and -hash\n"+usageLine)
		return 2
	}
	label, err := labelFlag(*labelText)
	if err == nil && label != nil && *fileID != 0 {
		err = errors.New("-label goes with -hash: -file names one file already")
	}
	if err != nil {
		fmt.Fprintf(stderr, "client file-status: %v\n%s\n", err, usageLine)
		return 2
	}
	var dataHash []byte
	if *hashHex != "" {
		b, err := parseHash("hash", *hashHex)
		if err != nil {
			fmt.Fprintf(stderr, "client file-status: %v\n", err)
			return 2
		}
		dataHash = b
	}
	key, _, err := loadUserKey(*keyPath)
	if err != nil {
		fmt.Fprintf(stderr, "client file-status: %v\n%s\n", err, usageLine)
		return 2
	}

	opts := transportOptions(tf)
	opts.UserKey = key
	conn, err := transfer.DialLayout(*tf.layout, opts)
	if err != nil {
		fmt.Fprintf(stderr, "client: file-status: dial %s: %v\n", *tf.layout, err)
		return 1
	}
	defer conn.Close()

	// One-shot process: a SIGINT just kills it, so a plain background context
	// is fine.
	ctx := context.Background()
	layout := layoutv1.NewLayoutServiceClient(conn)

	if dataHash != nil {
		resp, err := layout.GetFileByHash(ctx, &layoutv1.GetFileByHashRequest{DataHash: dataHash, Label: label})
		if err != nil {
			return fileStatusFailed(stderr, "hash", err)
		}
		fmt.Fprintln(stdout, describeFileCopies(dataHash, label, resp))
		return 0
	}
	resp, err := layout.GetFile(ctx, &layoutv1.GetFileRequest{FileId: *fileID})
	if err != nil {
		return fileStatusFailed(stderr, "id", err)
	}
	fmt.Fprintln(stdout, describeFileStatus(*fileID, resp))
	return 0
}

// fileStatusFailed prints a failed lookup by what (id or hash) and returns
// 1: a NotFound says the key's account holds no such file, since a lookup
// answers only the account's own; anything else, the error and its hint.
func fileStatusFailed(stderr io.Writer, what string, err error) int {
	if status.Code(err) == codes.NotFound {
		fmt.Fprintf(stderr, "client: file-status: your account holds no file with this %s "+
			"(a lookup answers only your account's files: check -user-key)\n", what)
		return 1
	}
	fmt.Fprintf(stderr, "client: file-status: %v\n", err)
	fmt.Fprint(stderr, hintLine("file-status", err))
	return 1
}

// describeFileStatus renders a GetFileResponse as the one-line CLI printout:
// user, size, status, the data hash in hex, when the upload began and when
// it finished (UTC, "-" while it is pending), the owner, and the label when
// it has one. No positions: they read nothing without a node ticket.
func describeFileStatus(fileID uint64, resp *layoutv1.GetFileResponse) string {
	availableAt := "-"
	if at := resp.GetAvailableAt(); at != 0 {
		availableAt = time.Unix(at, 0).UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("client: file-status: fileId=%d user=%s size=%d status=%s hash=%x submittedAt=%s availableAt=%s owner=%s%s",
		fileID, resp.GetUser(), resp.GetFileSize(), resp.GetStatus(), resp.GetDataHash(),
		time.Unix(resp.GetSubmittedAt(), 0).UTC().Format(time.RFC3339), availableAt, resp.GetOwner(), labelled(resp.GetLabel()))
}

// labelled is " label=<text>", quoted, for a label; "" for none.
func labelled(label []byte) string {
	if len(label) == 0 {
		return ""
	}
	return fmt.Sprintf(" label=%q", label)
}

// describeFileCopies prints a lookup by hash under label: the content once,
// the label when there is one, then the id of the account's own file holding
// an AVAILABLE copy.
func describeFileCopies(dataHash, label []byte, resp *layoutv1.GetFileByHashResponse) string {
	ids := make([]string, len(resp.GetCopies()))
	for i, c := range resp.GetCopies() {
		ids[i] = strconv.FormatUint(c.GetFileId(), 10)
	}
	return fmt.Sprintf("client: file-status: hash=%x size=%d status=%s chunks=%d%s fileIds=%s",
		dataHash, resp.GetFileSize(), layoutv1.FileStatus_FILE_STATUS_AVAILABLE,
		len(resp.GetChunkHashes())/datahash.Size, labelled(label), strings.Join(ids, ","))
}

// runDelete implements: client delete (-hash <hex> [-label <text>]
// [-expect-file-id <id>] | -object <id>) -user-key <path> [-relayer <url>].
// It deletes the caller's own file with that data hash under -label
// (unlabelled when it is left out) — the address the key controls — directly
// or through the relayer, signed as a Delete over the label; with
// -expect-file-id only if it is that file. It prints the outcome, or, run again, how far the
// file's erasure from the storage nodes has got. With -object it deletes the
// caller's object instead, every piece then its list (runObjectDelete),
// through the relayer, whose hot reader reads the list: -object with no
// relayer is a usage error. A usage error returns 2, a relayer of another
// signing domain than -chain-id and -payouts among them; no file with that
// hash, or any other failure, returns 1.
func runDelete(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("delete", flag.ExitOnError)
	tf := addTransportFlags(fs)
	rf := addRelayerFlags(fs)
	hashHex := fs.String("hash", "", "data hash of your file (hex), as upload and hash print it")
	objectHex := fs.String("object", "", "id of your object (hex), as upload prints it")
	userKey := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key whose account holds the file (or CLIENT_USER_KEY)")
	labelText := fs.String("label", "", labelUsage+", of the file to delete (default: the unlabelled one)")
	expected := fs.Uint64("expect-file-id", 0, "delete the file only if it is the one of this id, as upload printed it")
	fs.Parse(args)

	const usageLine = "usage: client delete (-hash <hex> [-label <text>] [-expect-file-id <id>] | -object <id>) -user-key <path> [-relayer <url>]"
	if (*hashHex == "") == (*objectHex == "") {
		fmt.Fprintln(stderr, "client delete: give exactly one of -hash and -object\n"+usageLine)
		return 2
	}
	label, err := labelFlag(*labelText)
	if err == nil && *objectHex != "" && (label != nil || *expected != 0) {
		err = errors.New("-label and -expect-file-id go with -hash: an object's files are unlabelled")
	}
	if err != nil {
		fmt.Fprintf(stderr, "client delete: %v\n%s\n", err, usageLine)
		return 2
	}
	name, h := "hash", *hashHex
	if *objectHex != "" {
		name, h = "object", *objectHex
	}
	dataHash, err := parseHash(name, h)
	if err != nil {
		fmt.Fprintf(stderr, "client delete: %v\n", err)
		return 2
	}
	if *objectHex != "" && rf.effective() == "" {
		fmt.Fprintln(stderr, "client delete: -object reads the object's list, which needs a relayer (-relayer <url>; the testnet's is the default)\n"+usageLine)
		return 2
	}
	key, parsed, err := loadUserKey(*userKey)
	if err != nil {
		fmt.Fprintf(stderr, "client delete: %v\n", err)
		return 2
	}
	rc, err := rf.client(parsed)
	if err != nil {
		fmt.Fprintf(stderr, "client delete: %v\n", err)
		return 2
	}

	// One-shot process: a SIGINT just kills it, so a plain background context
	// is fine.
	ctx := context.Background()
	user := crypto.PubkeyToAddress(parsed.PublicKey).Hex()
	var d transfer.Deletion
	switch {
	case rc != nil && *objectHex != "":
		return runObjectDelete(ctx, rc, rc.Hot(), dataHash, stdout, stderr)
	case rc != nil:
		d, err = rc.DeleteFile(ctx, label, dataHash, *expected)
	default:
		opts := transportOptions(tf)
		opts.UserKey = key
		conn, derr := transfer.DialLayout(*tf.layout, opts)
		if derr != nil {
			fmt.Fprintf(stderr, "client: delete: dial %s: %v\n", *tf.layout, derr)
			return 1
		}
		defer conn.Close()
		d, err = transfer.DeleteFile(ctx, conn, user, dataHash, label, *expected, opts)
	}
	if otherDomain(stderr, "delete", err) {
		return 2
	}
	if errors.Is(err, transfer.ErrNoSuchFile) {
		fmt.Fprintf(stderr, "client: delete: 0x%x: no file with this hash%s\n", dataHash, noSuchFile(label, *expected))
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "client: delete: %v\n", err)
		fmt.Fprint(stderr, hintLine("delete", err))
		return 1
	}
	fmt.Fprintln(stdout, describeDeletion(dataHash, d))
	return 0
}

// noSuchFile is what a delete that found no file looked for besides the
// hash: its label, and the id expected.
func noSuchFile(label []byte, expected uint64) string {
	what := labelled(label)
	if expected != 0 {
		what += fmt.Sprintf(" and id %d", expected)
	}
	return what
}

// describeDeletion renders a delete's outcome: the file deleted now or
// earlier, and its erasure from the storage nodes.
func describeDeletion(dataHash []byte, d transfer.Deletion) string {
	what := fmt.Sprintf("deleted (file %d)", d.FileID)
	if !d.DeletedNow {
		what = fmt.Sprintf("already deleted at %s (file %d)", d.DeletedAt.Format(time.RFC3339), d.FileID)
	}
	return fmt.Sprintf("client: delete: 0x%x %s; %s", dataHash, what, erasure(d.Erasing))
}

// erasure renders how far the erasure of a delete's chunks from the storage
// nodes has got.
func erasure(erasing uint64) string {
	switch erasing {
	case 0:
		return "erased from every node"
	case 1:
		return "erasing 1 chunk from the storage nodes"
	}
	return fmt.Sprintf("erasing %d chunks from the storage nodes", erasing)
}
