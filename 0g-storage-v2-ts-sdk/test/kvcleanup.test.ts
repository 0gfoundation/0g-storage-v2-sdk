import { TypedDataEncoder, getBytes } from "ethers";
import { afterEach, describe, expect, it } from "vitest";
import { NoSuchFileError, StorageError, UsageError } from "../src/errors.js";
import type { DeletableRequest, ForgetRequest } from "../src/gen/kvinstance/v1/instance_pb.js";
import { argsHash, KV_TESTNET_DOMAIN, kvKeySigner, ownerTypedData } from "../src/kv/auth.js";
import { KvClient, type KvStorage } from "../src/kv/client.js";
import { accountBytes } from "../src/kv/keys.js";
import { addressOf } from "../src/auth/binding.js";
import { StorageClient } from "../src/client.js";
import { FakeKvNode, type KvHandlers } from "./support/kvnode.js";
import { FakeRelayer } from "./support/relayer.js";
import { recoverSigner } from "./support/sigs.js";
import { unhex } from "./support/vectors.js";

const signer = kvKeySigner("11".repeat(32));
const OWNER = "01938a8e-0000-7000-8000-00000000000a";
const closers: (() => unknown)[] = [];
afterEach(async () => { for (const c of closers.splice(0).reverse()) await c(); });

// h is the data hash of the record at position p: 32 bytes, the first two
// p's.
function h(p: bigint): Uint8Array {
  const b = new Uint8Array(32);
  new DataView(b.buffer).setUint16(0, Number(p));
  return b;
}
const hex = (b: Uint8Array) => Buffer.from(b).toString("hex");

type DeleteCall = [string, { label?: unknown; expectedFileId?: bigint }];

// FakeStorage records each delete and answers it by its data hash: fail
// throws its error for a hash, else the delete succeeds.
class FakeStorage {
  readonly deletes: DeleteCall[] = [];
  fail = new Map<string, Error>();
  storage(): KvStorage {
    return {
      upload: () => Promise.reject(new Error("no upload in cleanup")),
      delete: async (dataHash, opts = {}) => {
        this.deletes.push([dataHash as string, opts]);
        const e = this.fail.get(dataHash as string);
        if (e) throw e;
        return { dataHash: dataHash as string } as never;
      },
    };
  }
}

// lists answers deletable with the entries at ps, in one page.
const lists = (...ps: bigint[]) => () => ({ entries: ps.map((position) => ({ position, dataHash: h(position) })) });

// client is a KvClient of a fake node answering h, with storage when
// given, and the fake. Forget is answered ok unless h says otherwise.
async function client(hs: KvHandlers, storage?: KvStorage): Promise<{ c: KvClient; node: FakeKvNode }> {
  const node = new FakeKvNode({ forget: () => ({}), ...hs });
  await node.start();
  closers.push(() => node.close());
  const c = await KvClient.connect({ node: node.endpoint, signer, insecureTransport: true, ...(storage && { storage }) });
  closers.push(() => c.close());
  return { c, node };
}

// forgotten is the positions of each Forget the node took.
const forgotten = (node: FakeKvNode) => (node.calls("forget") as ForgetRequest[]).map((r) => r.positions);

// TS-19: as GO-25 to GO-28.
describe("cleanup", () => {
  it("deletes each deletable record with its expected file id, in order, then forgets them", async () => {
    const fs = new FakeStorage();
    const { c, node } = await client({ deletable: lists(100n, 200n) }, fs.storage());
    expect(await c.cleanup(OWNER)).toBe(2);
    expect(fs.deletes).toEqual([[hex(h(100n)), { label: "zg-kv", expectedFileId: 101n }], [hex(h(200n)), { label: "zg-kv", expectedFileId: 201n }]]);
    expect(forgotten(node)).toEqual([[100n, 200n]]);
    const f = node.calls("forget")[0] as ForgetRequest;
    expect(f.owner).toEqual(accountBytes(OWNER));
    const t = ownerTypedData(KV_TESTNET_DOMAIN, { method: "Forget", owner: accountBytes(OWNER), argsHash: argsHash.forget([100n, 200n]), issuedAt: f.auth!.issuedAt });
    expect(recoverSigner(getBytes(TypedDataEncoder.hash(...t)), f.auth!.signature)).toBe(await signer.getAddress());
  });

  it("counts a file storage no longer has as deleted, and forgets it", async () => {
    const fs = new FakeStorage();
    fs.fail.set(hex(h(100n)), new NoSuchFileError("no such file"));
    const { c, node } = await client({ deletable: lists(100n, 200n) }, fs.storage());
    expect(await c.cleanup(OWNER)).toBe(2);
    expect(forgotten(node)).toEqual([[100n, 200n]]);
  });

  it("stops at any other failed delete, forgetting only what went; the next run deletes the rest", async () => {
    const fs = new FakeStorage();
    const boom = new StorageError("relayer down");
    fs.fail.set(hex(h(200n)), boom);
    const { c, node } = await client({ deletable: lists(100n, 200n, 300n) }, fs.storage());
    await expect(c.cleanup(OWNER)).rejects.toBe(boom);
    expect(fs.deletes.map(([d]) => d)).toEqual([hex(h(100n)), hex(h(200n))]);
    expect(forgotten(node)).toEqual([[100n]]);

    fs.fail.clear();
    node.handlers.deletable = lists(200n, 300n);
    expect(await c.cleanup(OWNER)).toBe(2);
    expect(fs.deletes.slice(2)).toEqual([[hex(h(200n)), { label: "zg-kv", expectedFileId: 201n }], [hex(h(300n)), { label: "zg-kv", expectedFileId: 301n }]]);
    expect(forgotten(node)).toEqual([[100n], [200n, 300n]]);
  });

  it("forgets nothing when the first delete fails", async () => {
    const fs = new FakeStorage();
    fs.fail.set(hex(h(100n)), new StorageError("relayer down"));
    const { c, node } = await client({ deletable: lists(100n) }, fs.storage());
    await expect(c.cleanup(OWNER)).rejects.toThrow("relayer down");
    expect(node.calls("forget")).toHaveLength(0);
  });

  it("stops deleting when the caller aborts", async () => {
    const fs = new FakeStorage();
    const ac = new AbortController();
    const storage = fs.storage();
    const del = storage.delete;
    storage.delete = async (...a) => { const r = await del(...a); ac.abort(); return r; };
    const { c } = await client({ deletable: lists(100n, 200n) }, storage);
    await expect(c.cleanup(OWNER, { signal: ac.signal })).rejects.toThrow();
    expect(fs.deletes).toHaveLength(1);
  });

  it("needs storage: a UsageError before any call", async () => {
    const { c, node } = await client({ deletable: lists(100n) });
    await expect(c.cleanup(OWNER)).rejects.toThrow(UsageError);
    expect(node.calls("deletable")).toHaveLength(0);
  });

  it("pages: deletes and forgets each page, the next asked from the last position + 1", async () => {
    const fs = new FakeStorage();
    const { c, node } = await client({
      deletable: (req) => req.fromPosition === 0n
        ? { entries: Array.from({ length: 1000 }, (_, i) => ({ position: BigInt(i), dataHash: h(BigInt(i)) })), more: true }
        : { entries: [{ position: 5000n, dataHash: h(5000n) }] },
    }, fs.storage());
    expect(await c.cleanup(OWNER)).toBe(1001);
    expect((node.calls("deletable") as DeletableRequest[]).map((r) => r.fromPosition)).toEqual([0n, 1000n]);
    expect(forgotten(node).map((p) => p.length)).toEqual([1000, 1]);
    expect(fs.deletes.at(-1)).toEqual([hex(h(5000n)), { label: "zg-kv", expectedFileId: 5001n }]);
  });

  // A StorageClient through relayer (base), its key the owner's.
  async function relayed(fake: FakeRelayer, base: string): Promise<StorageClient> {
    const key = unhex("55".repeat(32));
    const sdk = await StorageClient.connect({ userKey: hex(key), layout: "127.0.0.1:1", serviceAddress: addressOf(key), relayer: base, chainId: 16602, storagePayouts: fake.domain.verifyingContract });
    closers.push(() => sdk.close());
    return sdk;
  }

  it("through a relayer, counts only the relayer's NotFound answer to the delete as gone", async () => {
    const fake = new FakeRelayer();
    const url = await fake.start();
    closers.push(() => fake.close());
    const { c, node } = await client({ deletable: lists(100n) }, await relayed(fake, url));
    expect(await c.cleanup(OWNER)).toBe(1);
    expect(fake.calls).toEqual(["delete"]);
    expect(forgotten(node)).toEqual([[100n]]);
  });

  it.each([
    ["a plain-text 404 to every route", /.*/, "", UsageError],
    ["a plain-text 404 to the delete", /^DELETE /, "", StorageError],
    ["a relayer's 404 to /v1/info, at another path", undefined, "/elsewhere", UsageError],
  ])("through a relayer, deletes and forgets nothing on %s", async (_, plain404, path, kind) => {
    const fake = new FakeRelayer();
    const url = await fake.start();
    closers.push(() => fake.close());
    fake.plain404 = plain404;
    const { c, node } = await client({ deletable: lists(100n, 200n) }, await relayed(fake, url + path));
    const err = await c.cleanup(OWNER).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(kind);
    expect(err).not.toBeInstanceOf(NoSuchFileError);
    expect(node.calls("forget")).toHaveLength(0);
  });
});
