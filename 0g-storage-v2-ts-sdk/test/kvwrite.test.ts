import { Code, ConnectError } from "@connectrpc/connect";
import { hexlify, verifyTypedData } from "ethers";
import { afterEach, describe, expect, it } from "vitest";
import { Leaves } from "../src/datahash.js";
import { OutcomeKind, Reason, WriteVerdict, type OutcomeRequest, type WriteHeader } from "../src/gen/kvinstance/v1/instance_pb.js";
import { KV_TESTNET_DOMAIN, kvKeySigner } from "../src/kv/auth.js";
import { KvClient, type KvStorage, type KvStream } from "../src/kv/client.js";
import { KvRefused } from "../src/kv/errors.js";
import { accountBytes } from "../src/kv/keys.js";
import { KV_BLIND, KV_MAX_PART_SIZE } from "../src/kv/limits.js";
import { encodeRecord } from "../src/kv/record.js";
import { __setNonce } from "../src/kv/txn.js";
import { typedData } from "../src/relayauth.js";
import { BREAK, FakeKvNode, type KvHandlers } from "./support/kvnode.js";

const signer = kvKeySigner("11".repeat(32));
const OWNER = "01938a8e-0000-7000-8000-00000000000a";
const te = new TextEncoder();
const closers: (() => unknown)[] = [];
afterEach(async () => { for (const c of closers.splice(0).reverse()) await c(); });

// client is a KvClient of a fake node answering h, writing directly
// through storage when given, and the fake.
async function client(h: KvHandlers, storage?: KvStorage): Promise<{ c: KvClient; node: FakeKvNode; s: KvStream }> {
  const node = new FakeKvNode(h);
  await node.start();
  closers.push(() => node.close());
  const c = await KvClient.connect({ node: node.endpoint, signer, insecureTransport: true, ...(storage && { storage }) });
  closers.push(() => c.close());
  return { c, node, s: c.stream(OWNER, "s") };
}

// fixNonce makes every record's nonce {1, 0, …} until the test ends.
function fixNonce(): Uint8Array {
  const n = new Uint8Array(16);
  n[0] = 1;
  closers.push(__setNonce(() => n.slice()));
  return n;
}

// putRecord is the bytes of a put of key = value on s with nonce.
const putRecord = (s: KvStream, nonce: Uint8Array, key: string, value: Uint8Array) =>
  encodeRecord({ nonce, stream: s.id, snapshot: KV_BLIND, reads: [], writes: [{ kind: "put", key: te.encode(key), value }], ops: [] });

// verdict is a write handler answering r.
const verdict = (r: { verdict: WriteVerdict; position?: bigint; reason?: Reason; entryIndex?: number }) => () => r;

// committedAt answers every outcome committed at applied.
const committedAt = (applied: bigint) => () => ({ kind: OutcomeKind.COMMITTED, applied });

// refusal is what put threw, which must be a KvRefused.
async function refusal(p: Promise<unknown>): Promise<KvRefused> {
  const e = await p.then(() => undefined, (err: unknown) => err);
  expect(e).toBeInstanceOf(KvRefused);
  return e as KvRefused;
}

// TS-13: as GO-15, through the node.
describe("put through the node", () => {
  it("streams the record in parts of 1 MiB", async () => {
    const nonce = fixNonce();
    const { c, node, s } = await client({ write: verdict({ verdict: WriteVerdict.REFUSED }) });
    const value = new Uint8Array(5 << 19).fill(1); // a record over 2 MiB
    await refusal(c.put(s, "k", value));
    const rec = putRecord(s, nonce, "k", value);
    // Buffer's equals: toEqual walks 2.5 MiB a byte at a time.
    expect(node.records).toHaveLength(1);
    expect(Buffer.from(node.records[0]!).equals(rec)).toBe(true);
    expect(node.partSizes).toEqual([[KV_MAX_PART_SIZE, KV_MAX_PART_SIZE, rec.length - 2 * KV_MAX_PART_SIZE]]);
  });

  it.each([["", OWNER], [", whatever the case of the stream's owner text", OWNER.toUpperCase()]])("signs the relayer Upload statement over the record's data hash at the node's chunk size%s", async (_, owner) => {
    const { c, node, s: made } = await client({ write: verdict({ verdict: WriteVerdict.REFUSED }) });
    const s = { ...made, owner };
    await refusal(c.put(s, "k", new Uint8Array(5 << 19).fill(1)));
    const rec = node.records[0]!;
    const h = node.calls("write")[0] as WriteHeader;
    const l = new Leaves(4096n);
    l.add(rec);
    const dataHash = l.sum(BigInt(rec.length));
    expect(h.owner).toEqual(accountBytes(OWNER));
    expect(h.size).toBe(BigInt(rec.length));
    expect(h.dataHash).toEqual(dataHash);
    expect(Math.abs(Number(BigInt(Math.floor(Date.now() / 1000)) - h.signedAt))).toBeLessThanOrEqual(5);
    const st = { kind: "Upload" as const, owner: OWNER, label: te.encode("zg-kv"), dataHash, fileSize: BigInt(rec.length), signedAt: h.signedAt };
    expect(h.signature[64]).toBeLessThanOrEqual(1);
    expect(verifyTypedData(...typedData(KV_TESTNET_DOMAIN, st), hexlify(h.signature))).toBe(await signer.getAddress());
  });

  it("asks the node's params at connect alone", async () => {
    const { c, node, s } = await client({ write: verdict({ verdict: WriteVerdict.REFUSED }) });
    for (let i = 0; i < 3; i++) await refusal(c.put(s, "k", "v"));
    expect(node.calls("write")).toHaveLength(3);
    expect(node.calls("params")).toHaveLength(1);
  });
});

// TS-13: as GO-16, the node's verdicts.
describe("put's write verdicts", () => {
  it("asks the outcome at the position the node uploaded the record at", async () => {
    const { c, node, s } = await client({ write: verdict({ verdict: WriteVerdict.UPLOADED, position: 100n }), outcome: committedAt(101n) });
    expect(await c.put(s, "k", "v")).toEqual({ position: 100n, outcome: { kind: "committed", applied: 101n } });
    expect((node.calls("outcome") as OutcomeRequest[]).map((r) => r.position)).toEqual([100n]);
  });

  it.each([
    [Reason.FORMAT, "invalid", "format"],
    [Reason.STREAM_ID, "invalid", "stream_id"],
    [Reason.STREAM_EXISTS, "invalid", "stream_exists"],
    [Reason.OWNER_TARGET, "invalid", "owner_target"],
    [Reason.NOT_OWNER, "denied", "not_owner"],
    [Reason.NO_WRITE, "denied", "no_write"],
    [Reason.NO_READ, "denied", "no_read"],
    [Reason.NO_ADMIN, "denied", "no_admin"],
  ])("reports an INVALID pre-check with reason %i as replay would store it: %s %s", async (reason, kind, name) => {
    const { c, node, s } = await client({ write: verdict({ verdict: WriteVerdict.INVALID, reason, entryIndex: 3 }) });
    const e = await refusal(c.put(s, "k", "v"));
    expect([e.kind, e.reason, e.entryIndex, e.position]).toEqual([kind, name, 3, 0n]);
    expect(node.calls("outcome")).toHaveLength(0);
  });

  it("reports a REFUSED pre-check with no reason", async () => {
    const { c, node, s } = await client({ write: verdict({ verdict: WriteVerdict.REFUSED }) });
    const e = await refusal(c.put(s, "k", "v"));
    expect([e.kind, e.reason, e.entryIndex, e.position]).toEqual(["refused", undefined, undefined, 0n]);
    expect(node.calls("outcome")).toHaveLength(0);
  });

  it("rethrows the node's gRPC error, the relayer's missing upload grant", async () => {
    const { c, node, s } = await client({ write: () => { throw new ConnectError("no upload grant", Code.PermissionDenied); } });
    const e = await c.put(s, "k", "v").catch((err: unknown) => err);
    expect(e).toBeInstanceOf(ConnectError);
    expect((e as ConnectError).code).toBe(Code.PermissionDenied);
    expect(node.calls("write")).toHaveLength(1);
  });

  // The record may exist, so it is never sent again.
  it("throws a broken write after one write, asking no outcome", async () => {
    const { c, node, s } = await client({ write: () => BREAK, outcome: committedAt(101n) });
    const e = await c.put(s, "k", "v").catch((err: unknown) => err);
    expect(e).toBeInstanceOf(Error);
    expect(e).not.toBeInstanceOf(KvRefused);
    expect(node.calls("write")).toHaveLength(1);
    expect(node.calls("outcome")).toHaveLength(0);
  });
});

// TS-14: as GO-17, a direct write.
describe("put through the caller's storage", () => {
  // fakeStorage uploads as upload does, and refuses every delete.
  const fakeStorage = (upload: KvStorage["upload"]): KvStorage => ({ upload, delete: () => Promise.reject(new Error("no delete")) });

  it("uploads the record for the owner under zg-kv, at file id − 1, with no Write", async () => {
    const nonce = fixNonce();
    const uploads: [unknown, unknown][] = [];
    const storage = fakeStorage(async (src, opts) => {
      uploads.push([src, opts]);
      return { fileId: 101n, dataHash: "", dedup: false };
    });
    const { c, node, s } = await client({ outcome: committedAt(101n) }, storage);
    expect(await c.put(s, "k", "v")).toEqual({ position: 100n, outcome: { kind: "committed", applied: 101n } });
    expect(uploads).toEqual([[putRecord(s, nonce, "k", te.encode("v")), { owner: OWNER, label: "zg-kv" }]]);
    expect(node.calls("write")).toHaveLength(0);
    expect((node.calls("outcome") as OutcomeRequest[]).map((r) => r.position)).toEqual([100n]);
  });

  it("names the owner as lowercase UUID text, whatever the stream holds", async () => {
    const owners: unknown[] = [];
    const storage = fakeStorage(async (_, opts) => {
      owners.push(opts?.owner);
      return { fileId: 101n, dataHash: "", dedup: false };
    });
    const { c, s } = await client({ outcome: committedAt(101n) }, storage);
    await c.put({ ...s, owner: OWNER.toUpperCase() }, "k", "v");
    expect(owners).toEqual([OWNER]);
  });

  it("rethrows a thrown upload, asking no outcome", async () => {
    const lost = new Error("upload lost");
    const { c, node, s } = await client({ outcome: committedAt(101n) }, fakeStorage(() => Promise.reject(lost)));
    await expect(c.put(s, "k", "v")).rejects.toBe(lost);
    expect(node.calls("write")).toHaveLength(0);
    expect(node.calls("outcome")).toHaveLength(0);
  });
});
