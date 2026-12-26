import { TypedDataEncoder, getBytes } from "ethers";
import { afterEach, describe, expect, it } from "vitest";
import { StorageError, UsageError } from "../src/errors.js";
import type { DeletableRequest, GetRequest, OutcomeRequest, ScanRequest, StreamRequest } from "../src/gen/kvinstance/v1/instance_pb.js";
import { argsHash, KV_TESTNET_DOMAIN, kvKeySigner, ownerTypedData, readTypedData } from "../src/kv/auth.js";
import { KvClient } from "../src/kv/client.js";
import { accountBytes, streamId } from "../src/kv/keys.js";
import { FakeKvNode, type KvHandlers } from "./support/kvnode.js";
import { recoverSigner } from "./support/sigs.js";

const signer = kvKeySigner("11".repeat(32));
const OWNER = "01938a8e-0000-7000-8000-00000000000a";
const closers: (() => unknown)[] = [];
afterEach(async () => { for (const c of closers.splice(0).reverse()) await c(); });

// client is a KvClient of a fake node answering h.
async function client(h: KvHandlers): Promise<{ c: KvClient; node: FakeKvNode }> {
  const node = new FakeKvNode(h);
  await node.start();
  closers.push(() => node.close());
  const c = await KvClient.connect({ node: node.endpoint, signer, insecureTransport: true });
  closers.push(() => c.close());
  return { c, node };
}

interface Signed { auth?: { issuedAt: bigint; signature: Uint8Array } }
const nowSecs = () => BigInt(Math.floor(Date.now() / 1000));

// readSigner is who signed req's ZgKvRead of method over args at `at`; its
// issuedAt must be within 5 s of now.
function readSigner(req: unknown, method: string, stream: Uint8Array, args: Uint8Array, at: bigint): string | undefined {
  const { auth } = req as Signed;
  expect(auth).toBeDefined();
  expect(Math.abs(Number(nowSecs() - auth!.issuedAt))).toBeLessThanOrEqual(5);
  const t = readTypedData(KV_TESTNET_DOMAIN, { method, stream, argsHash: args, at, issuedAt: auth!.issuedAt });
  return recoverSigner(getBytes(TypedDataEncoder.hash(...t)), auth!.signature);
}

// ownerSigner is who signed req's ZgKvOwner of method over args.
function ownerSigner(req: unknown, method: string, args: Uint8Array): string | undefined {
  const { auth } = req as Signed;
  expect(auth).toBeDefined();
  expect(Math.abs(Number(nowSecs() - auth!.issuedAt))).toBeLessThanOrEqual(5);
  const t = ownerTypedData(KV_TESTNET_DOMAIN, { method, owner: accountBytes(OWNER), argsHash: args, issuedAt: auth!.issuedAt });
  return recoverSigner(getBytes(TypedDataEncoder.hash(...t)), auth!.signature);
}

const te = new TextEncoder();

// TS-09
describe("stream", () => {
  it("names the owner's stream: lowercase owner, name bytes, its id", async () => {
    const { c } = await client({});
    const s = c.stream(OWNER.toUpperCase(), "orders");
    expect(s).toEqual({ owner: OWNER, name: te.encode("orders"), id: streamId(OWNER, "orders") });
  });
});

// TS-09: as GO-06, GO-07 and GO-08.
describe("get", () => {
  const v = new Uint8Array(5 << 19).fill(7); // 2.5 MiB
  const parts = (over = 0) => [
    { found: true, version: 40n, applied: 90n, size: BigInt(v.length), data: v.subarray(0, 1 << 20) },
    { data: v.subarray(1 << 20, 2 << 20) },
    { data: new Uint8Array(v.length - (2 << 20) + over).fill(7) },
  ];

  it("assembles the parts to the size the first names, signed at `at`", async () => {
    const { c, node } = await client({ get: () => parts() });
    const s = c.stream(OWNER, "s");
    const got = await c.get(s, "k");
    expect(got.found).toBe(true);
    expect([got.version, got.applied]).toEqual([40n, 90n]);
    expect(got.value).toBeInstanceOf(Uint8Array);
    expect(Buffer.from(got.value!).equals(v)).toBe(true); // toEqual compares 2.5 Mi elements one by one
    await c.get(s, "k", { at: 7n });
    const [first, pinned] = node.calls("get") as { at: bigint }[];
    expect([first!.at, pinned!.at]).toEqual([0n, 7n]);
    const addr = await signer.getAddress();
    expect(readSigner(first, "Get", s.id, argsHash.get(te.encode("k")), 0n)).toBe(addr);
    expect(readSigner(pinned, "Get", s.id, argsHash.get(te.encode("k")), 7n)).toBe(addr);
  });

  it.each([-1, 1])("throws when the parts come to the size %i byte off", async (over) => {
    const { c } = await client({ get: () => parts(over) });
    await expect(c.get(c.stream(OWNER, "s"), "k")).rejects.toThrow(StorageError);
  });

  it("answers a missing key not found, with no value", async () => {
    const { c } = await client({ get: () => [{ found: false, applied: 90n }] });
    expect(await c.get(c.stream(OWNER, "s"), "k")).toEqual({ found: false, version: 0n, applied: 90n, value: undefined });
  });
});

// TS-10: as GO-09 and GO-10.
describe("scan", () => {
  const entry = (k: string) => ({ key: te.encode(k), version: 3n, size: 1n, value: te.encode("v") });
  // pages answers three pages by cursor: 2, 2 and 1 entries, applied 90,
  // then 92 and 95 as the node goes on applying.
  const pages = (req: ScanRequest) => {
    const cursor = Buffer.from(req.cursor).toString();
    if (cursor === "") return { entries: [entry("a"), entry("b")], applied: 90n, cursor: te.encode("c1") };
    if (cursor === "c1") return { entries: [entry("c"), entry("d")], applied: 92n, cursor: te.encode("c2") };
    return { entries: [entry("e")], applied: 95n };
  };
  const keys = async (it: AsyncIterable<{ key: Uint8Array }>) => {
    const out: string[] = [];
    for await (const e of it) out.push(Buffer.from(e.key).toString());
    return out;
  };

  it("pages a signed cursor, every later page at the first page's applied", async () => {
    const { c, node } = await client({ scan: pages });
    const s = c.stream(OWNER, "s");
    const it = c.scan(s, { from: "a", to: "z", prefix: "", reverse: false });
    expect(await keys(it)).toEqual(["a", "b", "c", "d", "e"]);
    expect(it.at).toBe(90n);
    const reqs = node.calls("scan") as ScanRequest[];
    expect(reqs.map((r) => [r.at, Buffer.from(r.cursor).toString(), r.limit])).toEqual([[0n, "", 1000], [90n, "c1", 1000], [90n, "c2", 1000]]);
    const addr = await signer.getAddress();
    for (const r of reqs) {
      const args = argsHash.scan(te.encode("a"), te.encode("z"), new Uint8Array(), r.limit, false, r.cursor);
      expect(readSigner(r, "Scan", s.id, args, r.at)).toBe(addr);
    }
  });

  it("asks and signs every page over its range, prefix and order", async () => {
    const { c, node } = await client({ scan: pages });
    const s = c.stream(OWNER, "s");
    expect(await keys(c.scan(s, { from: "a", to: "z", prefix: "p", reverse: true }))).toEqual(["a", "b", "c", "d", "e"]);
    const reqs = node.calls("scan") as ScanRequest[];
    expect(reqs.map((r) => [r.stream, r.from, r.to, r.prefix, r.reverse])).toEqual(Array(3).fill([s.id, te.encode("a"), te.encode("z"), te.encode("p"), true]));
    const addr = await signer.getAddress();
    for (const r of reqs) expect(readSigner(r, "Scan", s.id, argsHash.scan(te.encode("a"), te.encode("z"), te.encode("p"), r.limit, true, r.cursor), r.at)).toBe(addr);
  });

  it("caps the entries at limit, each page asking what is left", async () => {
    const { c, node } = await client({ scan: pages });
    expect(await keys(c.scan(c.stream(OWNER, "s"), { limit: 3 }))).toEqual(["a", "b", "c"]);
    expect((node.calls("scan") as ScanRequest[]).map((r) => r.limit)).toEqual([3, 1]);
  });

  it("reads at the `at` it is given", async () => {
    const { c, node } = await client({ scan: pages });
    await keys(c.scan(c.stream(OWNER, "s"), { at: 7n }));
    expect((node.calls("scan") as ScanRequest[]).map((r) => r.at)).toEqual([7n, 7n, 7n]);
  });

  it.each([-1, 1.5])("refuses limit %d", async (limit) => {
    const { c } = await client({ scan: pages });
    expect(() => c.scan(c.stream(OWNER, "s"), { limit })).toThrow(UsageError);
  });

  it("fetches an omitted value by one get at the scan's position", async () => {
    let found = true;
    const { c, node } = await client({
      scan: () => ({ entries: [{ key: te.encode("big"), version: 3n, size: 10n, valueOmitted: true }], applied: 90n }),
      get: () => (found ? [{ found: true, version: 3n, applied: 90n, size: 10n, data: new Uint8Array(10).fill(1) }] : [{ applied: 90n }]),
    });
    const s = c.stream(OWNER, "s");
    const got = [];
    for await (const e of c.scan(s)) got.push(e);
    expect(got).toEqual([{ key: te.encode("big"), version: 3n, value: new Uint8Array(10).fill(1) }]);
    const gets = node.calls("get") as GetRequest[];
    expect(gets.map((g) => [Buffer.from(g.key).toString(), g.at])).toEqual([["big", 90n]]);
    found = false;
    await expect(keys(c.scan(s))).rejects.toThrow(StorageError);
  });
});

// TS-11: as GO-11, and TS-09's signing of each.
describe("outcome, info, status and deletable", () => {
  const A11 = "01938a8e-0000-7000-8000-00000000000b";
  const A12 = "01938a8e-0000-7000-8000-00000000000c";

  it("maps each outcome kind and reason to its lowercase name, signed at 0", async () => {
    let reply: Record<string, unknown> = {};
    const { c, node } = await client({ outcome: () => reply });
    const s = c.stream(OWNER, "s");
    const kinds = ["unfollowed", "pending", "none", "committed", "conflict", "denied", "invalid"];
    for (const [i, kind] of kinds.entries()) {
      reply = { kind: i + 1, applied: 90n, ...(kind === "denied" || kind === "invalid" ? { reason: 1 } : {}), ...(kind === "conflict" ? { entryIndex: 2 } : {}) };
      const got = await c.outcome(s, 5n);
      expect(got.kind).toBe(kind);
      expect(got.applied).toBe(90n);
      if (kind === "committed") expect(got).toEqual({ kind, applied: 90n });
      if (kind === "conflict") expect(got).toEqual({ kind, entryIndex: 2, applied: 90n });
    }
    const reasons = ["format", "stream_id", "stream_exists", "owner_target", "not_owner", "no_write", "no_read", "no_admin"];
    for (const [i, reason] of reasons.entries()) {
      reply = { kind: 7, reason: i + 1, entryIndex: 3, applied: 90n };
      expect(await c.outcome(s, 5n)).toEqual({ kind: "invalid", reason, entryIndex: 3, applied: 90n });
    }
    const req = node.calls("outcome")[0] as OutcomeRequest;
    expect([req.position, req.owner, req.stream]).toEqual([5n, accountBytes(OWNER), s.id]);
    expect(readSigner(req, "Outcome", s.id, argsHash.outcome(accountBytes(OWNER), 5n), 0n)).toBe(await signer.getAddress());
  });

  it.each([
    ["an unspecified kind", { kind: 0 }],
    ["an unknown kind", { kind: 8 }],
    ["an unknown reason", { kind: 7, reason: 9 }],
    ["a denied outcome with no reason", { kind: 6 }],
    ["an invalid outcome with no reason", { kind: 7 }],
  ])("throws on %s", async (_, reply) => {
    const { c } = await client({ outcome: () => reply });
    await expect(c.outcome(c.stream(OWNER, "s"), 5n)).rejects.toThrow(StorageError);
  });

  it("maps a stream's info and rights, signed at 0", async () => {
    const { c, node } = await client({
      stream: () => ({
        exists: true, createdAt: 4n, public: true, applied: 90n, halted: false,
        rights: [{ account: accountBytes(A11), bits: 2 }, { account: accountBytes(A12), bits: 3 }],
      }),
    });
    const s = c.stream(OWNER, "s");
    expect(await c.info(s)).toEqual({
      exists: true, createdAt: 4n, public: true, applied: 90n, halted: false,
      rights: [{ account: A11, rights: 2 }, { account: A12, rights: 3 }],
    });
    const req = node.calls("stream")[0] as StreamRequest;
    expect([req.owner, req.stream]).toEqual([accountBytes(OWNER), s.id]);
    expect(readSigner(req, "Stream", s.id, argsHash.stream(accountBytes(OWNER)), 0n)).toBe(await signer.getAddress());
  });

  it.each([
    ["a short account", { account: new Uint8Array(15), bits: 1 }],
    ["unknown bits", { account: accountBytes(A11), bits: 8 }],
  ])("throws on a right with %s", async (_, right) => {
    const { c } = await client({ stream: () => ({ exists: true, rights: [right] }) });
    await expect(c.info(c.stream(OWNER, "s"))).rejects.toThrow(StorageError);
  });

  it("maps the owner's status, waitingOn absent when unset, the node's wait, signed by the owner's key", async () => {
    let waiting: bigint | undefined = undefined;
    let wait = "";
    const halted = { stream: new Uint8Array(32).fill(9), position: 6n };
    const { c, node } = await client({
      status: () => ({ applied: 90n, completeThrough: 80n, halted: [halted], ownerHalt: "", wait, ...(waiting === undefined ? {} : { waitingOn: waiting }) }),
    });
    expect(await c.status(OWNER)).toEqual({ applied: 90n, completeThrough: 80n, waitingOn: undefined, halted: [halted], ownerHalt: "", wait: "" });
    waiting = 100n;
    wait = "owner_cannot_pay";
    expect(await c.status(OWNER)).toMatchObject({ waitingOn: 100n, wait: "owner_cannot_pay" });
    expect(ownerSigner(node.calls("status")[0], "Status", argsHash.status())).toBe(await signer.getAddress());
  });

  it("pages deletable from the last entry's position + 1, each page signed", async () => {
    const hash = new Uint8Array(32).fill(5);
    const { c, node } = await client({
      deletable: (req) => req.fromPosition === 0n
        ? { entries: Array.from({ length: 1000 }, (_, i) => ({ position: BigInt(2 * i), dataHash: hash })), more: true }
        : { entries: [{ position: 5000n, dataHash: hash }] },
    });
    const all = await c.deletable(OWNER);
    expect(all).toHaveLength(1001);
    expect(all[1000]).toEqual({ position: 5000n, dataHash: hash });
    const reqs = node.calls("deletable") as DeletableRequest[];
    expect(reqs.map((r) => [r.fromPosition, r.limit])).toEqual([[0n, 1000], [1999n, 1000]]);
    const addr = await signer.getAddress();
    for (const r of reqs) expect(ownerSigner(r, "Deletable", argsHash.deletable(r.fromPosition, 1000))).toBe(addr);
  });

  it("throws on an empty deletable page with more to come", async () => {
    const { c } = await client({ deletable: () => ({ entries: [], more: true }) });
    await expect(c.deletable(OWNER)).rejects.toThrow(StorageError);
  });
});

// TS-09: a call's signal aborts the RPC in flight.
describe("signal", () => {
  it.each(["get", "outcome"] as const)("aborts %s in flight", async (method) => {
    const never = () => new Promise<never>(() => {});
    const { c, node } = await client({ get: never, outcome: never });
    const s = c.stream(OWNER, "s");
    const ac = new AbortController();
    const call = method === "get" ? c.get(s, "k", { signal: ac.signal }) : c.outcome(s, 5n, { signal: ac.signal });
    await expect.poll(() => node.calls(method).length).toBe(1);
    ac.abort();
    await expect(call).rejects.toThrow();
  });
});
