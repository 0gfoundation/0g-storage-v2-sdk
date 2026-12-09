package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// testnetChainID is the testnet chain's id: with StoragePayouts, the domain
// a relayed request is signed under. It is the -chain-id default.
const testnetChainID = 16602

// testnetStoragePayouts is the testnet's StoragePayouts, the deployment's
// anchor (spec §6): the -payouts default.
const testnetStoragePayouts = "0xcc1C3838D7E0DD987780fff7f28EAC7c70C5489b"

// testnetRelayer is the testnet's relayer, the -relayer default while
// -layout is left at the testnet's too (relayerFlags.effective).
const testnetRelayer = "https://galileo-storage-v2-relayer.0g.ai"

// relayerFlags holds the relayer a verb goes through and the domain its
// requests are signed under, registered on the verbs that can go through
// one (upload, download -hash, download -object, delete, list, balance),
// beside their transport flags.
type relayerFlags struct {
	fs      *flag.FlagSet
	url     *string
	chainID *uint64
	payouts *string
}

// addRelayerFlags registers -relayer, -chain-id and -payouts on fs. The
// domain is the client's own, never what a relayer says: a relayer cannot
// steer what the client signs (relayer-design.md §7.3).
func addRelayerFlags(fs *flag.FlagSet) relayerFlags {
	return relayerFlags{
		fs:      fs,
		url:     fs.String("relayer", testnetRelayer, "go through this relayer, each byte of an upload sent once: https://host, or http:// for a loopback host; empty: the direct path. The default is the testnet's while -layout is left unset; another -layout goes direct unless -relayer names one"),
		chainID: fs.Uint64("chain-id", testnetChainID, "the chain id relayed requests are signed under; the default is the testnet's"),
		payouts: fs.String("payouts", testnetStoragePayouts, "the StoragePayouts relayed requests are signed under (EIP-55 hex); the default is the testnet's"),
	}
}

// asked reports whether -relayer was given on the command line.
func (r relayerFlags) asked() bool {
	return given(r.fs, "relayer")
}

// names reports whether -relayer was given naming a relayer: -relayer ""
// names none, the direct path.
func (r relayerFlags) names() bool {
	return r.asked() && *r.url != ""
}

// effective is the relayer the verb goes through: -relayer as given, or else
// the testnet's while -layout is left at the testnet's too, so that a verb
// pointed at another deployment never sends its requests to the testnet's
// relayer; empty, the direct path.
func (r relayerFlags) effective() string {
	if r.asked() || !given(r.fs, "layout") {
		return *r.url
	}
	return ""
}

// given reports whether the flag name was set on fs's command line.
func given(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// client is the relayer client the flags name (effective), signing with key
// (nil for a verb that signs nothing), or nil for the direct path. A relayer
// URL that is not https:// or loopback http://, or a bad domain, is the
// flags' error; the zero address as StoragePayouts is one too, naming no
// deployment.
func (r relayerFlags) client(key *ecdsa.PrivateKey) (*relayclient.Client, error) {
	url := r.effective()
	if url == "" {
		return nil, nil
	}
	payouts, err := parseAddress("payouts", *r.payouts)
	if err != nil {
		return nil, err
	}
	if payouts == (common.Address{}) {
		return nil, errors.New("no StoragePayouts address: pass -payouts")
	}
	if *r.chainID == 0 {
		return nil, errors.New("-chain-id must be the chain's id, not 0")
	}
	return relayclient.New(url, key, relayauth.Domain{ChainID: *r.chainID, VerifyingContract: payouts}, relayclient.Options{})
}

// otherDomain reports a relayer that names another signing domain than
// -chain-id and -payouts, a usage error naming both, and answers whether err
// was one: the flags must name the deployment the relayer serves, or every
// statement would recover to another address there.
func otherDomain(stderr io.Writer, verb string, err error) bool {
	if !errors.Is(err, relayclient.ErrDomainMismatch) {
		return false
	}
	fmt.Fprintf(stderr, "client %s: %v\nset -chain-id and -payouts to the chain and StoragePayouts of the deployment the relayer serves\n", verb, err)
	return true
}

// runRelayedUpload uploads f, size bytes, through rc and prints its one-line
// outcome, as runUploadFile prints a direct upload's, saving the manifest
// UploadFile built from the reservation's start and the moved map. A dedup
// keeps a manifest of this content at manifestPath and removes any other:
// the relayer's API has no stored file's positions to rewrite it with. An
// upload the relayer could not complete yet saves the manifest so far and
// exits 1, as does any failure; success exits 0. A relayer of another
// signing domain than the flags' is the usage error 2.
func runRelayedUpload(ctx context.Context, rc *relayclient.Client, f *os.File, size int64, manifestPath string, stdout, stderr io.Writer) int {
	fileID, m, err := rc.UploadFile(ctx, f, size)
	if otherDomain(stderr, "upload", err) {
		return 2
	}
	if errors.Is(err, relayclient.ErrNotAvailable) {
		if serr := m.Save(manifestPath); serr != nil {
			fmt.Fprintf(stderr, "client: upload: save manifest %s after not-yet-available: %v\n", manifestPath, serr)
		}
		fmt.Fprintf(stdout, "client: upload: fileId=%d not yet available: %v%s\n", fileID, err, dataHashSuffix(m))
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "client: upload: %v\n", err)
		fmt.Fprint(stderr, hintLine("upload", err))
		return 1
	}
	if isDedupManifest(m) {
		switch _, removed, rerr := keepManifestOf(manifestPath, m.DataHash); {
		case rerr != nil:
			fmt.Fprintf(stderr, "client: upload: the manifest at %s describes other content, and could not be removed: %v\n", manifestPath, rerr)
		case removed:
			fmt.Fprintf(stderr, "client: upload: removed the manifest at %s, which described other content\n", manifestPath)
		}
		fmt.Fprintln(stdout, describeDedup(fileID, m))
		return 0
	}
	if err := m.Save(manifestPath); err != nil {
		fmt.Fprintf(stderr, "client: upload: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, describeUploadFileOutcome(fileID, m, nil))
	return 0
}
