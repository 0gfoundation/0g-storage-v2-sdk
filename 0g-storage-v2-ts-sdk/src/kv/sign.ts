import { sha256 } from "@noble/hashes/sha2.js";
import { getAddress, isAddress } from "ethers";
import { toHex } from "../datahash.js";
import { sign, type Domain } from "../relayauth.js";

// Signed is one call's four entries (kv-remote-access-design.md §4.3) and
// the signedAt they carry.
export interface Signed {
  headers: Record<string, string>;
  signedAt: bigint;
}

// KvSigner signs each call to a guarded KV instance with the caller's
// storage key (kv-remote-access-design.md §4): a KVCall statement naming
// the instance's operator address, the call's full gRPC path and the
// SHA-256 of its first message as sent, under the client's own domain,
// never one the instance names. signedAt is the signing clock: the local
// clock, corrected from the date of the last refusal of a stale statement.
// The key is a #private field, out of every log, inspect and JSON.
export class KvSigner {
  private skewMs = 0;
  readonly #key: Uint8Array;

  constructor(
    key: Uint8Array,
    readonly domain: Domain,
    readonly instance: string,
    private readonly now: () => number,
  ) {
    this.#key = key;
  }

  // sign makes the entries of a call to method whose first message is body.
  sign(method: string, body: Uint8Array): Signed {
    const signedAt = BigInt(Math.floor((this.now() + this.skewMs) / 1000));
    const bodyHash = sha256(body);
    const sig = sign(this.domain, { kind: "KVCall", instance: this.instance, method, bodyHash, signedAt }, this.#key);
    return {
      signedAt,
      headers: {
        "x-0g-signature": "0x" + toHex(sig),
        "x-0g-signed-at": signedAt.toString(),
        "x-0g-body-sha256": "0x" + toHex(bodyHash),
        "x-0g-instance": this.instance.toLowerCase(),
      },
    };
  }

  // correct sets the signing clock from date, a refusal's HTTP date, and
  // reports whether a call signed now would carry another signedAt than
  // signedAt: only then is a stale statement worth signing again.
  correct(date: string | null, signedAt: bigint): boolean {
    // Headers join a repeated date with ", ", which an HTTP date holds too:
    // the first is read.
    const at = Date.parse(/^[A-Za-z]{3}, \d{2} [A-Za-z]{3} \d{4} \d{2}:\d{2}:\d{2} GMT/.exec(date ?? "")?.[0] ?? "");
    if (Number.isNaN(at)) return false;
    this.skewMs = at - this.now();
    return BigInt(Math.floor((this.now() + this.skewMs) / 1000)) !== signedAt;
  }
}

// domainText spells a domain as an instance's x-0g-domain does:
// <chain id>:<StoragePayouts>.
export const domainText = (d: Domain): string => `${d.chainId}:${getAddress(d.verifyingContract)}`;

// sameDomain is whether an x-0g-domain value names d; one that does not
// parse names another.
export function sameDomain(text: string, d: Domain): boolean {
  const m = /^([0-9]{1,20}):(0x[0-9a-fA-F]{40})$/.exec(text.trim());
  return m !== null && BigInt(m[1]!) === d.chainId && isAddress(m[2]!.toLowerCase()) && getAddress(m[2]!.toLowerCase()) === getAddress(d.verifyingContract);
}
