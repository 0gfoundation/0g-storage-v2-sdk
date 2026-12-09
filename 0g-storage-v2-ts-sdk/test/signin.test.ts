import { Wallet } from "ethers";
import { describe, expect, it } from "vitest";
import { registrationMessage, SIGN_IN_STATEMENT, signInMessage } from "../src/signin.js";
import { vector } from "./support/vectors.js";

// The shape of 0g-storage-common's accounts.json, which the Go generator writes.
interface Accounts {
  key: string;
  address: string;
  registration: { account: string; principal: string; nonce: string; message: string; signature: string }[];
  signin: { domain: string; uri: string; chain_id: number; nonce: string; issued_at: number; message: string; signature: string }[];
}
const accounts = vector<Accounts>("testdata/conformance/accounts.json");

describe("the account messages", () => {
  const wallet = new Wallet(accounts.key);

  it("builds the registration message the service checks", async () => {
    for (const r of accounts.registration) {
      const message = registrationMessage(r.account, r.principal, r.nonce);
      expect(message).toBe(r.message);
      expect(await wallet.signMessage(message)).toBe(r.signature);
    }
  });

  it("builds the sign-in message as the service reads it", async () => {
    expect(SIGN_IN_STATEMENT).toBe("Sign in to the 0G account service to register a storage key.");
    for (const s of accounts.signin) {
      // A lowercase address and a half second past issued_at: the message
      // writes the address in EIP-55 and the time in whole seconds.
      const issuedAt = new Date(s.issued_at * 1000 + 500);
      const message = signInMessage(s.domain, accounts.address.toLowerCase(), s.uri, s.chain_id, s.nonce, issuedAt);
      expect(message).toBe(s.message);
      expect(await wallet.signMessage(message)).toBe(s.signature);
    }
  });
});
