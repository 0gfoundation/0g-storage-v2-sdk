import { createWriteStream, existsSync } from "node:fs";
import { Writable } from "node:stream";
import { afterEach, describe, expect, it } from "vitest";
import { StorageError } from "../src/errors.js";
import { kvRig, type Rig } from "./support/kvrig.js";
import { uncaughtDuring } from "./support/uncaught.js";

let rig: Rig;
afterEach(async () => { await rig.close(); });

const text = (b: Uint8Array | undefined) => (b === undefined ? undefined : new TextDecoder().decode(b));

async function withStream(o: Parameters<typeof kvRig>[0] = {}) {
  rig = await kvRig({ level: "read", ...o });
  return rig.fake.store.create("s").stream;
}

describe("the KV client's Get", () => {
  it("reads a key at the applied commit, at a commit, and absent", async () => {
    const s = await withStream();
    rig.fake.store.put(s, "k", "one");
    rig.fake.store.put(s, "k", "two");
    expect(await rig.client.get(s, "k")).toEqual({ found: true, version: 2n, at: 2n, value: new TextEncoder().encode("two") });
    expect(text((await rig.client.get(s, new TextEncoder().encode("k"), { at: 1n })).value)).toBe("one");
    expect(await rig.client.get(s, "nothing")).toEqual({ found: false, version: 0n, at: 2n, value: undefined });
    rig.fake.store.put(s, "e", "");
    expect(await rig.client.get(s, "e", { fresh: true })).toMatchObject({ found: true, value: new Uint8Array() });
    for (const seen of rig.fake.seen) expect([seen.method, seen.admitted?.signer]).toEqual(["Get", rig.user]);
  });

  it("writes a value of many parts to a sink as it arrives, function or Writable", async () => {
    const s = await withStream({ partSize: 3 });
    rig.fake.store.put(s, "big", "abcdefghij");
    const parts: string[] = [];
    expect(await rig.client.getTo(s, "big", (c) => { parts.push(text(c)!); })).toEqual({ found: true, version: 1n, at: 1n, size: 10n });
    expect(parts).toEqual(["abc", "def", "ghi", "j"]);
    let got = "";
    const w = new Writable({ write(c: Buffer, _e, cb) { got += c.toString(); cb(); } });
    await rig.client.getTo(s, "big", w);
    expect(got).toBe("abcdefghij");
  });

  it("fails a value whose bytes differ from its size, naming both", async () => {
    const s = await withStream({ shortGet: true });
    rig.fake.store.put(s, "k", "abc");
    await expect(rig.client.get(s, "k")).rejects.toThrow(/2 bytes, its size is 3/);
  });

  it("returns the sink's own error, and ends the call", async () => {
    const s = await withStream({ partSize: 1 });
    rig.fake.store.put(s, "k", "abc");
    const mine = new Error("disk full");
    await expect(rig.client.getTo(s, "k", () => { throw mine; })).rejects.toBe(mine);
  });

  // A Writable emits 'error' a tick after its write callback failed: with no
  // listener of its own, that is an uncaught exception unless getTo listens.
  it("returns a failing Writable's error, and nothing else is thrown; a Writable closed by another fails the read", async () => {
    const s = await withStream({ partSize: 4 });
    rig.fake.store.put(s, "k", "abcdefgh");
    const uncaught = await uncaughtDuring(async () => {
      const w = new Writable({ write(_c, _e, cb) { cb(new Error("disk full")); } });
      await expect(rig.client.getTo(s, "k", w)).rejects.toThrow("disk full");
    }, 50);
    expect(uncaught).toEqual([]);
    const closed = new Writable({ write() {} });
    closed.destroy();
    await expect(rig.client.getTo(s, "k", closed)).rejects.toThrow(StorageError);
  });

  // fs.WriteStream closes its fd before it emits 'error', after the write
  // callback: getTo must still hold a listener when the 'error' comes.
  it.skipIf(!existsSync("/dev/full"))("returns ENOSPC from a file stream on a full disk, and nothing else is thrown", async () => {
    const s = await withStream({ partSize: 4 });
    rig.fake.store.put(s, "k", "abcdefgh");
    let got: unknown;
    const uncaught = await uncaughtDuring(async () => {
      got = await rig.client.getTo(s, "k", createWriteStream("/dev/full")).catch((e: unknown) => e);
    });
    expect((got as NodeJS.ErrnoException).code).toBe("ENOSPC");
    expect(uncaught).toEqual([]);
  });

  it("returns the error of a Writable that destroys on a timer, and nothing else is thrown", async () => {
    const s = await withStream({ partSize: 4 });
    rig.fake.store.put(s, "k", "abcdefgh");
    const w = new Writable({
      write(_c, _e, cb) { setImmediate(() => cb(new Error("disk full"))); },
      destroy(err, cb) { setTimeout(() => cb(err), 20); },
    });
    let got: unknown;
    const uncaught = await uncaughtDuring(async () => {
      got = await rig.client.getTo(s, "k", w).catch((e: unknown) => e);
    });
    expect((got as Error).message).toBe("disk full");
    expect(uncaught).toEqual([]);
  });

  it("is refused a stream id that is not 16 bytes", async () => {
    await withStream();
    await expect(rig.client.get(new Uint8Array(3), "k")).rejects.toThrow(StorageError);
  });
});

describe("the KV client's Scan", () => {
  const keys = async (it: AsyncIterable<{ key: Uint8Array }>) => {
    const out: string[] = [];
    for await (const e of it) out.push(text(e.key)!);
    return out;
  };

  it("pages at one snapshot: later commits never show in its later pages", async () => {
    const s = await withStream();
    for (let i = 0; i < 5; i++) rig.fake.store.put(s, `k${i}`, "v");
    const it = rig.client.scan(s, { pageSize: 2 });
    const seen: string[] = [];
    for await (const e of it) {
      seen.push(text(e.key)!);
      if (seen.length === 1) {
        rig.fake.store.put(s, "k0b", "new");
        rig.fake.store.put(s, "k9", "new");
      }
    }
    expect(seen).toEqual(["k0", "k1", "k2", "k3", "k4"]);
    expect(it.at).toBe(5n);
    expect(rig.fake.methods()).toEqual(["Scan", "Scan", "Scan"]);
  });

  it("bounds a scan by range, prefix, limit and order", async () => {
    const s = await withStream();
    for (const k of ["a1", "a2", "b1", "b2", "c1"]) rig.fake.store.put(s, k, "v");
    expect(await keys(rig.client.scan(s, { prefix: "b" }))).toEqual(["b1", "b2"]);
    expect(await keys(rig.client.scan(s, { from: "a2", to: "c1" }))).toEqual(["a2", "b1", "b2"]);
    expect(await keys(rig.client.scan(s, { reverse: true, limit: 2 }))).toEqual(["c1", "b2"]);
    expect(await keys(rig.client.scan(s, { at: 2n }))).toEqual(["a1", "a2"]);
    rig.fake.store.put(s, "d1", "v");
    expect(await keys(rig.client.scan(s, { fresh: true, prefix: "d" }))).toEqual(["d1"]);
  });

  it("asks for no more than its limit, and reads a value beyond the inline limit at the scan's commit", async () => {
    const s = await withStream({ inlineMax: 4 });
    rig.fake.store.put(s, "small", "abc");
    rig.fake.store.put(s, "zbig", "0123456789");
    const it = rig.client.scan(s, {});
    const entries = [];
    for await (const e of it) entries.push(e);
    expect(entries.map((e) => [text(e.key), e.inline, e.size])).toEqual([["small", true, 3n], ["zbig", false, 10n]]);
    rig.fake.store.put(s, "zbig", "later");
    expect(text(await it.value(entries[0]!))).toBe("abc");
    expect(text(await it.value(entries[1]!))).toBe("0123456789");
    const one = rig.client.scan(s, { limit: 1, pageSize: 500 });
    expect(await keys(one)).toEqual(["small"]);
  });

  it("refuses a negative or fractional limit before sending anything", async () => {
    const s = await withStream();
    await expect(keys(rig.client.scan(s, { limit: -1 }))).rejects.toThrow(/limit/);
    await expect(keys(rig.client.scan(s, { pageSize: 1.5 }))).rejects.toThrow(/pageSize/);
    expect(rig.fake.seen).toEqual([]);
  });
});
