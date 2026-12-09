// Command client is the 0g-storage-client CLI: upload and download files
// against a running 0G Storage cluster via its layout service.
//
// Usage:
//
//	client upload      -file <path> -user-key <path> [-object] [-manifest <path>] [-relayer <url>]
//	client download    (-hash <hex> [-relayer <url>] | -manifest <path> | -object <id> [-relayer <url>]) -out <path>
//	client download    -hot -user-key <path> (-hash <hex> | -object <id>) [-relayer <url>] -out <path>
//	client hash        -file <path>
//	client file-status (-file <id> | -hash <hex>)
//	client delete      (-hash <hex> | -object <id>) -user-key <path> [-relayer <url>]
//	client list        [-user-key <path>] [-limit <n>] [-before <id>] [-relayer <url>]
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
// (on a dedup hit, the stored file's, from the layout). A successful upload
// prints the file's data hash. download fetches a file by that data hash from any AVAILABLE
// copy, or by a manifest previously produced by upload, checking every chunk
// against its leaf hash, and reassembles it at -out. hash prints a file's data
// hash under the network's chunk size without uploading it. file-status looks
// up a file previously submitted via upload by its id and prints its
// metadata and availability, or, by a data hash, the files holding an
// available copy of that content. delete deletes the caller's own file with
// a data hash: it can no longer be downloaded and stops being billed, and its
// copies are erased from the storage nodes; run again, it reports how far
// that erasure has got. list prints the stored files of the user key's
// account, newest first, a page at a time. A file bigger than one piece (4 GiB at 1 MiB chunks), or
// any file with -object, is stored as an object instead: ordinary files, its
// pieces, and one more, its piece list, whose data hash is the object id
// upload prints; download -object and delete -object read and delete it by
// that id, and it writes no manifest. With -relayer, upload, download -hash,
// download -object, delete, list and balance go through a relayer over HTTPS
// instead: an upload sends each byte once, and the relayer writes the
// replicas; every request that changes state is signed with the user key
// under -chain-id and -payouts. download -hot reads from hot nodes through
// the relayer, fast, each file on a ticket the user key signs for, billed per
// byte to the key's account; a refused one names why and the free path, and
// nothing else is tried in its place. address prints the address a user key
// controls, by which the key is registered in its account. balance prints
// the standing of the user key's account, from the layout or, with
// -relayer, the relayer: serving
// with what its budgets leave, or stopped, why and until when, and where to
// top up when it has no funds; on the direct path it adds the layout's
// prices. register signs in to the
// 0G account service (-account-service) by an emailed code or a wallet
// (-wallet-key), or takes a console management key instead (-mgmt-key or
// CLIENT_MGMT_KEY, with -account and -principal), generates a new storage
// key, saves it at -user-key, a path that must not exist yet, and registers
// it in the signed-in user's personal account, or -account, as their own
// principal, or -principal: the key a user then passes as -user-key.
// -wallet-as-key registers the wallet itself instead, with a warning. A
// refused registration removes the file; one whose outcome is unknown keeps
// it and says how to find out. bind-email signs in with a wallet
// (-wallet-key) and binds -email, by the code mailed to it, as the email of
// the wallet's user, which a wallet sign-up needs before its data is
// admitted. unbind-email removes -email from the wallet's user: an address
// bound with the wrong wallet is unbound with it, then bound with the right
// one.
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
	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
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
		return runFileStatus(args[1:], stderr)
	case "delete":
		return runDelete(args[1:], stdout, stderr)
	case "list":
		return runList(args[1:], stdout, stderr)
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
  client upload      -file <path> -user-key <path> [-object] [-manifest <path>] [-relayer <url>]
  client download    (-hash <hex> [-relayer <url>] | -manifest <path> | -object <id> [-relayer <url>]) -out <path>
  client download    -hot -user-key <path> (-hash <hex> | -object <id>) [-relayer <url>] -out <path>
  client hash        -file <path>
  client file-status (-file <id> | -hash <hex>)
  client delete      (-hash <hex> | -object <id>) -user-key <path> [-relayer <url>]
  client list        [-user-key <path>] [-limit <n>] [-before <id>] [-relayer <url>]
  client address     -user-key <path>
  client balance     -user-key <path> [-console <url>] [-relayer <url>]
  client register    (-email <address> | -wallet-key <path> | -mgmt-key <path>) [-account <id>] [-principal <id>] (-user-key <path> | -wallet-as-key) [-name <name>]
  client bind-email  -wallet-key <path> -email <address>
  client unbind-email -wallet-key <path> -email <address>
  client version

Data path (upload, download):
  -rpc-timeout <duration>   deadline of each chunk Write/Read, plus its
                            payload's time at -min-transfer-rate
  -min-transfer-rate <B/s>  slowest link a chunk is given time for

Reads (download):
  -unreachable-cooldown <duration>
                            how long a node a chunk read could not reach is
                            asked after the other replicas (negative: never)
  -hot                      pay hot nodes to serve it fast, through the
                            relayer, billed per byte to -user-key's account

Transport (every verb that dials the layout, secure by default):
  -layout <addr>            the layout service: host, host:port, https://host
                            or https://host:port, the port 443 when absent
                            (default: the testnet's)
  -service-address <eip55>  layout service on-chain identity the server's TLS
                            binding is verified against (default: the testnet's)
  -insecure-transport       dial the layout service and nodes over plaintext,
                            skipping verification (dev only)

Relayer (upload, download -hash, download -object, delete, list, balance):
  -relayer <url>            go through this relayer: https://host, or http:// for
                            a loopback host; empty is the direct path
                            (default: the testnet's, while -layout is unset)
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

// readFlags holds the knob of the reads of a file's chunks, registered on the
// verb that makes them (download).
type readFlags struct {
	unreachableCooldown *time.Duration
}

// addReadFlags registers -unreachable-cooldown on fs. Unset, it stays zero,
// which selects its transfer default.
func addReadFlags(fs *flag.FlagSet) readFlags {
	return readFlags{
		unreachableCooldown: fs.Duration("unreachable-cooldown", 0, fmt.Sprintf("how long a node a chunk read could not reach is asked after the other replicas, unless it answers one first; negative: never (default %v)", transfer.DefaultUnreachableCooldown)),
	}
}

// apply sets the flag's value on opts.
func (r readFlags) apply(opts *transfer.Options) {
	opts.UnreachableCooldown = *r.unreachableCooldown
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
//	client upload -file <path> -user-key <path> [-object] [-manifest <path>] [-relayer <url>]
//
// Every upload is billed to the user key's account and goes through
// transfer.UploadFile's dedup/resume-aware path; see runUploadFile. With
// -relayer it goes through the relayer instead; see runRelayedUpload. A file
// bigger than one piece, or any file with -object, is stored as an object
// instead, directly or through the relayer; see runObjectUpload. It returns
// the process exit code for usage errors; later failures of a direct upload
// of a file exit through log.Fatalf, or fatal for a refused request, which
// adds what to do about an account refusal.
func runUpload(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("upload", flag.ExitOnError)
	tf := addTransportFlags(fs)
	rf := addRelayerFlags(fs)
	filePath := fs.String("file", "", "path of the file to upload")
	manifestPath := fs.String("manifest", "", "path to write the manifest (default <file>.manifest.json)")
	asked := fs.Bool("object", false, "store the file as an object, pieces named by a piece list, whatever its size; a file bigger than one piece always is one")
	userKey := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key whose account the upload is billed to (or CLIENT_USER_KEY). Never pass a key inline — argv is world-readable")
	df := addDataPathFlags(fs)
	fs.Parse(args)

	const usageLine = "usage: client upload -file <path> -user-key <path> [-object] [-manifest <path>] [-relayer <url>]"
	if *filePath == "" {
		fmt.Fprintln(stderr, usageLine)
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
		obj, err := asObject(ctx, rc, st.Size(), *asked)
		switch {
		case otherDomain(stderr, "upload", err):
			return 2
		case err != nil:
			fmt.Fprintf(stderr, "client: upload: %v\n", err)
			fmt.Fprint(stderr, hintLine("upload", err))
			return 1
		case obj:
			return runObjectUpload(ctx, rc, f, st.Size(), unwritten, stdout, stderr)
		}
		return runRelayedUpload(ctx, rc, f, st.Size(), *manifestPath, stdout, stderr)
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
	obj, err := asObject(ctx, c.Files(user), st.Size(), *asked)
	if err != nil {
		fatal("upload", err)
	}
	if obj {
		return runObjectUpload(ctx, c.Files(user), f, st.Size(), unwritten, stdout, stderr)
	}
	runUploadFile(ctx, c, conn, user, f, st.Size(), *manifestPath, opts)
	return 0
}

// runUploadFile drives the upload path (transfer.UploadFile) and prints
// its one-line outcome. The manifest is saved to manifestPath whenever
// UploadFile produced one, including the ErrNotAvailable case, so a manual
// retry has the written positions on hand. A dedup hit, where UploadFile
// returns a Manifest holding only the data hash, saves the stored file's
// manifest from the layout instead (see saveDedupManifest). A dedup hit or a
// successful upload exits 0; ErrNotAvailable exits 1 (the caller can retry
// later); any other error is fatal.
func runUploadFile(ctx context.Context, c *transfer.Client, conn grpc.ClientConnInterface, user string, f *os.File, size int64, manifestPath string, opts transfer.Options) {
	fileID, m, err := c.UploadFile(ctx, user, f, size)

	var notAvail transfer.ErrNotAvailable
	if errors.As(err, &notAvail) {
		if serr := m.Save(manifestPath); serr != nil {
			log.Printf("client: upload: save manifest %s after not-yet-available: %v", manifestPath, serr)
		}
		fmt.Println(describeUploadFileOutcome(fileID, m, err))
		os.Exit(1)
	}
	if err != nil {
		fatal("upload", err)
	}

	if isDedupManifest(m) {
		// Nothing was written, but -manifest must describe the file stored
		// under this content, not keep whatever was at the path.
		if stored, serr := saveDedupManifest(ctx, conn, fileID, m.DataHash, manifestPath, opts); serr != nil {
			log.Printf("client: upload: %v", serr)
		} else {
			m = stored
		}
		fmt.Println(describeDedup(fileID, m))
		return
	}
	if serr := m.Save(manifestPath); serr != nil {
		log.Fatalf("client: upload: %v", serr)
	}
	fmt.Println(describeUploadFileOutcome(fileID, m, nil))
}

// saveDedupManifest saves at path the manifest of fileID, the stored file a
// dedup hit of content dataHash names (transfer.FileManifest), and returns
// it. When that fails, a valid manifest of dataHash already at path stays;
// anything else there is removed, since it may describe other content. The
// error says which.
func saveDedupManifest(ctx context.Context, conn grpc.ClientConnInterface, fileID uint64, dataHash, path string, opts transfer.Options) (transfer.Manifest, error) {
	m, err := transfer.FileManifest(ctx, conn, fileID, opts)
	if err == nil {
		if err = m.Save(path); err == nil {
			return m, nil
		}
	}
	switch kept, _, rerr := keepManifestOf(path, dataHash); {
	case kept:
		return transfer.Manifest{}, fmt.Errorf("no manifest for dedup file %d: %w; kept the one at %s, which describes this content", fileID, err, path)
	case rerr != nil:
		return transfer.Manifest{}, fmt.Errorf("no manifest for dedup file %d: %w; nor could the one at %s be removed: %v", fileID, err, path, rerr)
	}
	return transfer.Manifest{}, fmt.Errorf("no manifest for dedup file %d, and none left at %s: %w", fileID, path, err)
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

// isDedupManifest reports whether m is the Manifest transfer.UploadFile
// documents returning on a dedup hit, which holds only the data hash.
// ChunkSize is the distinguishing field: every non-dedup outcome — including
// a genuinely empty (0-byte) file — sets it from the cluster's chunk size,
// which is always positive.
func isDedupManifest(m transfer.Manifest) bool {
	return m.ChunkSize == 0
}

// describeUploadFileOutcome renders the one-line CLI summary of a
// transfer.UploadFile call: fileId plus dedup / available / not yet
// available (the last with a compact failure summary), and the data hash —
// what anyone downloads the file by.
func describeUploadFileOutcome(fileID uint64, m transfer.Manifest, err error) string {
	var notAvail transfer.ErrNotAvailable
	if errors.As(err, &notAvail) {
		return fmt.Sprintf("client: upload: fileId=%d not yet available: %d failing position(s): %s%s",
			fileID, len(notAvail.Failures), summarizeFailures(notAvail.Failures), dataHashSuffix(m))
	}
	if isDedupManifest(m) {
		return describeDedup(fileID, m)
	}
	return fmt.Sprintf("client: upload: fileId=%d available: chunks=%d positions=%v%s", fileID, len(m.Positions), m.Positions, dataHashSuffix(m))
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

// runDownload implements: client download (-hash <hex> [-relayer <url>] |
// -manifest <path> | -object <id> [-relayer <url>]) -out <path>, and client
// download -hot -user-key <path> (-hash <hex> | -object <id>) -out <path>.
// With -hash
// it fetches the file from any AVAILABLE copy (transfer.DownloadByHash), or
// through the relayer, which checks every chunk and whose whole answer is
// checked against the hash (relayclient.Download); with -manifest, from the
// positions the manifest lists; with -object, the object whose piece list
// has that id, each piece's range read as a file's, directly or through the
// relayer (readObject). Directly, every chunk is checked against its leaf
// hash before it is written. Chunks are written as they arrive, so memory stays bounded
// whatever the file size, to a file beside -out that becomes -out only once
// the whole file is written (see writeDownload). With -hot, the file or
// object is read from hot nodes on tickets the user key signs for, paid
// per byte by its account (relayclient's Hot). A usage error returns 2; a
// failed download exits 1 and leaves no -out file behind, nor changes one
// already there.
func runDownload(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("download", flag.ExitOnError)
	tf := addTransportFlags(fs)
	relayer := addRelayerFlags(fs)
	hashHex := fs.String("hash", "", "data hash of the file (hex), as upload and hash print it")
	manifestPath := fs.String("manifest", "", "path of a manifest written by upload")
	objectHex := fs.String("object", "", "id of an object (hex), as upload prints it")
	outPath := fs.String("out", "", "path to write the downloaded file")
	hot := fs.Bool("hot", false, "pay hot nodes to serve it fast, by -hash or -object through the relayer, billed per byte to the -user-key's account")
	keyPath := fs.String("user-key", "", "with -hot: path to a 0600 file holding the hex secp256k1 private key whose account pays (or CLIENT_USER_KEY)")
	df := addDataPathFlags(fs)
	rf := addReadFlags(fs)
	fs.Parse(args)

	const usageLine = "usage: client download (-hash <hex> [-relayer <url>] | -manifest <path> | -object <id> [-relayer <url>]) -out <path>\n" +
		"       client download -hot -user-key <path> (-hash <hex> | -object <id>) [-relayer <url>] -out <path>"
	if *outPath == "" {
		fmt.Fprintln(stderr, usageLine)
		return 2
	}
	if given := btoi(*hashHex != "") + btoi(*manifestPath != "") + btoi(*objectHex != ""); given != 1 {
		fmt.Fprintln(stderr, "client download: give exactly one of -hash, -manifest and -object\n"+usageLine)
		return 2
	}
	// A hot download is paid for through a relayer, which signs its
	// tickets: there is no direct path to take in its place.
	var key *ecdsa.PrivateKey
	if *hot {
		switch {
		case *manifestPath != "":
			fmt.Fprintln(stderr, "client download: -hot reads by -hash or -object through a relayer; a manifest's positions are read directly\n"+usageLine)
			return 2
		case relayer.effective() == "":
			fmt.Fprintln(stderr, "client download: -hot needs a relayer, which signs its tickets: -relayer \"\", or another -layout without -relayer, reads directly\n"+usageLine)
			return 2
		}
		var err error
		if _, key, err = loadUserKey(*keyPath); err != nil {
			fmt.Fprintf(stderr, "client download: -hot: %v\n%s\n", err, usageLine)
			return 2
		}
	}
	// A manifest's positions are read directly: the default relayer is not
	// taken, and a relayer named is refused.
	if *manifestPath != "" && relayer.names() {
		fmt.Fprintln(stderr, "client download: -relayer reads by -hash or -object; a manifest's positions are read directly\n"+usageLine)
		return 2
	}
	var rc *relayclient.Client
	if *manifestPath == "" {
		var err error
		if rc, err = relayer.client(key); err != nil {
			fmt.Fprintf(stderr, "client download: %v\n", err)
			return 2
		}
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
	var m transfer.Manifest
	if *manifestPath != "" {
		var err error
		if m, err = transfer.LoadManifest(*manifestPath); err != nil {
			log.Fatalf("client: download: %v", err)
		}
	}

	// One-shot process: a SIGINT just kills it, so a plain background context
	// is fine — there is nothing to gracefully unwind mid-download.
	ctx := context.Background()
	var fetch func(w io.Writer) error
	switch {
	case *hot && objectID != nil:
		fetch = func(w io.Writer) error { return readObject(ctx, rc.Hot(), objectID, w) }
	case *hot:
		fetch = func(w io.Writer) error { return readFile(ctx, rc.Hot(), dataHash, w) }
	case rc != nil && objectID != nil:
		fetch = func(w io.Writer) error { return readObject(ctx, rc, objectID, w) }
	case rc != nil:
		fetch = func(w io.Writer) error { return rc.Download(ctx, dataHash, w) }
	default:
		opts := transportOptions(tf)
		df.apply(&opts)
		rf.apply(&opts)
		conn, err := transfer.DialLayout(*tf.layout, opts)
		if err != nil {
			log.Fatalf("client: download: dial %s: %v", *tf.layout, err)
		}
		defer conn.Close()
		fetch = func(w io.Writer) error {
			switch {
			case objectID != nil:
				c, err := transfer.NewClient(conn, opts)
				if err != nil {
					return err
				}
				defer c.Close()
				return readObject(ctx, c, objectID, w)
			case dataHash != nil:
				return transfer.DownloadByHash(ctx, conn, dataHash, w, opts)
			}
			return transfer.Download(ctx, placement.New(conn), m, w, opts)
		}
	}

	written, err := writeDownload(*outPath, fetch)
	switch {
	case otherDomain(stderr, "download", err):
		return 2
	case hotRefused(stderr, err):
		return 1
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

// runFileStatus implements: client file-status (-file <id> | -hash <hex>). By
// id it prints that file's metadata and status, whether PENDING or
// AVAILABLE; by hash, the content and the files holding an AVAILABLE copy of
// it, across users. A usage error returns 2; a failed
// lookup, including a hash no available file has, is fatal.
func runFileStatus(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("file-status", flag.ExitOnError)
	tf := addTransportFlags(fs)
	fileID := fs.Uint64("file", 0, "file id returned by a prior upload")
	hashHex := fs.String("hash", "", "data hash of the file (hex), as upload and hash print it")
	fs.Parse(args)

	const usageLine = "usage: client file-status (-file <id> | -hash <hex>)"
	if (*fileID == 0) == (*hashHex == "") {
		fmt.Fprintln(stderr, "client file-status: give exactly one of -file and -hash\n"+usageLine)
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

	conn, err := transfer.DialLayout(*tf.layout, transportOptions(tf))
	if err != nil {
		log.Fatalf("client: file-status: dial %s: %v", *tf.layout, err)
	}
	defer conn.Close()

	// One-shot process: a SIGINT just kills it, so a plain background context
	// is fine.
	ctx := context.Background()
	layout := layoutv1.NewLayoutServiceClient(conn)

	if dataHash != nil {
		resp, err := layout.GetFileByHash(ctx, &layoutv1.GetFileByHashRequest{DataHash: dataHash})
		if err != nil {
			log.Fatalf("client: file-status: %v", err)
		}
		fmt.Println(describeFileCopies(dataHash, resp))
		return 0
	}
	resp, err := layout.GetFile(ctx, &layoutv1.GetFileRequest{FileId: *fileID})
	if err != nil {
		log.Fatalf("client: file-status: %v", err)
	}
	fmt.Println(describeFileStatus(*fileID, resp))
	return 0
}

// describeFileStatus renders a GetFileResponse as the one-line CLI printout:
// user, size, status, position count, and the data hash in hex.
func describeFileStatus(fileID uint64, resp *layoutv1.GetFileResponse) string {
	return fmt.Sprintf("client: file-status: fileId=%d user=%s size=%d status=%s positions=%d hash=%x",
		fileID, resp.GetUser(), resp.GetFileSize(), resp.GetStatus(), len(resp.GetPositions()), resp.GetDataHash())
}

// describeFileCopies prints a lookup by hash: the content once, then the ids
// of the files holding an AVAILABLE copy (at most layout.MaxCopiesPerLookup).
func describeFileCopies(dataHash []byte, resp *layoutv1.GetFileByHashResponse) string {
	ids := make([]string, len(resp.GetCopies()))
	for i, c := range resp.GetCopies() {
		ids[i] = strconv.FormatUint(c.GetFileId(), 10)
	}
	return fmt.Sprintf("client: file-status: hash=%x size=%d status=%s chunks=%d fileIds=%s",
		dataHash, resp.GetFileSize(), layoutv1.FileStatus_FILE_STATUS_AVAILABLE,
		len(resp.GetChunkHashes())/datahash.Size, strings.Join(ids, ","))
}

// runDelete implements: client delete (-hash <hex> | -object <id>) -user-key
// <path> [-relayer <url>]. It deletes the caller's own file with that data
// hash — the address the key controls — directly or through the relayer,
// signed as a Delete, and prints the outcome, or, run again, how far the
// file's erasure from the storage nodes has got. With -object it deletes the
// caller's object instead, every piece then its list (runObjectDelete). A
// usage error returns 2, a relayer of another signing domain than -chain-id
// and -payouts among them; no file with that hash, or any other failure,
// returns 1.
func runDelete(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("delete", flag.ExitOnError)
	tf := addTransportFlags(fs)
	rf := addRelayerFlags(fs)
	hashHex := fs.String("hash", "", "data hash of your file (hex), as upload and hash print it")
	objectHex := fs.String("object", "", "id of your object (hex), as upload prints it")
	userKey := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key whose account holds the file (or CLIENT_USER_KEY)")
	fs.Parse(args)

	const usageLine = "usage: client delete (-hash <hex> | -object <id>) -user-key <path> [-relayer <url>]"
	if (*hashHex == "") == (*objectHex == "") {
		fmt.Fprintln(stderr, "client delete: give exactly one of -hash and -object\n"+usageLine)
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
		return runObjectDelete(ctx, rc, dataHash, stdout, stderr)
	case rc != nil:
		d, err = rc.Delete(ctx, dataHash)
	default:
		opts := transportOptions(tf)
		opts.UserKey = key
		conn, derr := transfer.DialLayout(*tf.layout, opts)
		if derr != nil {
			fmt.Fprintf(stderr, "client: delete: dial %s: %v\n", *tf.layout, derr)
			return 1
		}
		defer conn.Close()
		if *objectHex != "" {
			c, err := transfer.NewClient(conn, opts)
			if err != nil {
				fmt.Fprintf(stderr, "client: delete: %v\n", err)
				return 1
			}
			defer c.Close()
			return runObjectDelete(ctx, c.Files(user), dataHash, stdout, stderr)
		}
		d, err = transfer.DeleteFile(ctx, conn, user, dataHash, opts)
	}
	if otherDomain(stderr, "delete", err) {
		return 2
	}
	if errors.Is(err, transfer.ErrNoSuchFile) {
		fmt.Fprintf(stderr, "client: delete: 0x%x: no file with this hash\n", dataHash)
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
