import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import { dataHashOf, leaf, root, toHex } from "../src/datahash.js";
import { IntegrityError, NotAvailableError, RelayerError, StorageError, UsageError, type ProbeFailure } from "../src/errors.js";
import { uploadRelayed } from "../src/relayed.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import { openSource } from "../src/source.js";
import type { Tuning } from "../src/tuning.js";
import type { UploadOptions } from "../src/upload.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer } from "./support/relayer.js";
import { unhex } from "./support/vectors.js";

const key = unhex("77".repeat(32));
const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);
// The data hash of data at the fake's 4-byte chunks.
const hashOf = (data: Uint8Array) => {
  const leaves = [];
  for (let i = 0; i < data.length; i += 4) leaves.push(leaf(data.subarray(i, i + 4)));
  return toHex(dataHashOf(4n, BigInt(data.length), root(leaves)));
};

const closers: (() => Promise<void>)[] = [];
afterEach(async () => { for (const c of closers.splice(0)) await c(); });

// relayed is a fake relayer and an upload through it, parts of two 4-byte
// chunks, three at once.
async function relayed(tuning: Partial<Tuning> = {}) {
  const fake = new FakeRelayer();
  await fake.start();
  const t: Tuning = { ...fast, relayerPartBytes: 8, relayerPartsInFlight: 3, ...tuning };
  const r = new RelayerClient(relayerURL(fake.url), fake.domain, key, t);
  closers.push(async () => { await r.close(); await fake.close(); });
  const up = async (data: Uint8Array, opts: UploadOptions = {}) => uploadRelayed(r, await openSource(data), t, opts);
  return { fake, up };
}

const parts = (calls: string[]) => calls.filter((c) => c.startsWith("part")).sort((a, b) => Number(a.slice(5)) - Number(b.slice(5)));

describe("uploadRelayed", () => {
  it("refuses a source that no longer hashes to the data hash asked for, before beginning", async () => {
    const fake = new FakeRelayer();
    await fake.start();
    const r = new RelayerClient(relayerURL(fake.url), fake.domain, key, fast);
    closers.push(async () => { await r.close(); await fake.close(); });
    const data = bytes(10);
    const err = await uploadRelayed(r, await openSource(data), fast, {}, new Uint8Array(32).fill(7)).catch((e) => e);
    expect(err).toBeInstanceOf(IntegrityError);
    expect(fake.calls).toEqual([]);
    expect(await uploadRelayed(r, await openSource(data), fast, {}, unhex(hashOf(data)))).toMatchObject({ dataHash: hashOf(data), dedup: false });
  });

  it("begins, sends the parts three at a time, and completes", async () => {
    const { fake, up } = await relayed();
    // The first parts are held until three are in flight, or two seconds.
    let arrived = 0;
    let release!: () => void;
    const three = new Promise<void>((r) => { release = r; setTimeout(r, 2_000); });
    fake.onPart = () => {
      if (++arrived === 3) release();
      return { hold: three };
    };
    const data = bytes(38); // ten chunks, the last of two bytes: five parts
    expect(await up(data)).toEqual({ fileId: 1n, dataHash: hashOf(data), dedup: false });
    expect(fake.calls[0]).toBe("begin");
    expect(parts(fake.calls)).toEqual(["part 0", "part 2", "part 4", "part 6", "part 8"]);
    expect(fake.calls.at(-1)).toBe("complete");
    expect(fake.maxPartsInFlight).toBe(3);
    const u = fake.upload(1n);
    expect([u.status, u.user, u.stored.size]).toEqual(["AVAILABLE", addressOf(key), 10]);
    expect(fake.begins).toEqual([{ resume: false, moved: [] }]);
  });

  it("cuts parts at the relayer's largest part, whole chunks", async () => {
    const { fake, up } = await relayed({ relayerPartBytes: 64 << 20 });
    fake.maxPartBytes = 13; // three chunks
    await up(bytes(28));
    expect(parts(fake.calls)).toEqual(["part 0", "part 3", "part 6"]);
  });

  it("writes nothing for content the user already stored", async () => {
    const { fake, up } = await relayed();
    await up(bytes(12));
    fake.calls.length = 0;
    expect(await up(bytes(12))).toEqual({ fileId: 1n, dataHash: hashOf(bytes(12)), dedup: true });
    expect(fake.calls).toEqual(["begin"]);
  });

  it("completes an empty file at once", async () => {
    const { fake, up } = await relayed();
    expect(await up(new Uint8Array())).toMatchObject({ fileId: 1n, dedup: false });
    expect(fake.calls).toEqual(["begin", "complete"]);
    expect(fake.upload(1n).status).toBe("AVAILABLE");
  });

  it("sends only the chunks a run cut short left missing", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    fake.onPart = (_u, from) => (from === 4 ? { store: 0, refuse: { status: 409, code: "ResourceExhausted", reason: "RETRY_BUDGET" } } : undefined);
    await expect(up(bytes(24))).rejects.toThrow(RelayerError);
    fake.onPart = undefined;
    fake.calls.length = 0;
    await up(bytes(24));
    expect(fake.calls).toEqual(["begin", "part 4", "complete"]);
  });

  it("reports progress as parts store chunks", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    const seen: number[] = [];
    await up(bytes(20), { onProgress: (p) => { seen.push(p.chunksDone); expect(p).toMatchObject({ fileId: 1n, chunks: 5 }); } });
    expect(seen).toEqual([2, 4, 5]);
    expect(fake.upload(1n).status).toBe("AVAILABLE");
  });

  it("signs at the relayer's clock once a stale statement shows its own lags an hour", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    fake.skewMs = 3_600_000;
    await up(bytes(16));
    expect(fake.calls).toEqual(["begin", "begin", "part 0", "part 2", "complete"]);
    expect(fake.upload(1n).status).toBe("AVAILABLE");
  });

  it("refuses a file larger than the layout takes, before hashing it", async () => {
    const { fake, up } = await relayed();
    fake.maxFileSize = 8n;
    await expect(up(bytes(9))).rejects.toThrow(UsageError);
    expect(fake.calls).toEqual([]);
  });
});

describe("uploadRelayed resumes", () => {
  it("sends a part that ended early again for the chunks it did not store", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    let cut = false;
    fake.onPart = (_u, from) => {
      if (from !== 0 || cut) return undefined;
      cut = true;
      return { store: 1, refuse: { status: 503, code: "DeadlineExceeded", reason: "PART_TIMEOUT", retry: true } };
    };
    await up(bytes(16));
    expect(fake.calls).toEqual(["begin", "part 0", "part 1", "part 2", "complete"]);
    expect(fake.upload(1n).status).toBe("AVAILABLE");
  });

  it("sends a part no answer came back to again, whole", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    let hung = false;
    fake.onPart = (_u, from) => (from === 2 && !hung ? ((hung = true), { store: 0, hangUp: true }) : undefined);
    await up(bytes(16));
    expect(fake.calls).toEqual(["begin", "part 0", "part 2", "part 2", "complete"]);
  });

  it("sends a part that failed after sending for longer than the wait again: the wait runs from the first failure since a part stored a chunk", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1, controlPlaneWaitMs: 100 });
    const failed = new Set<number>();
    fake.onPart = (_u, from) => {
      if (failed.has(from)) return undefined;
      failed.add(from);
      // Part 0 is refused at once, and stored when sent again; part 2's
      // connection drops after it has been sending for three times the wait.
      if (from === 0) return { store: 0, refuse: { status: 503, code: "Unavailable", reason: "AT_CAPACITY", retry: true } };
      return { store: 0, delayMs: 300, hangUp: true };
    };
    await up(bytes(16));
    expect(fake.calls).toEqual(["begin", "part 0", "part 0", "part 2", "part 2", "complete"]);
  });

  it("carries the chunks that moved to complete", async () => {
    const { fake, up } = await relayed();
    fake.onPart = (_u, from) => (from === 0 ? { move: new Map([[1, 99n]]) } : undefined);
    await up(bytes(16));
    expect(fake.completes).toEqual([[[1, "99"]]]);
    expect(fake.upload(1n).status).toBe("AVAILABLE");
  });

  it("begins again for a fresh permission when a part's is stale, with the moved map", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    fake.onPart = (u, from) => {
      if (from !== 0) return undefined;
      u.minted++; // as if the relayer's key rotated after this part
      return { move: new Map([[1, 99n]]) };
    };
    await up(bytes(16));
    expect(fake.begins).toEqual([{ resume: false, moved: [] }, { resume: true, moved: [[1, "99"]] }]);
    expect(fake.partMints).toEqual([1, 1, 3]);
    expect(fake.calls).toEqual(["begin", "part 0", "part 2", "begin", "part 2", "complete"]);
    expect(fake.completes).toEqual([[[1, "99"]]]);
  });

  it("signs a part again at the corrected clock when its own falls an hour behind mid-upload, and goes on from where it was", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    fake.onPart = (_u, from) => {
      if (from === 0) fake.skewMs = 3_600_000;
      return undefined;
    };
    expect(await up(bytes(16))).toMatchObject({ fileId: 1n, dedup: false });
    expect(fake.calls).toEqual(["begin", "part 0", "part 2", "part 2", "complete"]);
  });

  it("gives up once begins in a row bring permissions refused before anything is stored", async () => {
    const { fake, up } = await relayed();
    fake.onPart = () => ({ store: 0, refuse: { status: 409, code: "FailedPrecondition", reason: "CAPABILITY_STALE" } });
    await expect(up(bytes(16))).rejects.toThrow(/refused the write permission of 3 begins in a row/);
    expect(fake.calls.filter((c) => c === "begin")).toHaveLength(3);
  });

  it("drops a moved map the relayer refuses, and sends the chunks it named again", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    fake.onPart = (u, from) => {
      if (from !== 0 || u.minted > 1) return undefined;
      u.minted++;
      return { move: new Map([[1, 99n]]) };
    };
    fake.onBegin = (u) => { if (fake.begins.length === 2) u.issued.delete(99n); }; // the position no longer the file's
    await up(bytes(16));
    expect(fake.begins.map((b) => b.moved)).toEqual([[], [[1, "99"]], []]);
    expect(fake.calls).toEqual(["begin", "part 0", "part 2", "begin", "begin", "part 1", "part 3", "complete"]);
    expect(fake.completes).toEqual([[]]);
  });

  it("begins again each time the upload has run relayerRebeginMs, however often, while parts store", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1, relayerRebeginMs: 30 });
    fake.onPart = () => ({ delayMs: 20 });
    await up(bytes(128));
    expect(fake.begins.length - 1).toBeGreaterThan(fast.relayerBeginAttempts); // more begins again than a stale permission is allowed
    expect(fake.begins.slice(1).every((b) => b.resume)).toBe(true);
    expect(fake.upload(1n).status).toBe("AVAILABLE");
  });

  it("sends what a completion found missing, and completes again", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    let lost = false;
    fake.onComplete = (u) => {
      if (lost) return undefined;
      lost = true;
      u.stored.delete(3); // a replica lost chunk 3
      return undefined;
    };
    const seen: number[] = [];
    await up(bytes(16), { onProgress: (p) => seen.push(p.chunksDone) });
    expect(fake.calls.slice(-3)).toEqual(["complete", "part 3", "complete"]);
    expect(seen).toEqual([2, 4, 4]); // chunk 3 counted again once stored again
    expect(fake.upload(1n).status).toBe("AVAILABLE");
  });

  it("forgets where a chunk moved once it is stored where it belongs", async () => {
    const { fake, up } = await relayed();
    fake.onPart = (_u, from) => (from === 0 && fake.completes.length === 0 ? { move: new Map([[1, 99n]]) } : undefined);
    fake.onComplete = (u) => {
      if (fake.completes.length === 1) u.stored.delete(1); // the moved copy lost
      return undefined;
    };
    await up(bytes(16));
    expect(fake.calls.slice(-3)).toEqual(["complete", "part 1", "complete"]);
    expect(fake.completes).toEqual([[[1, "99"]], []]);
  });

  it("answers a completion that stays incomplete, or unreachable, as NotAvailableError", async () => {
    const { fake, up } = await relayed();
    fake.onComplete = (u) => { u.stored.delete(0); return undefined; };
    const err = await up(bytes(8)).catch((e) => e);
    expect(err).toBeInstanceOf(NotAvailableError);
    expect(err).toMatchObject({ fileId: 1n, attempts: fast.completeAttempts, failures: [] });
    expect(err.cause).toMatchObject({ answer: { reason: "INCOMPLETE" } });
    const { fake: f2, up: up2 } = await relayed();
    f2.onComplete = () => ({ status: 503, code: "Unavailable", reason: "PROBE_UNREACHABLE", retry: true });
    const err2 = await up2(bytes(8)).catch((e) => e);
    expect(err2).toBeInstanceOf(NotAvailableError);
    expect(f2.calls.filter((c) => c === "complete").length).toBeGreaterThan(1); // the wait was ridden out first
  });

  it("answers a replica holding other bytes as a direct completion does: NotAvailableError, with a hash mismatch among its failures", async () => {
    const { fake, up } = await relayed();
    fake.onComplete = () => ({ status: 409, code: "FailedPrecondition", reason: "HASH_MISMATCH" });
    const err = await up(bytes(8)).catch((e) => e);
    expect(err).toBeInstanceOf(NotAvailableError);
    expect(err).toMatchObject({ fileId: 1n, attempts: 1 });
    expect(err.failures.some((f: ProbeFailure) => f.hashMismatch)).toBe(true);
    expect(err.cause).toMatchObject({ answer: { reason: "HASH_MISMATCH" } });
    expect(fake.calls.filter((c) => c === "complete")).toHaveLength(1); // final: positions are written once
  });

  it("answers an upload completed meanwhile as this upload completed, though the begin after it answers a dedup", async () => {
    const { fake, up } = await relayed();
    fake.onComplete = (u) => { u.status = "AVAILABLE"; return { status: 409, code: "FailedPrecondition", reason: "NOT_PENDING" }; };
    expect(await up(bytes(8))).toMatchObject({ fileId: 1n, dedup: false });
    expect(fake.calls.slice(-2)).toEqual(["complete", "begin"]);
  });

  it("answers an upload its begin completed, every chunk stored by parts whose answers did not say so, as completed, not a dedup", async () => {
    const { fake, up } = await relayed({ relayerPartsInFlight: 1 });
    let stale = false;
    fake.onPart = (_u, from) => {
      if (from !== 2 || stale) return undefined;
      stale = true;
      return { refuse: { status: 409, code: "FailedPrecondition", reason: "CAPABILITY_STALE" } };
    };
    expect(await up(bytes(16))).toEqual({ fileId: 1n, dataHash: hashOf(bytes(16)), dedup: false });
    expect(fake.calls).toEqual(["begin", "part 0", "part 2", "begin"]);
  });
});

describe("uploadRelayed fails", () => {
  it.each([
    ["a begin's missing past the end", (f: FakeRelayer) => { f.onBegun = (a) => { a.missing = [[0, 5]]; }; }],
    ["a begin's missing reversed", (f: FakeRelayer) => { f.onBegun = (a) => { a.missing = [[1, 0]]; }; }],
    ["a begin's chunks", (f: FakeRelayer) => { f.onBegun = (a) => { a.chunks = 3; }; }],
    ["a part's stored past the end", (f: FakeRelayer) => { f.onWritten = (w) => { w.stored = [[0, 5]]; }; }],
    ["an INCOMPLETE's missing past the end", (f: FakeRelayer) => {
      f.onComplete = () => ({ status: 409, code: "FailedPrecondition", reason: "INCOMPLETE", missing: [[1, 5]] });
    }],
  ])("on %s, as the relayer's malformed answer", async (_name, set) => {
    const { fake, up } = await relayed();
    set(fake);
    const err = await up(bytes(8)).catch((e) => e);
    expect(err).toBeInstanceOf(StorageError);
    expect(err.message).toMatch(/malformed/);
  });

  it("on a chunk changed since it was hashed, before sending it", async () => {
    const { fake } = await relayed();
    const r = new RelayerClient(relayerURL(fake.url), fake.domain, key, { ...fast, relayerPartBytes: 8 });
    closers.push(() => r.close());
    let reads = 0;
    const src = { size: 8n, read: async () => (++reads > 2 ? bytes(8, 9) : bytes(4)), grewPastSize: async () => false, close: async () => {} };
    await expect(uploadRelayed(r, src, { ...fast, relayerPartBytes: 8 })).rejects.toThrow(IntegrityError);
    expect(fake.calls).toEqual(["begin"]);
  });

  it("on a file that grew since it was hashed, before completing", async () => {
    const { fake } = await relayed();
    const r = new RelayerClient(relayerURL(fake.url), fake.domain, key, { ...fast, relayerPartBytes: 8 });
    closers.push(() => r.close());
    const src = { size: 8n, read: async (o: bigint, n: number) => bytes(8).subarray(Number(o), Number(o) + n), grewPastSize: async () => true, close: async () => {} };
    await expect(uploadRelayed(r, src, { ...fast, relayerPartBytes: 8 })).rejects.toThrow(/grew/);
    expect(fake.calls).not.toContain("complete");
  });

  it("before hashing, through a relayer of another signing domain", async () => {
    const { fake } = await relayed();
    const r = new RelayerClient(relayerURL(fake.url), { ...fake.domain, chainId: 1n }, key, fast);
    closers.push(() => r.close());
    let reads = 0;
    const src = { size: 8n, read: async () => { reads++; return bytes(4); }, grewPastSize: async () => false, close: async () => {} };
    await expect(uploadRelayed(r, src, fast)).rejects.toThrow(UsageError);
    expect([reads, fake.calls.length]).toEqual([0, 0]);
  });

  it("on a relayer cutting at another chunk size than it reported", async () => {
    const { fake, up } = await relayed();
    fake.onBegin = () => { fake.chunkSize = 8n; };
    await expect(up(bytes(16))).rejects.toThrow(/cut at 8 bytes/);
  });

  it("once a part fails in a way that may pass for longer than the wait, waiting its Retry-After first", async () => {
    const { fake, up } = await relayed({ controlPlaneWaitMs: 1_500 });
    const sent: number[] = [];
    fake.onPart = () => { sent.push(Date.now()); return { store: 0, refuse: { status: 503, code: "Unavailable", reason: "AT_CAPACITY", retry: true, retryAfter: 1 } }; };
    const err = await up(bytes(8)).catch((e) => e);
    expect(err).toMatchObject({ status: 503, answer: { reason: "AT_CAPACITY" } });
    expect(sent).toHaveLength(2);
    expect(sent[1]! - sent[0]!).toBeGreaterThanOrEqual(1_000);
  });

  it("on a refusal for good, ending the parts in flight and starting no more", async () => {
    const { fake, up } = await relayed();
    fake.onPart = (_u, from) => (from === 2 ? { store: 0, refuse: { status: 402, code: "FailedPrecondition", reason: "ACCOUNT", accountReason: "no_funds" } } : { delayMs: 3_000 });
    const start = Date.now();
    const err = await up(bytes(40)).catch((e) => e);
    expect(err).toMatchObject({ status: 402, answer: { reason: "ACCOUNT", accountReason: "no_funds" } });
    expect(Date.now() - start).toBeLessThan(2_000); // the parts in flight did not run out their 3 s
    expect(parts(fake.calls).every((c) => ["part 0", "part 2", "part 4"].includes(c))).toBe(true);
  });

  it("when its signal fires, with the signal's reason", async () => {
    const { fake, up } = await relayed();
    fake.onPart = () => ({ delayMs: 200 });
    const ac = new AbortController();
    const reason = new Error("stopped");
    setTimeout(() => ac.abort(reason), 30);
    await expect(up(bytes(40), { signal: ac.signal })).rejects.toBe(reason);
  });
});

