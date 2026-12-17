import { describe, expect, it } from "vitest";
import { UsageError } from "../src/errors.js";
import {
  GRANT_ENCODED_LEN, GRANT_SIZE, MAX_GRANT_LIFE_SECS, decodeGrant, digest, encodeGrant, signGrant, type Domain, type Grant,
  type Statement,
} from "../src/relayauth.js";
import { recoverSigner } from "./support/sigs.js";
import { unhex, vector } from "./support/vectors.js";

interface GrantCase {
  name: string;
  encoded: string;
  object: boolean;
  hash: string;
  signed_at: number | bigint;
  expires_at: number | bigint;
  signature: string;
  verdict: "ok" | "invalid" | "expired" | "malformed";
  signer: string;
}
const relay = vector<{
  key: string;
  signer: string;
  cases: { name: string; chain_id: number; verifying_contract: string }[];
  grants: GrantCase[];
}>("testdata/conformance/relay.json");
const unhex0x = (s: string) => unhex(s.replace(/^0x/, ""));
const upload = relay.cases.find((c) => c.name === "upload")!;
const deployment: Domain = { chainId: BigInt(upload.chain_id), verifyingContract: upload.verifying_contract };
const key = unhex0x(relay.key);
const hash = new Uint8Array(32).fill(0x9f);

// statementOfGrant is what a grant's signature signs: a verifier's view,
// which the SDK has no use for (private-reads-design.md §6.1).
const statementOfGrant = (g: Grant): Statement =>
  g.object
    ? { kind: "ReadObject", objectId: g.hash, signedAt: g.signedAt, expiresAt: g.expiresAt }
    : { kind: "Read", dataHash: g.hash, signedAt: g.signedAt, expiresAt: g.expiresAt };
const grantOf = (object: boolean) => signGrant(deployment, { object, hash, signedAt: 1_762_000_000n, expiresAt: 1_762_086_400n }, key);

describe("a read grant", () => {
  it("encodes to 152 base64url characters of 114 bytes", () => {
    const g = grantOf(false);
    const s = encodeGrant(g);
    expect(s).toMatch(/^[A-Za-z0-9_-]{152}$/);
    const b = new Uint8Array(Buffer.from(s, "base64url"));
    expect(b).toHaveLength(114);
    expect(b[0]).toBe(1);
    expect(b.subarray(1, 33)).toEqual(hash);
    expect(Buffer.from(b.subarray(33, 41)).readBigUInt64BE()).toBe(1_762_000_000n);
    expect(Buffer.from(b.subarray(41, 49)).readBigUInt64BE()).toBe(1_762_086_400n);
    expect(b.subarray(49)).toEqual(g.signature);
    expect(b[113]).toBeLessThanOrEqual(1);
    expect(new Uint8Array(Buffer.from(encodeGrant(grantOf(true)), "base64url"))[0]).toBe(2);
    for (const object of [false, true]) {
      const h = grantOf(object);
      expect(recoverSigner(digest(deployment, statementOfGrant(h)), h.signature)).toBe(relay.signer);
    }
  });

  it("decodes what it encodes", () => {
    for (const object of [false, true]) {
      const g = grantOf(object);
      expect(decodeGrant(encodeGrant(g))).toEqual(g);
    }
  });

  it("decodeGrant is strict", () => {
    const s = encodeGrant(grantOf(false));
    const typed = (t: number) => {
      const b = Buffer.from(s, "base64url");
      b[0] = t;
      return b.toString("base64url");
    };
    for (const bad of ["", s.slice(1), s + "A", s.slice(0, -2) + "==", "+" + s.slice(1), "/" + s.slice(1), typed(0), typed(3)]) {
      expect(() => decodeGrant(bad), JSON.stringify(bad)).toThrow(UsageError);
    }
  });

  // A grant pasted from a terminal or a URL encoder (Review Focus 2).
  it("decodeGrant refuses pasted noise", () => {
    const s = encodeGrant(grantOf(false));
    for (const bad of [s + "\n", s + " ", " " + s, s + "%3D", s.slice(0, -1) + " ", s + "\r\n"]) {
      expect(() => decodeGrant(bad), JSON.stringify(bad)).toThrow(UsageError);
    }
  });

  it("the constants are the spec's", () => {
    expect(GRANT_SIZE).toBe(114);
    expect(GRANT_ENCODED_LEN).toBe(152);
    expect(MAX_GRANT_LIFE_SECS).toBe(604_800n);
  });
});

// Go's grant vectors (relay.json): the SDK refuses every malformed text,
// decodes and re-encodes every other to Go's fields and bytes, and signs the
// two the key signed byte for byte as Go does. Whether a grant is ok,
// invalid or expired is the layout's to judge; the SDK's view of its signer
// is test support's.
describe("a read grant, against Go's vectors", () => {
  const malformed = relay.grants.filter((c) => c.verdict === "malformed");
  const parsed = relay.grants.filter((c) => c.verdict !== "malformed");

  it("holds every verdict", () => {
    expect(new Set(relay.grants.map((c) => c.verdict))).toEqual(new Set(["ok", "invalid", "expired", "malformed"]));
  });

  it.each(malformed.map((c) => [c.name, c] as const))("%s is refused", (_name, c) => {
    expect(() => decodeGrant(c.encoded)).toThrow(UsageError);
  });

  it.each(parsed.map((c) => [c.name, c] as const))("%s decodes to Go's fields and re-encodes", (_name, c) => {
    const g = decodeGrant(c.encoded);
    expect(g).toEqual({
      object: c.object, hash: unhex0x(c.hash), signedAt: BigInt(c.signed_at), expiresAt: BigInt(c.expires_at), signature: unhex0x(c.signature),
    });
    expect(encodeGrant(g)).toBe(c.encoded);
    expect(recoverSigner(digest(deployment, statementOfGrant(g)), g.signature)).toBe(c.signer === "" ? undefined : c.signer);
  });

  it.each(["grant-read", "grant-read-object"])("%s is signed to Go's bytes", (name) => {
    const c = relay.grants.find((x) => x.name === name)!;
    const fields = { object: c.object, hash: unhex0x(c.hash), signedAt: BigInt(c.signed_at), expiresAt: BigInt(c.expires_at) };
    expect(encodeGrant(signGrant(deployment, fields, key))).toBe(c.encoded);
  });
});
