import { getAddress } from "ethers";

// SIGN_IN_STATEMENT is the statement line of the sign-in message a client
// asks a wallet to sign before it registers a storage key.
export const SIGN_IN_STATEMENT = "Sign in to the 0G account service to register a storage key.";

// registrationMessage is what a key signs to be registered as principalId's
// key in accountId, with a nonce the account service issued: the service's
// own form, as Go's account.RegistrationMessage writes it.
export function registrationMessage(accountId: string, principalId: string, nonce: string): string {
  return `0G account key\naccount: ${accountId}\nprincipal: ${principalId}\nnonce: ${nonce}`;
}

// signInMessage is the EIP-4361 message a wallet signs to sign in, as Go's
// account.SignInMessage writes it: domain (host[:port]), the address (in any
// case) written EIP-55, SIGN_IN_STATEMENT, uri, Version 1, chainId, nonce,
// and issuedAt in UTC whole seconds; no optional field, no trailing newline.
// The account service reads this form strictly.
export function signInMessage(domain: string, address: string, uri: string, chainId: number, nonce: string, issuedAt: Date): string {
  const issued = issuedAt.toISOString().replace(/\.\d{3}Z$/, "Z");
  return (
    `${domain} wants you to sign in with your Ethereum account:\n` +
    `${getAddress(address)}\n\n` +
    `${SIGN_IN_STATEMENT}\n\n` +
    `URI: ${uri}\n` +
    `Version: 1\n` +
    `Chain ID: ${chainId}\n` +
    `Nonce: ${nonce}\n` +
    `Issued At: ${issued}`
  );
}
