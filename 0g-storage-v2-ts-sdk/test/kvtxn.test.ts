import { Readable } from "node:stream";
import { Code } from "@connectrpc/connect";
import { afterEach, describe, expect, it } from "vitest";
import { RefusedError, StorageError } from "../src/errors.js";
import { Outcome } from "../src/gen/kv/v1/kv_pb.js";
import { RefusalReason } from "../src/gen/layout/v1/layout_pb.js";
import { KvAbortError, KvLevelError, KvTxnDoneError, KvUnknownOutcomeError } from "../src/kv/errors.js";
import { keyHash } from "./support/kvstore.js";
import { kvRig, type Rig } from "./support/kvrig.js";
import { hex } from "./support/vectors.js";

let rig: Rig;
afterEach(async () => { await rig.close(); });

const enc = (s: string) => new TextEncoder().encode(s);
const text = (b: Uint8Array | undefined) => (b === undefined ? undefined : new TextDecoder().decode(b));
async function* chunks(...parts: string[]) { for (const p of parts) yield enc(p); }

async function withStream() {
  rig = await kvRig({ level: "write" });
  return rig.fake.store.create("s").stream;
}

describe("a KV transaction", () => {
  it("reads at its snapshot, sees its own writes, and commits them in one call", async () => {
    const s = await withStream();
    rig.fake.store.put(s, "a", "1");
    const t = await rig.client.begin();
    expect(t.snapshot).toBe(1n);
    expect(text((await t.get(s, "a")).value)).toBe("1");
    t.put(s, "b", "2");
    t.delete(s, "a");
    expect(text((await t.get(s, "b")).value)).toBe("2");
    expect(await t.get(s, "a")).toEqual({ found: false, version: 0n, at: 1n, value: undefined });
    expect(await t.commit()).toBe(2n);
    expect(text((await rig.client.get(s, "b")).value)).toBe("2");
    expect((await rig.client.get(s, "a")).found).toBe(false);
    const h = rig.fake.headers[0]!;
    expect(h.snapshot).toBe(1n);
    expect(h.reads.map((r) => [hex(r.stream), r.keys.map(text), r.wholeStream])).toEqual([[hex(s), ["a"], false]]);
  });

  it("commits a transaction that wrote nothing at its snapshot, with no upload", async () => {
    const s = await withStream();
    rig.fake.store.put(s, "a", "1");
    const t = await rig.client.begin();
    await t.get(s, "a");
    expect(await t.commit()).toBe(1n);
    expect(rig.fake.records.size).toBe(0);
  });

  it("draws a fresh 16-byte salt for each Commit", async () => {
    const s = await withStream();
    for (let i = 0; i < 2; i++) {
      const t = await rig.client.begin();
      t.put(s, "k", String(i));
      await t.commit();
    }
    const [a, b] = rig.fake.headers.map((h) => h.salt);
    expect([a!.length, b!.length]).toEqual([16, 16]);
    expect(hex(a!)).not.toBe(hex(b!));
  });

  it("writes a value from a source of the size it names, and fails one shorter or longer before any upload", async () => {
    const s = await withStream();
    const t = await rig.client.begin();
    t.putStream(s, "big", chunks("ab", "cde"), 5);
    await expect(t.get(s, "big")).rejects.toThrow(/source/);
    await t.commit();
    expect(text((await rig.client.get(s, "big")).value)).toBe("abcde");
    const short = await rig.client.begin();
    short.putStream(s, "k", chunks("ab"), 3n);
    await expect(short.commit()).rejects.toThrow(/ended 1 bytes short/);
    const long = await rig.client.begin();
    long.putStream(s, "k", chunks("abcd"), 3n);
    await expect(long.commit()).rejects.toThrow(/more than its size, 3 bytes/);
    expect(rig.fake.records.size).toBe(1);
    expect((await rig.client.get(s, "k")).found).toBe(false);
  });

  it("is spent once its Commit returned", async () => {
    const s = await withStream();
    const t = await rig.client.begin();
    t.put(s, "k", "v");
    await t.commit();
    expect(() => t.put(s, "k", "w")).toThrow(KvTxnDoneError);
    await expect(t.commit()).rejects.toThrow(KvTxnDoneError);
    await expect(t.get(s, "k")).rejects.toThrow(KvTxnDoneError);
  });

  it("aborts as the layout decides: a conflict names its commit, stream and key; a refusal its reason", async () => {
    const s = await withStream();
    const t = await rig.client.begin();
    await t.get(s, "k");
    rig.fake.store.put(s, "k", "theirs");
    t.put(s, "j", "mine");
    const c = await t.commit().catch((e: unknown) => e) as KvAbortError;
    expect(c).toBeInstanceOf(KvAbortError);
    expect([c.outcome, c.commit, hex(c.stream), hex(c.key)]).toEqual(["CONFLICT", 1n, hex(s), hex(keyHash(enc("k")))]);
    rig.fake.script.push({ outcome: Outcome.REFUSED, reason: RefusalReason.NOT_A_WRITER });
    const r = await rig.client.begin();
    r.put(s, "j", "mine");
    const e = await r.commit().catch((x: unknown) => x) as KvAbortError;
    expect([e.outcome, e.refusal?.reason, e.detail]).toEqual(["REFUSED", "NOT_A_WRITER", "scripted"]);
  });

  it("reports an unknown outcome naming its record, which resolve answers", async () => {
    const s = await withStream();
    rig.fake.script.push({ unknown: true });
    const t = await rig.client.begin();
    t.put(s, "k", "v");
    const u = await t.commit().catch((e: unknown) => e) as KvUnknownOutcomeError;
    expect(u).toBeInstanceOf(KvUnknownOutcomeError);
    expect(u.record).toBe(1n);
    expect(await u.resolve()).toBe(1n);
    expect(text((await rig.client.get(s, "k")).value)).toBe("v");
    // A known outcome leaves nothing to resolve.
    await expect(t.resolve()).rejects.toThrow(/no unknown outcome/);
    const last = rig.fake.headers.at(-1)!;
    expect([last.record, last.declaration]).toEqual([1n, new Uint8Array([7])]);
  });

  it("reports a call that broke after its upload as an unknown outcome, and a resolve that finds none as unknown again", async () => {
    const s = await withStream();
    rig.fake.script.push({ breakAfterUploaded: true });
    const t = await rig.client.begin();
    t.put(s, "k", "v");
    const u = await t.commit().catch((e: unknown) => e) as KvUnknownOutcomeError;
    expect(u).toBeInstanceOf(KvUnknownOutcomeError);
    const again = await u.resolve().catch((e: unknown) => e) as KvUnknownOutcomeError;
    expect(again).toBeInstanceOf(KvUnknownOutcomeError);
    expect(again.record).toBe(u.record);
  });

  it("has no outcome to resolve before an unknown one", async () => {
    await withStream();
    const t = await rig.client.begin();
    await expect(t.resolve()).rejects.toThrow(/no unknown outcome/);
  });
});

describe("a KV transaction's Scan", () => {
  const keys = async (it: AsyncIterable<{ key: Uint8Array; value: Uint8Array | undefined }>) => {
    const out: string[] = [];
    for await (const e of it) out.push(`${text(e.key)}=${text(e.value) ?? "?"}`);
    return out;
  };

  it("merges its own writes over the snapshot's keys, and reads the whole stream", async () => {
    const s = await withStream();
    for (const k of ["a", "b", "c", "d"]) rig.fake.store.put(s, k, k);
    const t = await rig.client.begin();
    t.put(s, "b", "B");
    t.put(s, "bb", "new");
    t.delete(s, "c");
    t.put(s, "z", "outside");
    expect(await keys(t.scan(s, { to: "e" }))).toEqual(["a=a", "b=B", "bb=new", "d=d"]);
    expect(await keys(t.scan(s, { reverse: true, limit: 3 }))).toEqual(["z=outside", "d=d", "bb=new"]);
    expect(await keys(t.scan(s, { prefix: "b" }))).toEqual(["b=B", "bb=new"]);
    // A limit reads no further than it needs, even past buffered deletes.
    expect(await keys(t.scan(s, { limit: 2 }))).toEqual(["a=a", "b=B"]);
    rig.fake.store.put(s, "e", "theirs");
    await expect(t.commit()).rejects.toMatchObject({ outcome: "CONFLICT" });
    expect(rig.fake.headers.at(-1)!.reads.map((r) => r.wholeStream)).toEqual([true]);
  });

  it("scans its writes alone at commit 0, and cannot read back a source write", async () => {
    rig = await kvRig({ level: "write" });
    const s = rig.fake.store.create("s").stream;
    const t = await rig.client.begin();
    expect(t.snapshot).toBe(0n);
    t.putStream(s, "src", [new TextEncoder().encode("abc")], 3);
    const it = t.scan(s);
    const all = [];
    for await (const e of it) all.push(e);
    expect(all.map((e) => [text(e.key), e.inline, e.size])).toEqual([["src", false, 3n]]);
    await expect(it.value(all[0]!)).rejects.toThrow(/source/);
    expect(rig.fake.methods().filter((m) => m === "Scan")).toEqual([]);
  });

  it("is spent once its Commit returned", async () => {
    const s = await withStream();
    const t = await rig.client.begin();
    await t.commit();
    await expect(keys(t.scan(s))).rejects.toThrow(KvTxnDoneError);
  });
});

// A value far above the HTTP/2 window is still being sent when the Commit
// fails: the failure is the call's, with its class and code, never the
// source's (kv-remote-access-design.md §10, §5.3).
describe("a Commit that fails while its source is still being sent", () => {
  const CHUNK = 256 * 1024;
  const N = 16;
  const big = () => Array.from({ length: N }, (_, i) => new Uint8Array(CHUNK).fill(i));

  it("is a read-level key's KvLevelError, from any kind of source, and the source is closed", async () => {
    rig = await kvRig({ level: "read" });
    const s = rig.fake.store.create("s").stream;
    let closed = false;
    const gen = async function* () { try { for (const c of big()) yield c; } finally { closed = true; } };
    for (const src of [gen(), big(), Readable.from(big())]) {
      const t = await rig.client.begin();
      t.putStream(s, "k", src as AsyncIterable<Uint8Array>, N * CHUNK);
      await expect(t.commit()).rejects.toSatisfy((e) => e instanceof KvLevelError && e.level === "read" && e.needs === "write");
    }
    expect(closed).toBe(true);
  });

  it("is a stale statement's RefusedError, which sets the clock", async () => {
    let skew = 0;
    rig = await kvRig({ level: "write", nowMs: () => Date.now() + skew });
    const s = rig.fake.store.create("s").stream;
    const t = await rig.client.begin();
    skew = 600_000;
    t.putStream(s, "k", big(), N * CHUNK);
    await expect(t.commit()).rejects.toSatisfy((e) => e instanceof RefusedError && e.reason === "AUTHORIZATION_EXPIRED");
    const before = rig.fake.methods().length;
    await rig.client.status();
    expect(rig.fake.methods().slice(before)).toEqual(["Status"]);
  });

  it("is the caller's abort as a Canceled call, never the source failing", async () => {
    rig = await kvRig({ level: "write" });
    const s = rig.fake.store.create("s").stream;
    const t = await rig.client.begin();
    let release!: () => void;
    rig.fake.holdCommit = new Promise((r) => { release = r; });
    const ac = new AbortController();
    setTimeout(() => ac.abort(new Error("caller gave up")), 100);
    t.putStream(s, "k", big(), N * CHUNK);
    const err = await t.commit({ signal: ac.signal }).catch((e: unknown) => e) as StorageError;
    release();
    expect(err).toBeInstanceOf(StorageError);
    expect(err.message).not.toContain("the value of");
    expect(err.code).toBe(Code.Canceled);
  });

  it("is the source's own error when the source fails", async () => {
    rig = await kvRig({ level: "write" });
    const s = rig.fake.store.create("s").stream;
    const t = await rig.client.begin();
    t.putStream(s, "k", (async function* () { yield enc("a"); throw new Error("disk read"); })(), 2);
    await expect(t.commit()).rejects.toThrow('kv: the value of "k" failed: disk read');
  });
});
