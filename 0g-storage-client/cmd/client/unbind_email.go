package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

const unbindEmailUsage = "usage: client unbind-email -wallet-key <path> -email <address> [-account-service <url>] [-console <url>] [-chain-id <id>]"

// runUnbindEmail implements:
//
//	client unbind-email -wallet-key <path> -email <address> [-account-service <url>] [-console <url>] [-chain-id <id>]
//
// It signs in with the wallet whose key -wallet-key holds, as bind-email
// does, and removes -email from the wallet's user (register.UnbindEmail),
// which ends every session of the user: how an address bound with the wrong
// wallet is moved, unbound with it, then bound with the right one. It prints
// the address unbound, as the service stores it, or the service's refusal
// and what to do. It returns the exit code: 2 for a usage error, before any
// call; 1 for a failure.
func runUnbindEmail(args []string, stdout, stderr io.Writer) int {
	a, exit := parseEmailLoginArgs("unbind-email", unbindEmailUsage, "the address to unbind from the wallet's user", args, stderr)
	if exit >= 0 {
		return exit
	}
	removed, err := register.UnbindEmail(context.Background(), a.cfg, a.wallet, a.email)
	if err != nil {
		fmt.Fprintf(stderr, "client: unbind-email: %v\n", err)
		if e := (*account.Error)(nil); errors.As(err, &e) && unbindEmailHints[e.Code] != "" {
			fmt.Fprintf(stderr, "client: unbind-email: %s\n", unbindEmailHints[e.Code])
		}
		return 1
	}
	fmt.Fprintf(stdout, "client: unbind-email: %s is unbound from your user\n", removed)
	fmt.Fprintln(stderr, "client: unbind-email: every session of your user was ended: sign in again where you need one")
	return 0
}

// unbindEmailHints says what to do after the account service's refusals a
// user can act on, by code.
var unbindEmailHints = map[string]string{
	"no_such_login":   "your user does not hold that address: it is unbound already, or bound with another wallet: pass -wallet-key that wallet",
	"bad_login":       "the account service takes no such email address",
	"last_login":      "it is your user's last login that signs in, so it stays",
	"invalid_session": "the session ended: run unbind-email again",
	"login_disabled":  "the account service does not offer this way of signing in or linking",
}
