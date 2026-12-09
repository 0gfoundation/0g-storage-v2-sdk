// Command kvload drives KV instances through the SDK alone: the stream
// calls, a put and a get for smoke tests, and checked workloads for load
// tests.
//
//	kvload create-stream -instance ADDR -name NAME
//	kvload grant -instance ADDR -stream ID -writer PRINCIPAL_ID
//	kvload cap -instance ADDR -stream ID -writer PRINCIPAL_ID (-bytes-per-day N | -clear)
//	kvload put -instance ADDR -stream ID -key K -value V
//	kvload get -instance ADDR -stream ID -key K [-fresh]
//	kvload bank -instances ADDR,... -stream ID [-accounts N] [-initial V] [-workers W] [-duration D] [-report I]
//	kvload counter -instances ADDR,... -stream ID -key K [-workers W] [-duration D] [-report I]
//	kvload version
//
// Every call is bounded by -timeout. version prints the build's version: a
// release's (deploy/release.sh sets it), or dev. Exit status: 0 done, 1
// failed (an error, or a check that did not hold), 2 a usage error.
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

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

// defaultInstance is zg_kv's default listen address.
const defaultInstance = "127.0.0.1:7600"

func main() {
	// The first Ctrl-C stops a workload, which still runs its final check;
	// stop restores the default, so a second one ends the process.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() { <-ctx.Done(); stop() }()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// command is a subcommand: it defines its flags on fs, parses args, runs,
// and returns the exit status.
type command func(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int

var commands = map[string]command{
	"create-stream": createStream,
	"grant":         grant,
	"cap":           writeCap,
	"drop":          drop,
	"put":           put,
	"get":           get,
	"bank":          bank,
	"counter":       counter,
	"version":       printVersion,
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: kvload create-stream|grant|cap|drop|put|get|bank|counter|version [flags]; kvload COMMAND -h lists a command's flags")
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

// failed reports err on fs's output: exit 1.
func failed(fs *flag.FlagSet, err error) int {
	fmt.Fprintf(fs.Output(), "%s: %v\n", fs.Name(), err)
	return exitFailed
}

// parseStream reads a stream id: 32 hex digits, 0x or not.
func parseStream(s string) ([16]byte, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil || len(b) != 16 {
		return [16]byte{}, fmt.Errorf("-stream %q is not a stream id (32 hex digits)", s)
	}
	return [16]byte(b), nil
}

// target is the flags every command takes — the instances, the stream,
// the bound on each call and on settling an unknown outcome — and, once
// parsed, a client of each instance.
type target struct {
	fs        *flag.FlagSet
	flag      string // instance or instances
	instances *string
	stream    *string
	timeout   *time.Duration
	window    *time.Duration
	addrs     []string
	clients   []*sdk.Client
	s         [16]byte
}

// newTarget defines the flags: -instances, a comma-separated list, when
// many, else -instance; -stream when withStream.
func newTarget(fs *flag.FlagSet, many, withStream bool) *target {
	t := &target{fs: fs, flag: "instance"}
	if many {
		t.flag = "instances"
		t.instances = fs.String(t.flag, defaultInstance, "the instances' API addresses, comma-separated")
	} else {
		t.instances = fs.String(t.flag, defaultInstance, "the instance's API address")
	}
	if withStream {
		t.stream = fs.String("stream", "", "the stream's id (hex)")
	}
	t.timeout = fs.Duration("timeout", time.Minute, "the bound on each call")
	t.window = fs.Duration("resolve-window", 2*time.Minute, "how long an unknown outcome is asked about again before it is reported unresolved")
	return t
}

// parse parses args, checks the stream id and check's flags, and dials
// every instance; done ends the connections. A non-zero code is the
// command's exit status.
func (t *target) parse(args []string, check func() error) (done func(), code int) {
	if err := t.fs.Parse(args); err != nil {
		return nil, exitUsage
	}
	if t.stream != nil {
		s, err := parseStream(*t.stream)
		if err != nil {
			return nil, usageError(t.fs, "%v", err)
		}
		t.s = s
	}
	t.addrs = strings.Split(*t.instances, ",")
	if slices.Contains(t.addrs, "") || (t.flag == "instance" && len(t.addrs) > 1) {
		return nil, usageError(t.fs, "-%s %q: an empty address, or more than it takes", t.flag, *t.instances)
	}
	if err := check(); err != nil {
		return nil, usageError(t.fs, "%v", err)
	}
	var conns []*grpc.ClientConn
	done = func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}
	for _, a := range t.addrs {
		conn, err := grpc.NewClient(a, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			done()
			return nil, failed(t.fs, fmt.Errorf("dial %s: %w", a, err))
		}
		conns = append(conns, conn)
		t.clients = append(t.clients, sdk.New(conn))
	}
	return done, exitOK
}

func required(name, v string) error {
	if v == "" {
		return fmt.Errorf("-%s is required", name)
	}
	return nil
}

// settle resolves an unknown outcome: it asks again with the same record,
// each call bounded by timeout, until an answer comes or window passes,
// and never re-runs the transaction. Its error is the last answer: an
// *sdk.AbortError, or a failure that leaves the outcome unknown.
func settle(u *sdk.UnknownOutcomeError, timeout, window time.Duration) (uint64, error) {
	deadline := time.Now().Add(window)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		n, err := u.Resolve(ctx)
		cancel()
		var abort *sdk.AbortError
		if err == nil || errors.As(err, &abort) || time.Now().After(deadline) {
			return n, err
		}
		time.Sleep(time.Second)
	}
}
