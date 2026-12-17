package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

const bindEmailUsage = "usage: client bind-email -wallet-key <path> -email <address> [-account-service <url>] [-console <url>] [-chain-id <id>]"

// runBindEmail implements:
//
//	client bind-email -wallet-key <path> -email <address> [-account-service <url>] [-console <url>] [-chain-id <id>]
//
// It signs in to the account service with the wallet whose key -wallet-key
// holds, as register -wallet-key does, has the service mail a code to
// -email, reads it as typed on stdin and binds the address as the email of
// the wallet's user (register.BindEmail): what a wallet sign-up needs before
// the layout admits its data. It binds to whichever user the wallet signs in
// as, a new one for a wallet that never signed in, which it says, and how to
// move the address with unbind-email. It prints the wallet's address, which
// shows a storage key passed by mistake against what register and address
// print, the user and the address bound, as the service stores it, or the
// service's refusal. It returns the exit code: 2 for a usage error, before
// any call; 1 for a failure.
func runBindEmail(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a, exit := parseEmailLoginArgs("bind-email", bindEmailUsage, "the address to bind: the account service mails it a code to type",
		args, stderr)
	if exit >= 0 {
		return exit
	}
	code := typedCode("bind-email", register.StoredAddress(a.email), stdin, stderr)
	bound, err := register.BindEmail(context.Background(), a.cfg, a.wallet, a.email, code)
	if err != nil {
		fmt.Fprintf(stderr, "client: bind-email: %v\n", err)
		if e := (*account.Error)(nil); errors.As(err, &e) && bindEmailHints[e.Code] != "" {
			fmt.Fprintf(stderr, "client: bind-email: %s\n", bindEmailHints[e.Code])
		}
		return 1
	}
	fmt.Fprintf(stdout, "client: bind-email: wallet %s signs in as your user %s: %s is bound to it as its email\n",
		crypto.PubkeyToAddress(a.wallet.PublicKey).Hex(), bound.User, bound.Address)
	if bound.NewUser {
		fmt.Fprintf(stderr, "client: bind-email: %s is a new user: this wallet had not signed in before; if you meant another wallet, "+
			"run unbind-email with this one, then bind-email with that one\n", bound.User)
	}
	return 0
}

// bindEmailHints says what to do after the account service's refusals a
// user can act on, by code.
var bindEmailHints = map[string]string{
	"bad_code": "the code is wrong or has expired: run bind-email again for a new one",
	"login_taken": "another user holds that address: if you bound it with another wallet by mistake, run unbind-email with that wallet first; " +
		"if a user was made by an email sign-in with it, or it is not yours, bind another address",
	"login_disabled": "the account service does not offer this way of signing in or linking",
	"bad_login":      "the account service takes no such email address",
	"rate_limited":   "too many codes asked for: try again later",
	"locked_out":     "too many wrong codes: try again later",
}

// emailShaped reports whether address, as the account service stores it,
// holds one @ between a non-empty name and domain: an address the service
// refuses bad_login for any other shape, after the wallet's sign-in.
func emailShaped(address string) bool {
	name, domain, ok := strings.Cut(register.StoredAddress(address), "@")
	return ok && name != "" && domain != "" && !strings.Contains(domain, "@")
}

// emailLoginArgs are the flags bind-email and unbind-email take, read: the
// config a wallet signs in with, the wallet and -email.
type emailLoginArgs struct {
	cfg    register.Config
	wallet *ecdsa.PrivateKey
	email  string
}

// parseEmailLoginArgs parses verb's flags, -email described as email, and answers
// them and -1, or the exit code with nothing called: 0 for -h, 2 for a usage
// error, which prints msg and usage on stderr: an argument, no -wallet-key,
// an -email blank, missing or not emailShaped, or a wallet key file
// readWalletKey refuses.
func parseEmailLoginArgs(verb, usage, email string, args []string, stderr io.Writer) (emailLoginArgs, int) {
	fs := flag.NewFlagSet(verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	walletKey := fs.String("wallet-key", "", "sign in with the wallet whose hex secp256k1 private key this 0600 file holds")
	address := fs.String("email", "", email)
	service := fs.String("account-service", testnetAccountService, "the 0G account service: https://host[:port], or http:// for a loopback host; the default is the testnet's")
	console := fs.String("console", testnetConsole, "the 0G account console, whose host a wallet sign-in names; the default is the testnet's")
	chainID := fs.Uint64("chain-id", relayauth.TestnetChainID, "the chain id a wallet sign-in names; the default is the testnet's")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return emailLoginArgs{}, 0
		}
		fmt.Fprintln(stderr, usage)
		return emailLoginArgs{}, 2
	}
	usageErr := func(msg string) (emailLoginArgs, int) {
		fmt.Fprintf(stderr, "client: %s: %s\n%s\n", verb, msg, usage)
		return emailLoginArgs{}, 2
	}
	switch {
	case fs.NArg() > 0:
		return usageErr(fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	case *walletKey == "":
		return usageErr("-wallet-key <path> is required: the wallet signs in as the user the address is bound to")
	case strings.TrimSpace(*address) == "":
		return usageErr("-email <address> is required")
	case !emailShaped(*address):
		return usageErr(fmt.Sprintf("-email %q is not an email address: one @ between a name and a domain", *address))
	}
	wallet, err := readWalletKey(*walletKey)
	if err != nil {
		return usageErr(err.Error())
	}
	return emailLoginArgs{cfg: register.Config{AccountService: *service, Console: *console, ChainID: *chainID},
		wallet: wallet, email: *address}, -1
}
