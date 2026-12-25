import { TypedDataEncoder, Wallet, getBytes, hexlify } from "ethers";
import { describe, expect, it } from "vitest";
import { UsageError } from "../src/errors.js";
import {
  KV_TESTNET_DOMAIN,
  argsHash,
  kvKeySigner,
  ownerTypedData,
  readTypedData,
  signOwner,
  signRead,
  signUpload,
  type KvDomain,
  type KvSigner,
} from "../src/kv/auth.js";
import { KV_LABEL, accountBytes } from "../src/kv/keys.js";
import { typedData } from "../src/relayauth.js";
import { recoverSigner } from "./support/sigs.js";
import { hex, unhex, vector } from "./support/vectors.js";

type Args = Record<string, string | number | boolean | string[]>;
interface Signed {
  name: string;
  method: string;
  args: Args;
  args_hash: string;
  issued_at: string;
  struct_hash: string;
  digest: string;
  signature: string;
  signature_27: string;
}
interface KvAuthVectors {
  domain: { chain_id: string; verifying_contract: string; separator: string };
  key: string;
  signer: string;
  reads: (Signed & { stream: string; at: string })[];
  owners: (Signed & { owner: string })[];
}

const v = vector<KvAuthVectors>("testdata/conformance/kvauth.json");
const unhex0x = (s: string) => unhex(s.replace(/^0x/, ""));
const domain: KvDomain = { chainId: BigInt(v.domain.chain_id), verifyingContract: v.domain.verifying_contract };

// argsOf is the vector's arguments hashed by its method's argsHash.
function argsOf(method: string, a: Args): Uint8Array {
  switch (method) {
    case "Get":
      return argsHash.get(unhex0x(a.key as string));
    case "Scan":
      return argsHash.scan(
        unhex0x(a.from as string), unhex0x(a.to as string), unhex0x(a.prefix as string),
        a.limit as number, a.reverse as boolean, unhex0x(a.cursor as string),
      );
    case "Outcome":
      return argsHash.outcome(accountBytes(a.owner as string), BigInt(a.position as string));
    case "Stream":
      return argsHash.stream(accountBytes(a.owner as string));
    case "Status":
      return argsHash.status();
    case "Deletable":
      return argsHash.deletable(BigInt(a.from_position as string), a.limit as number);
    case "Forget":
      return argsHash.forget((a.positions as string[]).map(BigInt));
  }
  throw new Error(`no method ${method}`);
}

const readOf = (r: KvAuthVectors["reads"][number]) => ({
  method: r.method, stream: unhex0x(r.stream), argsHash: unhex0x(r.args_hash), at: BigInt(r.at), issuedAt: BigInt(r.issued_at),
});
const ownerOf = (o: KvAuthVectors["owners"][number]) => ({
  method: o.method, owner: accountBytes(o.owner), argsHash: unhex0x(o.args_hash), issuedAt: BigInt(o.issued_at),
});

// answering is a signer that answers sig, whatever it is asked to sign.
const answering = (sig: string): KvSigner => ({ getAddress: async () => v.signer, signTypedData: async () => sig });

describe("argsHash, against kvauth.json", () => {
  it("holds every method", () => {
    expect([...v.reads, ...v.owners].map((c) => c.method)).toEqual(
      expect.arrayContaining(["Get", "Scan", "Outcome", "Stream", "Status", "Deletable", "Forget"]),
    );
  });

  // TS-06: every argsHash vector is reproduced.
  it.each([...v.reads, ...v.owners].map((c) => [c.name, c] as const))("%s", (_n, c) => {
    expect("0x" + hex(argsOf(c.method, c.args))).toBe(c.args_hash);
  });

  it("refuses a byte string past a u16 length", () => {
    expect(() => argsHash.get(new Uint8Array(1 << 16))).toThrow(UsageError);
  });
});

describe("ZgKvRead and ZgKvOwner, against kvauth.json", () => {
  it("separates the KV domain", () => {
    const [d] = readTypedData(domain, readOf(v.reads[0]!));
    expect(TypedDataEncoder.hashDomain(d)).toBe(v.domain.separator);
  });

  // TS-06: every digest and signature is reproduced.
  it.each(v.reads.map((r) => [r.name, r] as const))("read %s", async (_n, r) => {
    const [d, types, value] = readTypedData(domain, readOf(r));
    expect(TypedDataEncoder.hashStruct("ZgKvRead", types, value)).toBe(r.struct_hash);
    expect(TypedDataEncoder.hash(d, types, value)).toBe(r.digest);
    expect("0x" + hex(await signRead(kvKeySigner(v.key), domain, readOf(r)))).toBe(r.signature);
  });

  it.each(v.owners.map((o) => [o.name, o] as const))("owner %s", async (_n, o) => {
    const [d, types, value] = ownerTypedData(domain, ownerOf(o));
    expect(TypedDataEncoder.hashStruct("ZgKvOwner", types, value)).toBe(o.struct_hash);
    expect(TypedDataEncoder.hash(d, types, value)).toBe(o.digest);
    expect("0x" + hex(await signOwner(kvKeySigner(v.key), domain, ownerOf(o)))).toBe(o.signature);
  });

  // TS-06: a wallet's V-27/28 signature passes through as 65 bytes: the node
  // accepts V in {0, 1, 27, 28} on reads.
  it("passes a wallet's signature through", async () => {
    const wallet = new Wallet("0x" + v.key);
    for (const r of v.reads) expect("0x" + hex(await signRead(wallet, domain, readOf(r)))).toBe(r.signature_27);
    for (const o of v.owners) expect("0x" + hex(await signOwner(wallet, domain, ownerOf(o)))).toBe(o.signature_27);
    const get = v.reads.find((r) => r.method === "Get")!;
    expect(get.signature_27.endsWith("1c")).toBe(true);
    const sig = await signRead(answering(get.signature_27), domain, readOf(get));
    expect(sig).toHaveLength(65);
    expect(sig[64]).toBe(0x1c);
  });

  it("refuses a signature that is not 65 bytes with V in {0, 1, 27, 28}", async () => {
    const r = readOf(v.reads[0]!);
    await expect(signRead(answering("0x" + "00".repeat(64)), domain, r)).rejects.toThrow(UsageError);
    await expect(signRead(answering("0x" + "00".repeat(64) + "02"), domain, r)).rejects.toThrow(UsageError);
  });
});


describe("kvKeySigner", () => {
  it("signs deterministically with V in {0, 1} and names the key's address", async () => {
    const s = kvKeySigner("0x" + v.key);
    expect((await s.getAddress()).toLowerCase()).toBe(v.signer);
    const r = v.reads[0]!;
    const sig = await signRead(s, domain, readOf(r));
    expect(sig[64]).toBeLessThanOrEqual(1);
    expect(recoverSigner(unhex0x(r.digest), sig)?.toLowerCase()).toBe(v.signer);
    expect(hex(await signRead(kvKeySigner(unhex(v.key)), domain, readOf(r)))).toBe(hex(sig));
  });

  it("refuses a key that is not 32 bytes of hex", () => {
    expect(() => kvKeySigner("0x1234")).toThrow(UsageError);
    expect(() => kvKeySigner("zz".repeat(32))).toThrow(UsageError);
  });
});

describe("KV_TESTNET_DOMAIN", () => {
  it("is the relayer's testnet chain and StoragePayouts", () => {
    expect(KV_TESTNET_DOMAIN).toEqual({ chainId: 16602n, verifyingContract: "0xcc1C3838D7E0DD987780fff7f28EAC7c70C5489b" });
  });
});

interface RelayCase { name: string; chain_id: number; verifying_contract: string; owner: string; label: string; data_hash: string; file_size: number; signed_at: number; signature: string }
const relay = vector<{ key: string; cases: RelayCase[] }>("testdata/conformance/relay.json");

describe("signUpload", () => {
  const c = relay.cases.find((x) => x.name === "upload-owner-labelled")!;
  const d: KvDomain = { chainId: BigInt(c.chain_id), verifyingContract: c.verifying_contract };
  const upload = (signedAt: bigint) => ({ owner: c.owner, dataHash: unhex0x(c.data_hash), size: BigInt(c.file_size), signedAt });

  // TS-07: the relayer's Upload statement, labelled zg-kv, naming the owner.
  it("signs relay.json's upload-owner-labelled with V 0 unchanged", async () => {
    expect(unhex0x(c.label)).toEqual(new TextEncoder().encode(KV_LABEL));
    expect(c.signature.endsWith("00")).toBe(true);
    expect("0x" + hex(await signUpload(kvKeySigner(relay.key), d, upload(BigInt(c.signed_at))))).toBe(c.signature);
  });

  // TS-07: a wallet's V of 27 or 28 becomes 0 or 1: the node and the
  // relayer accept V in {0, 1} only.
  it("brings a wallet's V 27 or 28 to 0 or 1", async () => {
    const wallet = new Wallet(relay.key);
    const seen = new Set<number>();
    for (let t = BigInt(c.signed_at); seen.size < 2; t++) {
      const raw = getBytes(await wallet.signTypedData(...typedData(d, { kind: "Upload", owner: c.owner, label: unhex0x(c.label), dataHash: unhex0x(c.data_hash), fileSize: 7n, signedAt: t })));
      const sig = await signUpload(wallet, d, upload(t));
      expect(sig).toHaveLength(65);
      expect(sig[64]).toBe(raw[64]! - 27);
      expect(hex(sig)).toBe(hex(await signUpload(kvKeySigner(relay.key), d, upload(t))));
      seen.add(raw[64]!);
    }
    const v28 = getBytes(c.signature);
    v28[64] = 28;
    const sig = await signUpload(answering(hexlify(v28)), d, upload(BigInt(c.signed_at)));
    expect(sig[64]).toBe(0x01);
  });
});
