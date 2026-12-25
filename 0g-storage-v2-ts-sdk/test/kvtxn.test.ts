import { afterEach, describe, expect, it } from "vitest";
import { UsageError } from "../src/errors.js";
import type { GetRequest, ScanRequest } from "../src/gen/kvinstance/v1/instance_pb.js";
import { kvKeySigner } from "../src/kv/auth.js";
import { KvClient } from "../src/kv/client.js";
import { KV_BLIND, KV_RIGHTS } from "../src/kv/limits.js";
import { encodeRecord } from "../src/kv/record.js";
import { __setNonce, newTxn } from "../src/kv/txn.js";
import { FakeKvNode, type KvHandlers } from "./support/kvnode.js";

const signer = kvKeySigner("11".repeat(32));
const OWNER = "01938a8e-0000-7000-8000-00000000000a";
const W = "01938a8e-0000-7000-8000-00000000000b";
const te = new TextEncoder();
const closers: (() => unknown)[] = [];
afterEach(async () => { for (const c of closers.splice(0).reverse()) await c(); });

// client is a KvClient of a fake node answering h, and the fake.
async function client(h: KvHandlers): Promise<{ c: KvClient; node: FakeKvNode }> {
  const node = new FakeKvNode(h);
  await node.start();
  closers.push(() => node.close());
  const c = await KvClient.connect({ node: node.endpoint, signer, insecureTransport: true });
  closers.push(() => c.close());
  return { c, node };
}

// fixNonce makes every record's nonce {1, 0, …} until the test ends.
function fixNonce(): Uint8Array {
  const n = new Uint8Array(16);
  n[0] = 1;
  closers.push(__setNonce(() => n.slice()));
  return n;
}

// A node holding k = "v0" (version 40) and nothing else, at applied 90.
const getK = (req: GetRequest) => {
  const found = Buffer.from(req.key).toString() === "k";
  return [{ found, version: found ? 40n : 0n, applied: 90n, size: found ? 2n : 0n, data: found ? te.encode("v0") : new Uint8Array() }];
};

// TS-12: as GO-12's transaction rows.
describe("a transaction's record", () => {
  it("takes its snapshot from the first read, reads a missing key, dedups reads, keeps the last write, reads its writes", async () => {
    const nonce = fixNonce();
    const { c, node } = await client({ get: getK });
    const s = c.stream(OWNER, "s");
    const tx = newTxn(c, s);
    expect(await tx.get("k")).toEqual({ found: true, version: 40n, applied: 90n, value: te.encode("v0") });
    await tx.get("k");
    expect((await tx.get("k2")).found).toBe(false);
    tx.put("k", "a");
    tx.put("k", "b");
    expect(await tx.get("k")).toEqual({ found: true, version: 0n, applied: 0n, value: te.encode("b") });
    expect((node.calls("get") as GetRequest[]).map((r) => r.at)).toEqual([0n, 90n, 90n]);
    expect(tx.record()).toEqual({
      nonce, stream: s.id, snapshot: 90n,
      reads: [te.encode("k"), te.encode("k2")],
      writes: [{ kind: "put", key: te.encode("k"), value: te.encode("b") }],
      ops: [],
    });
  });

  it.each([["the lower last", "a"], ["the lower first", "b"]])("takes the lowest applied of first reads made together, %s", async (_, slow) => {
    const applied: Record<string, bigint> = { a: 90n, b: 95n };
    const get = async (req: GetRequest) => {
      const k = Buffer.from(req.key).toString();
      if (k === slow) await new Promise((r) => setTimeout(r, 50));
      return [{ found: false, version: 0n, applied: applied[k]!, size: 0n, data: new Uint8Array() }];
    };
    const { c, node } = await client({ get });
    const tx = newTxn(c, c.stream(OWNER, "s"));
    await Promise.all([tx.get("a"), tx.get("b")]);
    expect((node.calls("get") as GetRequest[]).map((r) => r.at)).toEqual([0n, 0n]);
    tx.put("z", "1");
    expect(tx.record()?.snapshot).toBe(90n);
  });

  it("answers a buffered delete as not found, with no node call", async () => {
    const { c, node } = await client({ get: getK });
    const tx = newTxn(c, c.stream(OWNER, "s"));
    tx.delete("k");
    expect(await tx.get("k")).toEqual({ found: false, version: 0n, applied: 0n, value: undefined });
    expect(node.calls("get")).toHaveLength(0);
    expect(tx.record()?.writes).toEqual([{ kind: "delete", key: te.encode("k") }]);
  });

  it("is blind when it read nothing, its grants and revokes beside its writes", async () => {
    const nonce = fixNonce();
    const { c } = await client({});
    const s = c.stream(OWNER, "s");
    const tx = newTxn(c, s);
    tx.put("a", "0");
    tx.delete("b");
    tx.put("a", "1");
    tx.grant(W, KV_RIGHTS.read | KV_RIGHTS.write);
    tx.revoke(W, KV_RIGHTS.admin);
    expect(tx.record()).toEqual({
      nonce, stream: s.id, snapshot: KV_BLIND, reads: [],
      writes: [{ kind: "put", key: te.encode("a"), value: te.encode("1") }, { kind: "delete", key: te.encode("b") }],
      ops: [{ op: "grant", account: W, rights: 3 }, { op: "revoke", account: W, rights: 4 }],
    });
  });

  it("has no record when it only reads", async () => {
    const { c } = await client({ get: getK });
    const tx = newTxn(c, c.stream(OWNER, "s"));
    await tx.get("k");
    expect(tx.record()).toBeUndefined();
  });

  it("keeps its own copy of the bytes it was given", async () => {
    const { c } = await client({});
    const tx = newTxn(c, c.stream(OWNER, "s"));
    const k = te.encode("k");
    const v = te.encode("v");
    tx.put(k, v);
    k[0] = 0;
    v[0] = 0;
    expect(tx.record()?.writes).toEqual([{ kind: "put", key: te.encode("k"), value: te.encode("v") }]);
  });
});

// TS-12: a transaction's scan is one page at its snapshot, its keys reads.
describe("a transaction's scan", () => {
  const scan = (req: ScanRequest) => ({
    entries: [{ key: te.encode("a"), value: te.encode("1"), version: 5n, size: 1n }, { key: te.encode("k"), value: te.encode("v0"), version: 40n, size: 2n }],
    applied: req.at === 0n ? 90n : req.at,
  });

  it("reads at the snapshot and joins its keys to the reads, once each", async () => {
    const { c, node } = await client({ get: getK, scan });
    const tx = newTxn(c, c.stream(OWNER, "s"));
    await tx.get("k");
    const es = await tx.scan({ from: "a", limit: 2 });
    expect(es.map((e) => Buffer.from(e.key).toString())).toEqual(["a", "k"]);
    const [req] = node.calls("scan") as ScanRequest[];
    expect([req!.at, req!.limit]).toEqual([90n, 2]);
    tx.put("z", "1");
    expect(tx.record()?.reads).toEqual([te.encode("k"), te.encode("a")]);
  });

  it("fixes the snapshot when it is the first read", async () => {
    const { c, node } = await client({ get: getK, scan });
    const tx = newTxn(c, c.stream(OWNER, "s"));
    await tx.scan({ limit: 10 });
    await tx.get("k2");
    expect((node.calls("scan") as ScanRequest[])[0]!.at).toBe(0n);
    expect((node.calls("get") as GetRequest[])[0]!.at).toBe(90n);
    tx.put("z", "1");
    expect(tx.record()?.snapshot).toBe(90n);
  });

  it("takes the snapshot a scan the node pages read at: its first page's applied, not a later page's", async () => {
    const paged = (req: ScanRequest) => Buffer.from(req.cursor).toString() === ""
      ? { entries: [{ key: te.encode("a"), value: te.encode("1"), version: 5n, size: 1n }], applied: 90n, cursor: te.encode("c1") }
      : { entries: [{ key: te.encode("b"), value: te.encode("2"), version: 6n, size: 1n }], applied: 95n };
    const { c, node } = await client({ scan: paged });
    const tx = newTxn(c, c.stream(OWNER, "s"));
    expect((await tx.scan({ limit: 10 })).map((e) => Buffer.from(e.key).toString())).toEqual(["a", "b"]);
    expect((node.calls("scan") as ScanRequest[]).map((r) => r.at)).toEqual([0n, 90n]);
    tx.put("z", "1");
    expect(tx.record()?.snapshot).toBe(90n);
  });

  it.each([0, 1001, 1.5])("refuses limit %s before any call", async (limit) => {
    const { c, node } = await client({ scan });
    const tx = newTxn(c, c.stream(OWNER, "s"));
    await expect(tx.scan({ limit })).rejects.toThrow(UsageError);
    expect(node.calls("scan")).toHaveLength(0);
  });
});

// TS-12: the transaction's signal aborts its reads in flight.
describe("signal", () => {
  it.each(["get", "scan"] as const)("aborts a %s in flight", async (method) => {
    const never = () => new Promise<never>(() => {});
    const { c, node } = await client({ get: never, scan: never });
    const ac = new AbortController();
    const tx = newTxn(c, c.stream(OWNER, "s"), ac.signal);
    const call = method === "get" ? tx.get("k") : tx.scan({ limit: 1 });
    await expect.poll(() => node.calls(method).length).toBe(1);
    ac.abort();
    await expect(call).rejects.toThrow();
  });
});

// TS-12: as GO-13, the nonce is random.
describe("the nonce", () => {
  it("is all two records of the same put differ in", async () => {
    const { c } = await client({});
    const tx = newTxn(c, c.stream(OWNER, "s"));
    tx.put("k", "v");
    const a = encodeRecord(tx.record()!);
    const b = encodeRecord(tx.record()!);
    for (let i = 0; i < a.length; i++) if (i < 8 || i >= 24) expect(a[i], `byte ${i}`).toBe(b[i]);
    expect(Buffer.from(a.subarray(8, 24)).equals(Buffer.from(b.subarray(8, 24)))).toBe(false);
  });
});
