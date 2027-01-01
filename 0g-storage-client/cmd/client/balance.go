package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// runBalance implements:
//
//	client balance -user-key <path> [-console <url>] [-relayer <url>]
//
// It prints the standing of the user key's account (storage-accounts-design.md
// §13): serving with what its budgets leave, or stopped with the reason and
// when that lifts; an owner's live balance, recurring cost and runway; while
// the account is unpaid, from when its files may be erased; stopped for no
// funds, where to top up; and that no email is bound, when none is. The key
// signs the read: the layout's GetStanding over a connection bound to it, or
// the relayer's standing with -relayer. Then it prints the prices in effect,
// read from the same service, the layout or the relayer. A usage error
// returns 2; a failed standing or price read, 1.
func runBalance(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("balance", flag.ExitOnError)
	tf := addTransportFlags(fs)
	rf := addRelayerFlags(fs)
	keyPath := fs.String("user-key", "", "path to a 0600 file holding the hex secp256k1 private key whose account's standing to print, which signs the read (or CLIENT_USER_KEY)")
	fs.String("console", testnetConsole, "the 0G account console, where a stopped account is topped up; the default is the testnet's while -layout is unset")
	fs.Parse(args)

	const usageLine = "usage: client balance -user-key <path> [-console <url>] [-relayer <url>]"
	key, parsed, err := loadUserKey(*keyPath)
	if err != nil {
		fmt.Fprintf(stderr, "client balance: %v\n%s\n", err, usageLine)
		return 2
	}
	rc, err := rf.client(parsed)
	if err != nil {
		fmt.Fprintf(stderr, "client balance: %v\n", err)
		return 2
	}

	// One-shot process: a SIGINT just kills it, so a plain background context
	// is fine.
	ctx := context.Background()
	if rc != nil {
		s, err := rc.Standing(ctx)
		if otherDomain(stderr, "balance", err) {
			return 2
		}
		if err != nil {
			return standingFailed(stderr, err)
		}
		fmt.Fprint(stdout, describeStanding(s, defaultConsole(fs)))
		p, err := rc.Prices(ctx)
		return printPrices(stdout, stderr, p, err)
	}

	opts := transportOptions(tf)
	opts.UserKey = key
	conn, err := transfer.DialLayout(*tf.layout, opts)
	if err != nil {
		fmt.Fprintf(stderr, "client: balance: dial %s: %v\n", *tf.layout, err)
		return 1
	}
	defer conn.Close()
	s, err := transfer.GetStanding(ctx, conn, crypto.PubkeyToAddress(parsed.PublicKey).Hex(), opts)
	if err != nil {
		return standingFailed(stderr, err)
	}
	fmt.Fprint(stdout, describeStanding(s, defaultConsole(fs)))
	p, err := transfer.GetPrices(ctx, conn, opts)
	return printPrices(stdout, stderr, p, err)
}

// printPrices prints the prices line and returns 0, or, for a failed price
// read err, that the prices are unavailable and returns 1.
func printPrices(stdout, stderr io.Writer, p transfer.Prices, err error) int {
	if err != nil {
		fmt.Fprintf(stderr, "client: balance: prices unavailable: %v\n", err)
		return 1
	}
	fmt.Fprint(stdout, describePrices(p))
	return 0
}

// standingFailed prints a failed standing read and its hint, and returns 1.
func standingFailed(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "client: balance: %v\n", err)
	fmt.Fprint(stderr, hintLine("balance", err))
	return 1
}

// defaultConsole is where balance sends a stopped account to top up: -console
// when given, else the testnet's console while -layout is unset (the testnet
// is the deployment asked), else "", which names none.
func defaultConsole(fs *flag.FlagSet) string {
	switch {
	case given(fs, "console"):
		return fs.Lookup("console").Value.String()
	case !given(fs, "layout"):
		return testnetConsole
	}
	return ""
}

// describeStanding renders the standing's lines: its account serving, with
// its allowance or that no budget limits it (spec §13, S15), or stopped, with
// the reason and, when it lifts, the instant in UTC; then, for an owner of an
// account that pays for itself, the payer's figures; while it is unpaid,
// since when, and from when its files may be erased; a stop for no funds adds
// where to top up, console, or the 0G account console by name when it is "";
// and, with no email bound, that no warning comes.
func describeStanding(s transfer.Standing, console string) string {
	out := fmt.Sprintf("client: balance: account %s: ", s.AccountID)
	switch {
	case s.Verdict == "serve" && s.AllowanceMicros == nil:
		out += "serving, not limited by a budget\n"
	case s.Verdict == "serve":
		out += "serving, allowance " + usd(*s.AllowanceMicros) + "\n"
	default:
		out += "stopped (" + s.Reason + ")"
		if !s.ResetsAt.IsZero() {
			out += ", until " + s.ResetsAt.UTC().Format(time.RFC3339)
		}
		out += "\n"
	}
	if p := s.Payer; p != nil {
		out += "client: balance: live " + usd(p.LiveMicros) + ", recurring " + usd(p.RecurringMicros) + " a day"
		if !p.Lasts {
			out += ", runway " + runwayText(p.RunwaySecs)
		}
		out += "\n"
	}
	if !s.UnpaidSince.IsZero() {
		out += "client: balance: unpaid since " + s.UnpaidSince.UTC().Format(time.RFC3339) +
			": its files may be erased from " + s.ReclaimAt.UTC().Format(time.RFC3339) + " on\n"
	}
	if s.Verdict == "stop" && s.Reason == "no_funds" {
		if console == "" {
			out += "client: balance: top up in the 0G account console\n"
		} else {
			out += "client: balance: top up at " + console + "\n"
		}
	}
	if !s.EmailBound {
		out += "client: balance: " + noEmail + "; an owner or billing manager binds one with client bind-email\n"
	}
	return out
}

// runwayText shows the layout's runway, secs, in whole days and hours, the
// minutes dropped ("8d 9h", "5h"), and "under 1h" below an hour.
func runwayText(secs int64) string {
	days, hours := secs/86_400, secs%86_400/3_600
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh", hours)
	}
	return "under 1h"
}

// describePrices renders the prices line: what a byte held costs is the
// storage price times the copies.
func describePrices(p transfer.Prices) string {
	return fmt.Sprintf("client: balance: prices: storage %s per TiB-hour per copy, %d copies, hot downloads %s per GiB\n",
		usd(p.StorageMicrosPerTiBHour), p.Replicas, usd(p.HotMicrosPerGiB))
}

// usd shows micros, whole micro-USD, as dollars: "$" and at least two
// decimals, the trailing zeros past two trimmed, a negative amount with its
// sign before the "$" ($4.20, $0.0137, -$2.50).
func usd(micros int64) string {
	sign, abs := "", uint64(micros)
	if micros < 0 {
		sign, abs = "-", uint64(-(micros+1))+1
	}
	frac := strings.TrimRight(fmt.Sprintf("%06d", abs%1_000_000), "0")
	if len(frac) < 2 {
		frac += strings.Repeat("0", 2-len(frac))
	}
	return fmt.Sprintf("%s$%d.%s", sign, abs/1_000_000, frac)
}
