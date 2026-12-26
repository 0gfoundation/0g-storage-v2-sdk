import { Code, ConnectError } from "@connectrpc/connect";
import { afterEach, describe, expect, it } from "vitest";
import { OutcomeKind, WriteVerdict, type GetRequest, type OutcomeReplySchema, type OutcomeRequest } from "../src/gen/kvinstance/v1/instance_pb.js";
import type { MessageInitShape } from "@bufbuild/protobuf";
import { kvKeySigner } from "../src/kv/auth.js";
import { KvClient, type KvConnectOptions, type KvStream } from "../src/kv/client.js";
import { KvPendingError, KvRefused } from "../src/kv/errors.js";
import { KV_BLIND } from "../src/kv/limits.js";
import { encodeRecord, type KvRecord } from "../src/kv/record.js";
import { __setNonce, type KvTxn } from "../src/kv/txn.js";
import { FakeKvNode, type KvHandlers } from "./support/kvnode.js";

const signer = kvKeySigner("11".repeat(32));
const OWNER = "01938a8e-0000-7000-8000-00000000000a";
const POLL = 20;
const te = new TextEncoder();
const closers: (() => unknown)[] = [];
afterEach(async () => { for (const c of closers.splice(0).reverse()) await c(); });

// client is a KvClient polling every POLL ms of a fake node answering h,
// and the fake.
async function client(h: KvHandlers, o: Partial<KvConnectOptions> = {}): Promise<{ c: KvClient; node: FakeKvNode; s: KvStream }> {
  const node = new FakeKvNode(h);
  await node.start();
  closers.push(() => node.close());
  const c = await KvClient.connect({ node: node.endpoint, signer, insecureTransport: true, outcomePollMs: POLL, ...o });
  closers.push(() => c.close());
  return { c, node, s: c.stream(OWNER, "s") };
}

// nonce is the i-th record's nonce under countNonces: {i, 0, …}.
function nonce(i: number): Uint8Array {
  const n = new Uint8Array(16);
  n[0] = i;
  return n;
}

// countNonces makes the records' nonces nonce(1), nonce(2), … until the
// test ends.
function countNonces(): void {
  let i = 0;
  closers.push(__setNonce(() => nonce(++i)));
}

// uploads answers each write UPLOADED at the next of ps.
function uploads(...ps: bigint[]): NonNullable<KvHandlers["write"]> {
  let i = 0;
  return () => ({ verdict: WriteVerdict.UPLOADED, position: ps[i++]! });
}

// answers is a handler answering each call the next of rs, then the last
// one again; a ConnectError in rs is thrown.
function answers<R>(...rs: (R | ConnectError)[]): () => R {
  let i = 0;
  return () => {
    const r = rs[Math.min(i++, rs.length - 1)]!;
    if (r instanceof ConnectError) throw r;
    return r;
  };
}

const pending = { kind: OutcomeKind.PENDING, applied: 100n };
const committed = (applied: bigint) => ({ kind: OutcomeKind.COMMITTED, applied });
const halted = () => new ConnectError("the owner is halted", Code.FailedPrecondition);
const unserved = () => new ConnectError("the owner is not served", Code.Unavailable);
const busy = () => new ConnectError("too many reads in flight; retry", Code.ResourceExhausted);

// thrown is what p threw.
const thrown = (p: Promise<unknown>): Promise<unknown> => p.then(() => { throw new Error("no error"); }, (e: unknown) => e);

// byPosition answers each outcome by the record's position; a ConnectError
// in o is thrown.
type OutcomeReply = MessageInitShape<typeof OutcomeReplySchema>;
const byPosition = (o: Record<string, OutcomeReply | (() => OutcomeReply)>) => (req: OutcomeRequest): OutcomeReply => {
  const r = o[String(req.position)];
  if (r === undefined) throw new Error(`no outcome scripted at ${req.position}`);
  return typeof r === "function" ? r() : r;
};

const conflict = { kind: OutcomeKind.CONFLICT, entryIndex: 0, applied: 100n };

// getK answers each get of k at the next of applied, found ("v") as the
// next of present says; each list's last answer repeats.
function getK(present: boolean[], ...applied: bigint[]): (req: GetRequest) => { found: boolean; version: bigint; applied: bigint; size: bigint; data: Uint8Array }[] {
  let i = 0;
  return () => {
    const found = present[Math.min(i, present.length - 1)]!;
    const at = applied[Math.min(i++, applied.length - 1)]!;
    return [{ found, version: found ? 40n : 0n, applied: at, size: found ? 1n : 0n, data: found ? te.encode("v") : new Uint8Array() }];
  };
}

// appendX is a run's body reading k and writing k = its value + "x".
const appendX = (calls: { n: number }) => async (tx: KvTxn) => {
  calls.n++;
  const v = await tx.get("k");
  tx.put("k", Buffer.concat([v.value ?? new Uint8Array(), te.encode("x")]));
};

// txnRecord is appendX's record at snapshot with nonce(i).
const txnRecord = (s: KvStream, i: number, snapshot: bigint): Uint8Array =>
  encodeRecord({ nonce: nonce(i), stream: s.id, snapshot, reads: [te.encode("k")], writes: [{ kind: "put", key: te.encode("k"), value: te.encode("vx") }], ops: [] } satisfies KvRecord);

// putRecord is the bytes of a blind put of k = v on s with nonce(i).
const putRecord = (s: KvStream, i: number) =>
  encodeRecord({ nonce: nonce(i), stream: s.id, snapshot: KV_BLIND, reads: [], writes: [{ kind: "put", key: te.encode("k"), value: te.encode("v") }], ops: [] });

// dropRecord is the bytes of s's DROP with nonce(i).
const dropRecord = (s: KvStream, i: number) => encodeRecord({ nonce: nonce(i), stream: s.id, snapshot: KV_BLIND, reads: [], writes: [], ops: [{ op: "drop" }] });

const none = (applied: bigint) => ({ kind: OutcomeKind.NONE, applied });
// exists and missing are Stream answers at applied.
const exists = (createdAt: bigint, applied: bigint) => ({ exists: true, createdAt, applied });
const missing = (applied: bigint) => ({ exists: false, applied });

// noCleanup checks the wait deleted nothing and asked nothing of cleanup's.
function noCleanup(node: FakeKvNode): void {
  expect(node.calls("deletable")).toHaveLength(0);
  expect(node.calls("forget")).toHaveLength(0);
}

// TS-15: as GO-18, the wait.
describe("waiting for an outcome", () => {
  it("asks at once, then every outcomePollMs, until the node answers", async () => {
    const asks: number[] = [];
    const next = answers(pending, pending, pending, committed(101n));
    const { c, node, s } = await client({ write: uploads(100n), outcome: () => { asks.push(performance.now()); return next(); } });
    expect(await c.put(s, "k", "v")).toEqual({ position: 100n, outcome: { kind: "committed", applied: 101n } });
    expect((node.calls("outcome") as OutcomeRequest[]).map((r) => r.position)).toEqual([100n, 100n, 100n, 100n]);
    // A timer may fire up to a millisecond early by the clock.
    for (let i = 1; i < asks.length; i++) expect(asks[i]! - asks[i - 1]!, `gap ${i}`).toBeGreaterThanOrEqual(POLL - 1);
    expect(node.records).toHaveLength(1);
  });

  it("asks the first time at once, before any pause", async () => {
    const { c, node, s } = await client({ write: uploads(100n), outcome: answers(committed(101n)) }, { outcomePollMs: 60_000 });
    expect((await c.put(s, "k", "v")).outcome.kind).toBe("committed");
    expect(node.calls("outcome")).toHaveLength(1);
  });

  // N pending answers, the caller aborting on the Nth: no cap on asks, no
  // deadline, ends the wait.
  it("ends only by the caller's abort: KvPendingError at the position, the abort reason its cause, nothing re-sent", async () => {
    const N = 50;
    const ac = new AbortController();
    const reason = new Error("the caller gave up");
    const { c, node, s } = await client({
      write: uploads(100n),
      outcome: () => { if (node.calls("outcome").length === N) ac.abort(reason); return pending; },
    }, { outcomePollMs: 1 });
    const e = await thrown(c.put(s, "k", "v", { signal: ac.signal }));
    expect(e).toBeInstanceOf(KvPendingError);
    expect([(e as KvPendingError).position, (e as Error).cause]).toEqual([100n, reason]);
    expect(node.calls("outcome")).toHaveLength(N);
    expect(node.records).toHaveLength(1);
    expect(node.calls("stream")).toHaveLength(0);
    noCleanup(node);
  });

  it("ends by the caller's abort with an outcome ask in flight", async () => {
    const ac = new AbortController();
    const reason = new Error("the caller gave up");
    const { c, node, s } = await client({
      write: uploads(100n),
      outcome: () => (node.calls("outcome").length === 1 ? pending : new Promise<never>(() => {})),
    });
    const put = thrown(c.put(s, "k", "v", { signal: ac.signal }));
    await expect.poll(() => node.calls("outcome").length).toBe(2);
    ac.abort(reason);
    const e = await put;
    expect([e instanceof KvPendingError, (e as KvPendingError).position, (e as Error).cause]).toEqual([true, 100n, reason]);
    expect(node.records).toHaveLength(1);
  });

  // TS-15: a node that does not follow the owner, or that the owner has not
  // admitted, knows no fate: the record may still commit, so the wait ends
  // pending, never refused or re-sent, its message naming both causes.
  it("ends an unfollowed record's wait as a KvPendingError at its position, marked unfollowed, nothing re-sent", async () => {
    const { c, node, s } = await client({ write: uploads(100n), outcome: answers({ kind: OutcomeKind.UNFOLLOWED, applied: 0n }) });
    const e = await thrown(c.put(s, "k", "v"));
    expect(e).toBeInstanceOf(KvPendingError);
    expect(e).not.toBeInstanceOf(KvRefused);
    expect([(e as KvPendingError).position, (e as KvPendingError).unfollowed]).toEqual([100n, true]);
    expect((e as KvPendingError).message).toContain("log reader");
    expect(node.calls("outcome")).toHaveLength(1);
    expect(node.records).toHaveLength(1);
    expect(node.calls("stream")).toHaveLength(0);
    noCleanup(node);
  });
});

// TS-15: as GO-43, node errors mid-wait.
describe("a node error while waiting", () => {
  it("asks again after a halted or unserved owner, which says nothing of the record", async () => {
    const { c, node, s } = await client({ write: uploads(100n), outcome: answers(halted(), halted(), unserved(), committed(101n)) });
    expect(await c.put(s, "k", "v")).toEqual({ position: 100n, outcome: { kind: "committed", applied: 101n } });
    expect(node.calls("outcome")).toHaveLength(4);
    expect(node.records).toHaveLength(1);
  });

  // TS-15: a busy node ("too many reads in flight; retry") says nothing of
  // the record either.
  it("asks again after a busy node's ResourceExhausted from Outcome", async () => {
    const { c, node, s } = await client({ write: uploads(100n), outcome: answers(busy(), busy(), committed(101n)) });
    expect(await c.put(s, "k", "v")).toEqual({ position: 100n, outcome: { kind: "committed", applied: 101n } });
    expect(node.calls("outcome")).toHaveLength(3);
    expect(node.records).toHaveLength(1);
  });

  it("asks again after a busy Stream answer to a none", async () => {
    const { c, node, s } = await client({ write: uploads(100n), outcome: answers(none(101n)), stream: answers(busy(), missing(101n)) });
    const e = await thrown(c.put(s, "k", "v"));
    expect(e).toBeInstanceOf(KvRefused);
    expect([(e as KvRefused).kind, (e as KvRefused).position]).toEqual(["none", 100n]);
    expect(node.calls("stream")).toHaveLength(2);
    expect(node.records).toHaveLength(1);
  });

  it("throws any other as a KvPendingError at the position, the error its cause, nothing re-sent", async () => {
    const { c, node, s } = await client({ write: uploads(100n), outcome: () => { throw new ConnectError("no", Code.PermissionDenied); } });
    const e = await thrown(c.put(s, "k", "v"));
    expect(e).toBeInstanceOf(KvPendingError);
    expect((e as KvPendingError).position).toBe(100n);
    expect(((e as Error).cause as ConnectError).code).toBe(Code.PermissionDenied);
    expect(node.calls("outcome")).toHaveLength(1);
    expect(node.records).toHaveLength(1);
    expect(node.calls("stream")).toHaveLength(0);
    noCleanup(node);
  });

  // The node refuses before any upload: nothing to wait for, nothing sent
  // twice.
  it.each([
    [Code.Unavailable, "the stream is catching up on this node"],
    [Code.FailedPrecondition, "the stream is halted on this node"],
    [Code.FailedPrecondition, "the stream is not followed"],
  ])("rethrows a Write's %s (%s) after one write, asking no outcome", async (code, why) => {
    const { c, node, s } = await client({ write: () => { throw new ConnectError(why, code); }, outcome: answers(committed(101n)) });
    const e = await thrown(c.put(s, "k", "v"));
    expect(e).toBeInstanceOf(ConnectError);
    expect((e as ConnectError).code).toBe(code);
    expect(node.calls("write")).toHaveLength(1);
    expect(node.calls("outcome")).toHaveLength(0);
  });
});

// TS-16: as GO-19, a conflict re-runs the transaction.
describe("run on a conflict", () => {
  it("re-runs the transaction from new reads at a new snapshot", async () => {
    countNonces();
    const outcome = byPosition({ 100: conflict, 130: conflict, 160: committed(161n) });
    const { c, node, s } = await client({ write: uploads(100n, 130n, 160n), get: getK([true], 90n, 120n, 150n), outcome });
    const calls = { n: 0 };
    expect(await c.run(s, appendX(calls))).toEqual({ position: 160n, outcome: { kind: "committed", applied: 161n } });
    expect(calls.n).toBe(3);
    expect(node.records).toEqual([txnRecord(s, 1, 90n), txnRecord(s, 2, 120n), txnRecord(s, 3, 150n)]);
  });

  it("answers undefined, sending nothing more, when the re-run writes nothing", async () => {
    const { c, node, s } = await client({ write: uploads(100n), get: getK([false, true], 90n, 120n), outcome: byPosition({ 100: conflict }) });
    const r = await c.run(s, async (tx) => {
      if (!(await tx.get("k")).found) tx.put("k", "v");
    });
    expect(r).toBeUndefined();
    expect(node.records).toHaveLength(1);
  });
});

// TS-16: as GO-20, the re-send budget.
describe("the re-send budget", () => {
  it.each([
    [0, 4],
    [1, 2],
  ])("with maxResends %i sends %i records, then a KvRefused conflict at the last", async (maxResends, records) => {
    const ps = [100n, 110n, 120n, 130n];
    const { c, node, s } = await client({ write: uploads(...ps), get: getK([true], 90n), outcome: answers(conflict) }, { maxResends });
    const calls = { n: 0 };
    const e = await thrown(c.run(s, appendX(calls)));
    expect(e).toBeInstanceOf(KvRefused);
    expect([(e as KvRefused).kind, (e as KvRefused).entryIndex, (e as KvRefused).position]).toEqual(["conflict", 0, ps[records - 1]]);
    expect([node.records.length, calls.n]).toEqual([records, records]);
  });

  it("counts a pre-check conflict, re-running the transaction", async () => {
    const write = answers({ verdict: WriteVerdict.CONFLICT }, { verdict: WriteVerdict.CONFLICT }, { verdict: WriteVerdict.UPLOADED, position: 100n });
    const { c, node, s } = await client({ write, get: getK([true], 90n), outcome: byPosition({ 100: committed(101n) }) });
    const calls = { n: 0 };
    expect(await c.run(s, appendX(calls))).toEqual({ position: 100n, outcome: { kind: "committed", applied: 101n } });
    expect([node.calls("write").length, node.calls("outcome").length, calls.n]).toEqual([3, 1, 3]);
  });

  it("refuses a pre-check conflict past the budget at 0n", async () => {
    const { c, node, s } = await client({ write: answers({ verdict: WriteVerdict.CONFLICT }), get: getK([true], 90n) }, { maxResends: 1 });
    const e = await thrown(c.run(s, appendX({ n: 0 })));
    expect([(e as KvRefused).kind, (e as KvRefused).position]).toEqual(["conflict", 0n]);
    expect(node.calls("write")).toHaveLength(2);
  });
});

// TS-16: as GO-44, a run that writes nothing.
describe("a run that writes nothing", () => {
  it.each([
    ["only reads", async (tx: KvTxn) => { await tx.get("k"); }],
    ["writes only what is missing, and nothing is", async (tx: KvTxn) => { if (!(await tx.get("k")).found) tx.put("k", "v"); }],
  ])("%s: sends nothing and answers undefined", async (_, fn) => {
    const { c, node, s } = await client({ get: getK([true], 90n) });
    expect(await c.run(s, fn)).toBeUndefined();
    expect(node.calls("get")).toHaveLength(1);
    expect(node.calls("write")).toHaveLength(0);
  });

  it("rethrows the body's error, sending nothing", async () => {
    const bad = new Error("the body failed");
    const { c, node, s } = await client({});
    await expect(c.run(s, () => Promise.reject(bad))).rejects.toBe(bad);
    expect(node.calls("write")).toHaveLength(0);
  });
});

// TS-17: as GO-21, GO-22 and GO-23, a none.
describe("a none", () => {
  it("is re-sent, with a new nonce and the same body, on a hole Stream shows above the record", async () => {
    countNonces();
    const outcome = byPosition({ 100: none(120n), 130: committed(131n) });
    const { c, node, s } = await client({ write: uploads(100n, 130n), outcome, stream: answers(exists(50n, 120n)) });
    expect(await c.put(s, "k", "v")).toEqual({ position: 130n, outcome: { kind: "committed", applied: 131n } });
    expect(node.records).toEqual([putRecord(s, 1), putRecord(s, 2)]);
    expect(node.calls("stream")).toHaveLength(1);
  });

  // A key whose storage.read flag is off holds none of its account's
  // rights at the node: it reads none, and every stream missing.
  it.each([
    ["the stream missing", missing(120n)],
    ["the stream created above the record", exists(150n, 160n)],
  ])("is reported with %s, never re-sent", async (_, stream) => {
    const { c, node, s } = await client({ write: uploads(100n, 130n), outcome: answers(none(120n)), stream: answers(stream) });
    const e = await thrown(c.put(s, "k", "v"));
    expect(e).toBeInstanceOf(KvRefused);
    expect([(e as KvRefused).kind, (e as KvRefused).position]).toEqual(["none", 100n]);
    expect(node.records).toHaveLength(1);
    noCleanup(node);
  });

  it.each([
    ["denied", "no_write", 0, { kind: OutcomeKind.DENIED, reason: 6, entryIndex: 0, applied: 120n }],
    ["invalid", "format", 2, { kind: OutcomeKind.INVALID, reason: 1, entryIndex: 2, applied: 120n }],
  ])("is not a %s (%s, entry %i): reported, with no Stream ask", async (kind, reason, entryIndex, out) => {
    const { c, node, s } = await client({ write: uploads(100n, 130n), outcome: answers(out), stream: answers(exists(50n, 120n)) });
    const e = (await thrown(c.put(s, "k", "v"))) as KvRefused;
    expect([e.kind, e.reason, e.entryIndex, e.position]).toEqual([kind, reason, entryIndex, 100n]);
    expect([node.records.length, node.calls("stream").length]).toEqual([1, 0]);
  });

  it("decides nothing from a Stream answer at or below the record: the outcome is asked again", async () => {
    const outcome = byPosition({ 100: none(100n), 130: committed(131n) });
    const { c, node, s } = await client({ write: uploads(100n, 130n), outcome, stream: answers(exists(50n, 100n), exists(50n, 120n)) });
    expect((await c.put(s, "k", "v")).position).toBe(130n);
    expect([node.records.length, node.calls("stream").length, node.calls("outcome").length]).toEqual([2, 2, 3]);
  });

  it("spends no budget on Stream answers at or below the record", async () => {
    const outcome = byPosition({ 100: none(100n), 130: committed(131n) });
    const lag = exists(50n, 100n);
    const { c, node, s } = await client({ write: uploads(100n, 130n), outcome, stream: answers(lag, lag, lag, exists(50n, 120n)) }, { maxResends: 1 });
    expect(await c.put(s, "k", "v")).toEqual({ position: 130n, outcome: { kind: "committed", applied: 131n } });
    expect([node.records.length, node.calls("stream").length]).toEqual([2, 4]);
  });

  it("asks Stream again after a halted or unserved owner; any other error is a KvPendingError", async () => {
    const outcome = byPosition({ 100: none(120n), 130: committed(131n) });
    const { c, node, s } = await client({ write: uploads(100n, 130n), outcome, stream: answers(halted(), unserved(), exists(50n, 120n)) });
    expect((await c.put(s, "k", "v")).position).toBe(130n);
    expect(node.calls("stream")).toHaveLength(3);
    node.handlers.write = uploads(140n);
    node.handlers.outcome = answers(none(150n));
    node.handlers.stream = () => { throw new ConnectError("no", Code.PermissionDenied); };
    const e = await thrown(c.put(s, "k", "v"));
    expect([e instanceof KvPendingError, (e as KvPendingError).position]).toEqual([true, 140n]);
    expect(node.records).toHaveLength(3);
  });

  it("spends the budget: with maxResends 1, two records, then a KvRefused none at the second", async () => {
    const { c, node, s } = await client({ write: uploads(100n, 130n, 160n), outcome: answers(none(200n)), stream: answers(exists(50n, 200n)) }, { maxResends: 1 });
    const e = (await thrown(c.put(s, "k", "v"))) as KvRefused;
    expect([e.kind, e.position, node.records.length]).toEqual(["none", 130n, 2]);
  });
});

// TS-18: as GO-24, a DROP's none.
describe("drop", () => {
  it.each([
    ["the stream missing to the owner", missing(120n)],
    ["the stream created again above it", exists(150n, 160n)],
  ])("is committed on a none with %s, sent once", async (_, stream) => {
    countNonces();
    const { c, node, s } = await client({ write: uploads(100n, 130n), outcome: answers(none(120n)), stream: answers(stream), status: answers({ applied: 120n }) });
    const r = await c.drop(s);
    expect([r.position, r.outcome.kind]).toEqual([100n, "committed"]);
    expect(node.records).toEqual([dropRecord(s, 1)]);
  });

  // Stream shows every stream missing to a key that cannot see it, a key
  // with its read flag off or a writer with no right: only the owner's
  // reading key, which Status answers, learns its DROP committed.
  it("is a KvRefused none, sent once, on the stream missing to a key Status refuses", async () => {
    const { c, node, s } = await client({
      write: uploads(100n, 130n), outcome: answers(none(120n)), stream: answers(missing(120n)),
      status: () => { throw new ConnectError("Status answers the owner only", Code.PermissionDenied); },
    });
    const e = (await thrown(c.drop(s))) as KvRefused;
    expect([e instanceof KvRefused, e.kind, e.position]).toEqual([true, "none", 100n]);
    expect([node.records.length, node.calls("status").length]).toEqual([1, 1]);
  });

  // As GO-24: a halted, unserved or busy owner says nothing of the DROP,
  // so the wait asks again, Status included, until Status answers.
  it("is committed, sent once, after Status answers a halted, unserved and busy owner", async () => {
    countNonces();
    const { c, node, s } = await client({
      write: uploads(100n, 130n), outcome: answers(none(120n)), stream: answers(missing(120n)),
      status: answers<{ applied: bigint }>(halted(), unserved(), busy(), { applied: 120n }),
    });
    const r = await c.drop(s);
    expect([r.position, r.outcome.kind]).toEqual([100n, "committed"]);
    expect(node.calls("status")).toHaveLength(4);
    expect(node.records).toEqual([dropRecord(s, 1)]);
  });

  it("ends pending at the position, sent once, on any other Status error", async () => {
    const { c, node, s } = await client({
      write: uploads(100n, 130n), outcome: answers(none(120n)), stream: answers(missing(120n)),
      status: () => { throw new ConnectError("internal", Code.Internal); },
    });
    const e = await thrown(c.drop(s));
    expect(e).toBeInstanceOf(KvPendingError);
    expect((e as KvPendingError).position).toBe(100n);
    expect(((e as Error).cause as ConnectError).code).toBe(Code.Internal);
    expect([node.records.length, node.calls("status").length]).toEqual([1, 1]);
    noCleanup(node);
  });

  it("is committed with no Status call on the stream created again above it", async () => {
    const { c, node, s } = await client({ write: uploads(100n, 130n), outcome: answers(none(120n)), stream: answers(exists(150n, 160n)), status: answers({ applied: 160n }) });
    const r = await c.drop(s);
    expect([r.position, r.outcome.kind]).toEqual([100n, "committed"]);
    expect(node.calls("status")).toHaveLength(0);
    expect(node.records).toHaveLength(1);
  });

  it("is re-sent, as a released DROP, on a hole below it", async () => {
    countNonces();
    const outcome = byPosition({ 100: none(120n), 130: none(140n) });
    const { c, node, s } = await client({ write: uploads(100n, 130n), outcome, stream: answers(exists(50n, 120n), missing(140n)), status: answers({ applied: 140n }) });
    const r = await c.drop(s);
    expect([r.position, r.outcome.kind]).toEqual([130n, "committed"]);
    expect(node.records).toEqual([dropRecord(s, 1), dropRecord(s, 2)]);
  });
});
