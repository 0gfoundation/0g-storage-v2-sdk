import { createHash } from "node:crypto";
import { concat, id, keccak256, toBeHex } from "ethers";
import { describe, expect, it } from "vitest";
import { digest, separator, sign, structHash, type Domain, type Statement } from "../src/relayauth.js";
import { recoverSigner } from "./support/sigs.js";
import { hex, unhex, vector } from "./support/vectors.js";

interface RelayCase {
  name: string;
  chain_id: number;
  verifying_contract: string;
  kind: Statement["kind"];
  data_hash: string;
  file_size: number | bigint;
  instance: string;
  method: string;
  body_hash: string;
  body?: string;
  signed_at: number | bigint;
  expires_at?: number | bigint;
  separator: string;
  struct_hash: string;
  digest: string;
  signature: string;
  verdict: { ok: boolean; signer?: string };
}
const relay = vector<{ key: string; signer: string; cases: RelayCase[] }>("testdata/conformance/relay.json");

const unhex0x = (s: string) => unhex(s.replace(/^0x/, ""));
const domainOf = (c: RelayCase): Domain => ({ chainId: BigInt(c.chain_id), verifyingContract: c.verifying_contract });
function statementOf(c: RelayCase): Statement {
  switch (c.kind) {
    case "Upload":
      return { kind: "Upload", dataHash: unhex0x(c.data_hash), fileSize: BigInt(c.file_size), signedAt: BigInt(c.signed_at) };
    case "Standing":
    case "List":
      return { kind: c.kind, signedAt: BigInt(c.signed_at) };
    case "KVCall":
      return { kind: "KVCall", instance: c.instance, method: c.method, bodyHash: unhex0x(c.body_hash), signedAt: BigInt(c.signed_at) };
    case "Read":
      return { kind: "Read", dataHash: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at), expiresAt: BigInt(c.expires_at ?? 0) };
    case "ReadObject":
      return { kind: "ReadObject", objectId: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at), expiresAt: BigInt(c.expires_at ?? 0) };
    default:
      return { kind: c.kind, dataHash: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at) };
  }
}

// The statements the vectors' key signed as they stand: every case
// recovering to it but the high-S twin, which it never signs.
const SIGNED = [
  "upload", "delete", "hot-download", "standing", "list", "empty-file", "widest-values",
  "kv-status", "kv-drop-stream", "kv-commit-header", "kv-widest-signed-at",
  "publish", "publish-object", "unpublish", "end-read-grants", "read", "read-object",
];

describe("relay statements, against Go's vectors", () => {
  it("holds the cases Go's tests pin", () => {
    expect(relay.cases.map((c) => c.name)).toEqual(
      expect.arrayContaining([
        ...SIGNED, "high-s", "recovery-id-27", "delete-verified-as-hot-download", "list-verified-as-standing",
        "kv-high-s", "kv-recovery-id-2", "kv-recovery-id-3", "kv-call-verified-as-delete", "delete-verified-as-kv-call",
        "kv-verified-for-another-method", "kv-verified-for-another-instance",
      ]),
    );
  });

  // A signature over one content statement, checked as another, recovers
  // someone else: every ordered pair of the eight kinds that name content.
  it("holds every cross pair of the eight content kinds", () => {
    const kinds = ["delete", "hot-download", "publish", "publish-object", "unpublish", "end-read-grants", "read", "read-object"];
    for (const a of kinds) {
      for (const b of kinds.filter((k) => k !== a)) {
        const c = relay.cases.find((x) => x.name === `${a}-verified-as-${b}`);
        expect(c, `${a}-verified-as-${b}`).toBeDefined();
        expect(recoverSigner(digest(domainOf(c!), statementOf(c!)), unhex0x(c!.signature))).not.toBe(relay.signer);
      }
    }
  });

  it.each(relay.cases.filter((c) => c.kind === "KVCall").map((c) => [c.name, c] as const))("%s binds the SHA-256 of its body", (_name, c) => {
    expect(c.body).toBeDefined();
    expect("0x" + createHash("sha256").update(unhex0x(c.body!)).digest("hex")).toBe(c.body_hash);
  });

  it.each(relay.cases.map((c) => [c.name, c] as const))("%s hashes as Go hashes it", (_name, c) => {
    expect("0x" + hex(separator(domainOf(c)))).toBe(c.separator);
    expect("0x" + hex(structHash(statementOf(c)))).toBe(c.struct_hash);
    expect("0x" + hex(digest(domainOf(c), statementOf(c)))).toBe(c.digest);
  });

  it.each(relay.cases.filter((c) => SIGNED.includes(c.name)).map((c) => [c.name, c] as const))("%s is signed to Go's bytes", (_name, c) => {
    expect("0x" + hex(sign(domainOf(c), statementOf(c), unhex0x(relay.key)))).toBe(c.signature);
  });

  it.each(relay.cases.map((c) => [c.name, c] as const))("%s reaches its verdict", (_name, c) => {
    const signer = recoverSigner(digest(domainOf(c), statementOf(c)), unhex0x(c.signature));
    expect(signer).toBe(c.verdict.ok ? c.verdict.signer : undefined);
  });
});

describe("a HotDownload", () => {
  // It has a Delete's fields, so only its type hash tells it apart: a
  // Delete's signature never recovers its signer as a HotDownload.
  it("is hashed under its own type, never as a Delete", () => {
    const c = relay.cases.find((x) => x.name === "delete")!;
    const del = statementOf(c);
    const hot: Statement = { kind: "HotDownload", dataHash: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at) };
    expect(hex(structHash(hot))).not.toBe(hex(structHash(del)));
    const sig = sign(domainOf(c), del, unhex0x(relay.key));
    expect(recoverSigner(digest(domainOf(c), hot), sig)).not.toBe(relay.signer);
    expect(recoverSigner(digest(domainOf(c), hot), sign(domainOf(c), hot, unhex0x(relay.key)))).toBe(relay.signer);
  });
});

describe("a Standing and a List", () => {
  // Neither names content: each hashes its type and signedAt alone, as Go's
  // relayauth does, so only the type hash tells the two apart.
  it("hashes keccak256(typeHash ‖ signedAt)", () => {
    for (const kind of ["Standing", "List"] as const) {
      const want = keccak256(concat([id(`${kind}(uint64 signedAt)`), toBeHex(1_762_002_700n, 32)]));
      expect("0x" + hex(structHash({ kind, signedAt: 1_762_002_700n }))).toBe(want);
    }
  });

  it("recovers its signer as itself alone, never as the other", () => {
    const d = domainOf(relay.cases.find((x) => x.name === "upload")!);
    const key = unhex0x(relay.key);
    const standing: Statement = { kind: "Standing", signedAt: 9n };
    const list: Statement = { kind: "List", signedAt: 9n };
    expect(recoverSigner(digest(d, standing), sign(d, standing, key))).toBe(relay.signer);
    expect(recoverSigner(digest(d, list), sign(d, list, key))).toBe(relay.signer);
    expect(recoverSigner(digest(d, standing), sign(d, list, key))).not.toBe(relay.signer);
    expect(recoverSigner(digest(d, list), sign(d, standing, key))).not.toBe(relay.signer);
  });
});

describe("sign", () => {
  it("puts V last, in {0, 1}, and recovers to the key's address", () => {
    const c = relay.cases.find((x) => x.name === "upload")!;
    const sig = sign(domainOf(c), statementOf(c), unhex0x(relay.key));
    expect(sig).toHaveLength(65);
    expect(sig[64]).toBeLessThanOrEqual(1);
    expect(recoverSigner(digest(domainOf(c), statementOf(c)), sig)).toBe(relay.signer);
  });
});

describe("the visibility statements", () => {
  // Each has a Delete's fields and its own type: keccak256(typeHash ‖
  // dataHash ‖ signedAt), as Go's relayauth hashes it
  // (private-reads-design.md §8.4).
  const VISIBILITY = ["Publish", "PublishObject", "Unpublish", "EndReadGrants"] as const;

  it("hashes keccak256(typeHash ‖ dataHash ‖ signedAt) under its own type", () => {
    const h = new Uint8Array(32).fill(0x9f);
    for (const kind of VISIBILITY) {
      const want = keccak256(concat([id(`${kind}(bytes32 dataHash,uint64 signedAt)`), h, toBeHex(1_762_000_000n, 32)]));
      expect("0x" + hex(structHash({ kind, dataHash: h, signedAt: 1_762_000_000n }))).toBe(want);
    }
  });

  it("recovers its signer as itself alone", () => {
    const d = domainOf(relay.cases.find((x) => x.name === "upload")!);
    const key = unhex0x(relay.key);
    const h = new Uint8Array(32).fill(0x9f);
    for (const kind of VISIBILITY) {
      const sig = sign(d, { kind, dataHash: h, signedAt: 9n }, key);
      for (const other of [...VISIBILITY, "Delete"] as const) {
        const got = recoverSigner(digest(d, { kind: other, dataHash: h, signedAt: 9n }), sig);
        if (other === kind) expect(got).toBe(relay.signer);
        else expect(got).not.toBe(relay.signer);
      }
    }
  });
});

describe("the grant statements", () => {
  // A Read names a file's data hash, a ReadObject an object id; each binds
  // its expiry after signedAt (private-reads-design.md §6.1).
  const h = new Uint8Array(32).fill(0x9f);

  it("a grant statement hashes keccak256(typeHash ‖ hash ‖ signedAt ‖ expiresAt)", () => {
    const tail = [h, toBeHex(1_762_000_000n, 32), toBeHex(1_762_086_400n, 32)];
    const read = keccak256(concat([id("Read(bytes32 dataHash,uint64 signedAt,uint64 expiresAt)"), ...tail]));
    const object = keccak256(concat([id("ReadObject(bytes32 objectId,uint64 signedAt,uint64 expiresAt)"), ...tail]));
    expect("0x" + hex(structHash({ kind: "Read", dataHash: h, signedAt: 1_762_000_000n, expiresAt: 1_762_086_400n }))).toBe(read);
    expect("0x" + hex(structHash({ kind: "ReadObject", objectId: h, signedAt: 1_762_000_000n, expiresAt: 1_762_086_400n }))).toBe(object);
  });

  it("a Read is never a ReadObject", () => {
    const d = domainOf(relay.cases.find((x) => x.name === "upload")!);
    const key = unhex0x(relay.key);
    const read: Statement = { kind: "Read", dataHash: h, signedAt: 9n, expiresAt: 10n };
    const sig = sign(d, read, key);
    expect(recoverSigner(digest(d, read), sig)).toBe(relay.signer);
    expect(recoverSigner(digest(d, { kind: "ReadObject", objectId: h, signedAt: 9n, expiresAt: 10n }), sig)).not.toBe(relay.signer);
    expect(recoverSigner(digest(d, { kind: "Delete", dataHash: h, signedAt: 9n }), sig)).not.toBe(relay.signer);
  });
});
