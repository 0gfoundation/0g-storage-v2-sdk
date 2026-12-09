package account

import (
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// SignInStatement is the statement line of the sign-in message a client asks
// a wallet to sign before it registers a storage key.
const SignInStatement = "Sign in to the 0G account service to register a storage key."

// RegistrationMessage is what a key signs to be registered as principalID's
// key in accountID, with a nonce the account service issued: its form is the
// service's own (keys.RegistrationMessage at 49551b2f).
func RegistrationMessage(accountID, principalID, nonce string) string {
	return "0G account key\naccount: " + accountID + "\nprincipal: " + principalID + "\nnonce: " + nonce
}

// SignInMessage is the EIP-4361 message a wallet signs to sign in: domain
// (host[:port]), the address in EIP-55, SignInStatement, uri, Version 1,
// chainID, nonce, and issuedAt in UTC whole seconds; no optional field, no
// trailing newline. The account service reads this form strictly.
func SignInMessage(domain string, addr common.Address, uri string, chainID uint64, nonce string, issuedAt time.Time) string {
	return domain + " wants you to sign in with your Ethereum account:\n" +
		addr.Hex() + "\n\n" +
		SignInStatement + "\n\n" +
		"URI: " + uri + "\n" +
		"Version: 1\n" +
		"Chain ID: " + strconv.FormatUint(chainID, 10) + "\n" +
		"Nonce: " + nonce + "\n" +
		"Issued At: " + issuedAt.UTC().Truncate(time.Second).Format(time.RFC3339)
}
