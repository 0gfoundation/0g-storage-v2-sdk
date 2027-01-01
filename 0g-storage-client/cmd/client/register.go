package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

const registerUsage = "usage: client register (-email <address> | -wallet-key <path> | -mgmt-key <path>) [-account <id>] [-principal <id>] (-user-key <path> | -wallet-as-key) [-name <name>] [-account-service <url>] [-console <url>] [-chain-id <id>]"

// walletAsKeyWarning is printed on stderr once -wallet-as-key registered the
// wallet itself.
const walletAsKeyWarning = "client: register: warning: the wallet you sign in with is now also a storage key of the account: " +
	"anyone holding it can use and spend the account, and removing the wallet from your user revokes the key"

// noEmail is what balance and register say of an account with no email
// bound: the account service warns by email alone.
const noEmail = "no email is bound: no warning comes before unpaid files are erased"

// runRegister implements:
//
//	client register (-email <address> | -wallet-key <path> | -mgmt-key <path>) [-account <id>] [-principal <id>] (-user-key <path> | -wallet-as-key) [-name <name>] [-account-service <url>] [-console <url>] [-chain-id <id>]
//
// It signs in to the account service, by a mailed code or by the wallet
// whose key -wallet-key holds (SIWE: -console's host the domain, -chain-id
// the Chain ID), or registers without a sign-in by the console management
// key -mgmt-key holds (or CLIENT_MGMT_KEY, when neither -email nor
// -wallet-key is given), which names no account or principal, so it needs
// -account and -principal. It generates a new storage key, saves it at
// -user-key (a path that must not exist yet) and registers it as a storage
// key of the account and principal -account and -principal name: by default
// the signed-in user's personal account and own principal. With
// -wallet-as-key it registers the wallet itself instead, saves nothing and
// warns. A wallet's user whose own account has no email is told that no
// warning will come before its unpaid files are erased. The key never leaves
// this process; only its address and a signature do. A refused registration
// removes the file; one whose outcome is unknown keeps it and says how to
// find out. It returns the exit code: 2 for a usage error, before any call; 1
// for a failure.
func runRegister(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("register", flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := fs.String("email", "", "sign in with this email address: the account service mails it a code to type")
	walletKey := fs.String("wallet-key", "", "sign in with the wallet whose hex secp256k1 private key this 0600 file holds")
	walletAsKey := fs.Bool("wallet-as-key", false, "with -wallet-key: register the wallet itself as the storage key, saving no new one (it prints a warning)")
	mgmtKey := fs.String("mgmt-key", "", "register without a sign-in by the console management key (keys:create) this 0600 file holds (or CLIENT_MGMT_KEY); it needs -account and -principal")
	acct := fs.String("account", "", "the account to register the key in (default: your personal account)")
	principal := fs.String("principal", "", "the principal the key acts as (default: your own in -account)")
	userKey := fs.String("user-key", "", "the path to save the new storage key at, a 0600 file; it must not exist yet")
	name := fs.String("name", "", "the key's name in the console (default "+register.DefaultName+")")
	service := fs.String("account-service", testnetAccountService, "the 0G account service: https://host[:port], or http:// for a loopback host; the default is the testnet's")
	console := fs.String("console", testnetConsole, "the 0G account console, where accounts and keys are managed; the default is the testnet's")
	chainID := fs.Uint64("chain-id", relayauth.TestnetChainID, "the chain id a wallet sign-in names; the default is the testnet's")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, registerUsage)
		return 2
	}
	usageErr := func(msg string) int {
		fmt.Fprintf(stderr, "client: register: %s\n%s\n", msg, registerUsage)
		return 2
	}
	forms := 0
	for _, f := range []string{*email, *walletKey, *mgmtKey} {
		if f != "" {
			forms++
		}
	}
	envMgmtKey := strings.TrimSpace(os.Getenv("CLIENT_MGMT_KEY"))
	byMgmtKey := *email == "" && *walletKey == "" && (*mgmtKey != "" || envMgmtKey != "")
	switch {
	case fs.NArg() > 0:
		return usageErr(fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	case forms > 1:
		return usageErr("sign in by one of -email, -wallet-key or -mgmt-key")
	case *walletAsKey && *walletKey == "":
		return usageErr("-wallet-as-key registers the wallet you sign in with: pass -wallet-key <path>")
	case *walletAsKey && *userKey != "":
		return usageErr("-wallet-as-key registers the wallet itself and saves no key: drop -user-key")
	case forms == 0 && envMgmtKey == "":
		return usageErr("sign in with -email <address> or -wallet-key <path>, or register by -mgmt-key <path> (or CLIENT_MGMT_KEY)")
	case !*walletAsKey && *userKey == "":
		return usageErr("-user-key <path> is required: the new storage key is saved there")
	case byMgmtKey && (*acct == "" || *principal == ""):
		return usageErr("a management key names no account or principal: pass -account <id> and -principal <id>, as the console shows them beside the key")
	}
	if !*walletAsKey {
		if _, err := os.Lstat(*userKey); err == nil {
			return usageErr(fmt.Sprintf("-user-key %s exists: register saves a new key and never overwrites one", *userKey))
		}
	}
	in := register.SignIn{}
	switch {
	case *email != "":
		in.Email, in.Code = *email, typedCode("register", *email, stdin, stderr)
	case *walletKey != "":
		w, err := readWalletKey(*walletKey)
		if err != nil {
			return usageErr(err.Error())
		}
		in.Wallet = w
	default:
		token, err := readMgmtKey(*mgmtKey, envMgmtKey)
		if err != nil {
			return usageErr(err.Error())
		}
		in.MgmtKey = token
	}

	var key *ecdsa.PrivateKey
	if *walletAsKey {
		key = in.Wallet
	} else {
		var err error
		if key, err = crypto.GenerateKey(); err != nil {
			fmt.Fprintf(stderr, "client: register: generate a key: %v\n", err)
			return 1
		}
		if err := register.WriteKeyFile(*userKey, key); err != nil {
			fmt.Fprintf(stderr, "client: register: %v\n", err)
			return 1
		}
	}
	cfg := register.Config{AccountService: *service, Console: *console, ChainID: *chainID,
		Account: *acct, Principal: *principal, Name: *name}
	got, err := register.Key(context.Background(), cfg, in, key)
	if err != nil {
		fmt.Fprintf(stderr, "client: register: %v\n", err)
		switch {
		case errors.Is(err, register.ErrUnknownOutcome) && *walletAsKey:
			fmt.Fprintf(stderr, "client: register: if client balance -user-key %s answers, the wallet is registered; "+
				"if it says the key is unknown, run register again\n", *walletKey)
			return 1
		case errors.Is(err, register.ErrUnknownOutcome):
			fmt.Fprintf(stderr, "client: register: the key at %[1]s is kept: if client balance -user-key %[1]s answers, it is registered; "+
				"if it says the key is unknown, remove the file and run register again\n", *userKey)
			return 1
		case !*walletAsKey:
			if rerr := os.Remove(*userKey); rerr != nil {
				fmt.Fprintf(stderr, "client: register: remove the unregistered key: %v\n", rerr)
			}
		}
		var e *account.Error
		if errors.As(err, &e) && registerHints[e.Code] != "" {
			fmt.Fprintf(stderr, "client: register: %s\n", registerHints[e.Code])
		}
		return 1
	}
	saved := "; saved to " + *userKey
	if *walletAsKey {
		saved = ""
	}
	fmt.Fprintf(stdout, "client: register: key %s registered as %s in account %s (principal %s)%s\n",
		got.Address, got.KeyID, got.AccountID, got.PrincipalID, saved)
	if *walletAsKey {
		fmt.Fprintln(stderr, walletAsKeyWarning)
	}
	if got.NoEmail {
		bind := "client bind-email -wallet-key " + *walletKey + " -email <address>"
		for _, name := range []string{"account-service", "console", "chain-id"} {
			if given(fs, name) {
				bind += " -" + name + " " + fs.Lookup(name).Value.String()
			}
		}
		fmt.Fprintf(stderr, "client: register: %s (client balance shows from when); bind one with %s\n", noEmail, bind)
	}
	return 0
}

// readWalletKey is the wallet key in the 0600 file at path. Its errors never
// echo the file's contents.
func readWalletKey(path string) (*ecdsa.PrivateKey, error) {
	hexKey, err := readKeyFile("-wallet-key", path)
	if err != nil {
		return nil, err
	}
	w, err := crypto.HexToECDSA(strings.TrimPrefix(hexKey, "0x"))
	if err != nil {
		return nil, fmt.Errorf("-wallet-key %s holds no hex secp256k1 private key", path)
	}
	return w, nil
}

// readMgmtKey is the management key in the 0600 file at path, or env when
// path is empty. Its errors never echo the token, nor its length.
func readMgmtKey(path, env string) (string, error) {
	token, source := env, "CLIENT_MGMT_KEY"
	if path != "" {
		var err error
		if token, err = readKeyFile("-mgmt-key", path); err != nil {
			return "", err
		}
		source = "-mgmt-key " + path
	}
	if !register.IsMgmtKey(token) {
		return "", fmt.Errorf("%s holds no management key: one is mk- and 43 base64url characters, as the console shows it", source)
	}
	return token, nil
}

// registerHints says what to do after the account service's refusals a
// user can act on, by code.
var registerHints = map[string]string{
	"bad_code":        "the code is wrong or has expired: run register again for a new one",
	"account_closing": "the account is closing: pass another -account",
	"forbidden":       "your role does not let you register a key for that principal",
	"login_disabled":  "the account service does not offer this way of signing in",
	"missing_scope":   "the management key does not hold keys:create: make one that does in the console",
}

// typedCode asks on stderr, as verb, for the code mailed to address and
// reads the line the user types on stdin, trimmed.
func typedCode(verb, address string, stdin io.Reader, stderr io.Writer) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		fmt.Fprintf(stderr, "client: %s: a code was mailed to %s; type it and press Enter:\n", verb, address)
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if code := strings.TrimSpace(line); code != "" {
			return code, nil
		}
		if err == nil || errors.Is(err, io.EOF) {
			return "", errors.New("no code was typed")
		}
		return "", fmt.Errorf("read the code: %w", err)
	}
}
