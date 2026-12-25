// Command kvload drives a KV node through the SDK alone: a stream's
// create, a put and a get, a record's outcome, the owner's status, and the
// cleanup of the records the node lists as deletable.
//
//	kvload create  -node ADDR -owner UUID -name NAME
//	kvload put     -node ADDR -owner UUID -name NAME -k K -value V
//	kvload get     -node ADDR -owner UUID -name NAME -k K [-at N]
//	kvload outcome -node ADDR -owner UUID -name NAME -position N
//	kvload status  -node ADDR -owner UUID
//	kvload cleanup -node ADDR -owner UUID -relayer URL
//	kvload version
//
// Every command dials TLS, verified against the system roots or -ca's PEM
// roots; -insecure dials plaintext, to a loopback host alone. Every call is
// signed by -key's 0600 file, or KVLOAD_KEY's hex key, under the domain of
// -chain-id and -payouts, the testnet's by default; cleanup signs its
// deletes at the relayer with the same key. Each command is bounded by
// -timeout. A create or put whose wait ends before the node answers the
// record's outcome prints pending <position>: the record may still commit,
// and outcome -position asks later. version prints the build's version: a
// release's (deploy/release.sh sets it), or dev. Exit status: 0 done, 1
// failed, 2 a usage error.
package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

const (
	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
)

// Version is the build's version: dev, or the release's, which
// deploy/release.sh sets with -ldflags "-X main.Version=VERSION".
var Version = "dev"

// defaultNode is zg_kv's default listen address.
const defaultNode = "127.0.0.1:7600"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// command is a subcommand: it defines its flags on fs, parses args, runs,
// and returns the exit status.
type command func(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int

var commands = map[string]command{
	"create":  create,
	"put":     put,
	"get":     get,
	"outcome": outcome,
	"status":  status,
	"cleanup": cleanup,
	"version": printVersion,
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: kvload create|put|get|outcome|status|cleanup|version [flags]; kvload COMMAND -h lists a command's flags")
		return exitUsage
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "kvload: unknown command %q\n", args[0])
		return exitUsage
	}
	fs := flag.NewFlagSet("kvload "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	return cmd(ctx, fs, args[1:], stdout)
}

// printVersion prints the build's version; it takes no flags or arguments.
func printVersion(_ context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 {
		return usageError(fs, "takes no arguments")
	}
	fmt.Fprintln(stdout, Version)
	return exitOK
}

// usageError reports a flag's problem on fs's output: exit 2.
func usageError(fs *flag.FlagSet, format string, a ...any) int {
	fmt.Fprintf(fs.Output(), "%s: %s\n", fs.Name(), fmt.Sprintf(format, a...))
	return exitUsage
}

// failed reports err on fs's output: exit 1. A refused write is its kind,
// and its reason and entry index when it has one.
func failed(fs *flag.FlagSet, err error) int {
	var r *sdk.Refused
	if errors.As(err, &r) {
		fmt.Fprintf(fs.Output(), "%s: %s\n", fs.Name(), kindLine(r.Kind, r.Reason, r.EntryIndex))
	} else {
		fmt.Fprintf(fs.Output(), "%s: %v\n", fs.Name(), err)
	}
	return exitFailed
}

// kindLine is a kind in lowercase, then its reason and entry index when it
// has a reason.
func kindLine(k sdk.Kind, r sdk.Reason, index uint32) string {
	if r == 0 {
		return k.String()
	}
	return fmt.Sprintf("%v %v %d", k, r, index)
}

// target is the flags every command but version takes: the node, the owner,
// the transport, the signer and the bound on the command; once parsed, the
// owner, the key and its domain.
type target struct {
	fs        *flag.FlagSet
	node      *string
	ownerFlag *string
	timeout   *time.Duration
	transport *transport
	auth      *auth
	owner     sdk.AccountID
	key       *ecdsa.PrivateKey
	domain    kvauth.Domain
}

func newTarget(fs *flag.FlagSet) *target {
	return &target{
		fs:        fs,
		node:      fs.String("node", defaultNode, "the node's API address, host:port"),
		ownerFlag: fs.String("owner", "", "the owner's account id (UUID)"),
		timeout:   fs.Duration("timeout", 30*time.Second, "the bound on the command, a write's wait for its outcome included"),
		transport: newTransport(fs),
		auth:      newAuth(fs),
	}
}

// run parses args and checks every flag, check's too; then, bounded by
// -timeout, it dials the node, with uploader's Uploader when uploader is
// not nil, and calls do. It returns the exit status.
func (t *target) run(ctx context.Context, args []string, check func() error, uploader func() sdk.Uploader, do func(context.Context, *sdk.Client) int) int {
	if err := t.fs.Parse(args); err != nil {
		return exitUsage
	}
	if t.fs.NArg() != 0 {
		return usageError(t.fs, "takes no arguments, only flags: %q", t.fs.Args())
	}
	if *t.ownerFlag == "" {
		return usageError(t.fs, "-owner is required")
	}
	owner, err := sdk.ParseAccountID(*t.ownerFlag)
	if err != nil {
		return usageError(t.fs, "-owner %q is not an account id (UUID)", *t.ownerFlag)
	}
	t.owner = owner
	if check != nil {
		if err := check(); err != nil {
			return usageError(t.fs, "%v", err)
		}
	}
	cfg, plaintext, err := t.transport.options()
	if err != nil {
		return usageError(t.fs, "%v", err)
	}
	if t.key, t.domain, err = t.auth.parse(); err != nil {
		return usageError(t.fs, "%v", err)
	}
	opts := sdk.Options{Domain: t.domain, TLS: cfg, Insecure: plaintext}
	if uploader != nil {
		opts.Uploader = uploader()
	}
	ctx, cancel := context.WithTimeout(ctx, *t.timeout)
	defer cancel()
	c, err := sdk.Dial(ctx, *t.node, t.key, opts)
	if err != nil {
		return failed(t.fs, err)
	}
	defer func() { _ = c.Close() }()
	return do(ctx, c)
}

// required is a missing flag's problem: -name is required.
func required(name, v string) error {
	if v == "" {
		return fmt.Errorf("-%s is required", name)
	}
	return nil
}
