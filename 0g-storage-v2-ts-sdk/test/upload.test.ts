import { appendFile, mkdtemp, readdir, rm, truncate, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Readable } from "node:stream";
import { afterEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { dataHashOf, leaf, root, toHex } from "../src/datahash.js";
import type { Env } from "../src/env.js";
import { IntegrityError, NotAvailableError, RefusedError, StorageError, UsageError, layoutRefusal } from "../src/errors.js";
import { CompleteUploadResponseSchema, FileStatus, RefusalReason as LayoutReason } from "../src/gen/layout/v1/layout_pb.js";
import { EntryState, RefusalReason as NodeReason } from "../src/gen/storage/v1/storage_pb.js";
import { MAX_CHUNKS_PER_FILE } from "../src/layout.js";
import { openSource } from "../src/source.js";
import { DEFAULT_TUNING } from "../src/tuning.js";
import { uploadFile } from "../src/upload.js";
import { FakeCluster } from "./support/cluster.js";
import { fast, layoutRefused, nodeRefused, unavailable } from "./support/fakes.js";

const USER = "0x00000000000000000000000000000000000000aa";
const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);
const upload = async (c: FakeCluster, data: Uint8Array, env = c.env()) => uploadFile(env, USER, await openSource(data), {});
const twoStripes = () => new FakeCluster([[1, 2, 3], [4, 5, 6]]);
const unhexed = (h: string) => new Uint8Array(Buffer.from(h, "hex"));

// ownTmpdir points the temporary directory, where spools land, at a fresh
// one for the rest of the test: other runs' spools land in the shared one
// meanwhile, so only a directory of its own can be counted.
async function ownTmpdir(): Promise<string> {
  const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
  vi.stubEnv("TMPDIR", dir);
  onTestFinished(async () => {
    vi.unstubAllEnvs();
    await rm(dir, { recursive: true, force: true });
  });
  return dir;
}

describe("uploadFile", () => {
  it("writes every chunk to every replica, head to tail, and completes", async () => {
    const c = twoStripes();
    const data = bytes(10); // chunks of 4, 4 and 2 bytes
    const got = await upload(c, data);
    expect(got.dedup).toBe(false);
    expect(got.dataHash).toBe(toHex(dataHashOf(4n, 10n, root([leaf(data.subarray(0, 4)), leaf(data.subarray(4, 8)), leaf(data.subarray(8))]))));
    expect(c.files[0]!.status).toBe(FileStatus.AVAILABLE);
    for (const [i, pos] of [0n, 1n, 2n].entries()) {
      for (const n of c.replicas(pos)) expect(n.entries.get(pos)?.payload).toEqual(data.subarray(i * 4, i * 4 + 4));
    }
    const order: number[] = [];
    for (const [id, n] of c.nodes) for (const w of n.writes) if (w.position === 0n) order.push(Number(id));
    expect(order).toEqual([1, 2, 3]);
    expect(c.node(1).writes[0]!.capability).toEqual(new TextEncoder().encode("cap-1"));
  });

  // LB-32: the submit names the owner and the label, a text label as its
  // UTF-8 bytes; a label over MAX_LABEL_SIZE is refused before any call.
  it("submits the owner and the label it uploads for", async () => {
    const c = twoStripes();
    const owner = "0193a8f0-6c1e-7a00-8000-00000000000a";
    await uploadFile(c.env(), USER, await openSource(bytes(10)), { owner, label: "zg-kv" });
    expect(c.submits.map((r) => [r.owner, Buffer.from(r.label).toString()])).toEqual([[owner, "zg-kv"]]);
    c.calls = [];
    await expect(uploadFile(c.env(), USER, await openSource(bytes(10)), { label: new Uint8Array(33) })).rejects.toThrow(UsageError);
    expect(c.calls).toEqual([]);
  });

  it("refuses a source that no longer hashes to the data hash asked for, before submitting it", async () => {
    const c = twoStripes();
    const data = bytes(10);
    const want = new Uint8Array(32).fill(7);
    const err = await uploadFile(c.env(), USER, await openSource(data), {}, want).catch((e) => e);
    expect(err).toBeInstanceOf(IntegrityError);
    expect(err.message).toContain(toHex(want));
    expect(c.calls).not.toContain("SubmitUpload");
    const asked = await upload(c, data);
    expect(await uploadFile(c.env(), USER, await openSource(data), {}, unhexed(asked.dataHash))).toMatchObject({ dataHash: asked.dataHash, dedup: true });
  });

  it("writes nothing for content the user already stored", async () => {
    const c = twoStripes();
    await upload(c, bytes(10));
    const writes = c.node(1).writes.length;
    const again = await upload(c, bytes(10));
    expect(again).toMatchObject({ fileId: 1n, dedup: true });
    expect(c.node(1).writes.length).toBe(writes);
  });

  it("uploads an empty file", async () => {
    const c = twoStripes();
    const got = await upload(c, new Uint8Array());
    expect(got.dataHash).toBe(toHex(dataHashOf(4n, 0n, new Uint8Array(32))));
    expect(c.files[0]!.status).toBe(FileStatus.AVAILABLE);
  });

  it("retries a replica that fails transiently, at the same position", async () => {
    const c = twoStripes();
    let fails = 2;
    c.node(2).onWrite = () => (fails-- > 0 ? unavailable() : undefined);
    await upload(c, bytes(4));
    expect(c.node(2).writes.filter((w) => w.position === 0n)).toHaveLength(3);
    expect(c.calls).not.toContain("NextTokens");
  });

  it("re-tokens at once, without retrying, around a full node", async () => {
    const c = twoStripes();
    c.node(2).onWrite = (req) => (req.position === 0n ? nodeRefused(NodeReason.CAPACITY_EXHAUSTED, false, Code.ResourceExhausted) : undefined);
    await upload(c, bytes(4));
    expect(c.node(2).writes.filter((w) => w.position === 0n)).toHaveLength(1);
    expect(c.calls.filter((x) => x === "NextTokens")).toHaveLength(1);
    expect(c.files[0]!.positions).toEqual([1n]); // the next position, on the other stripe
  });

  it("re-tokens an expired capability", async () => {
    const c = twoStripes();
    c.node(1).onWrite = (req) => (req.position === 0n ? nodeRefused(NodeReason.WRITE_CAPABILITY_EXPIRED) : undefined);
    await upload(c, bytes(4));
    expect(c.files[0]!.positions).toEqual([1n]);
  });

  it("fails on a capability refused for good", async () => {
    const c = twoStripes();
    c.node(1).onWrite = () => nodeRefused(NodeReason.WRITE_CAPABILITY_USER_MISMATCH, false, Code.PermissionDenied);
    const err = await upload(c, bytes(4)).catch((e) => e);
    expect(err).toBeInstanceOf(RefusedError);
    expect((err as RefusedError).reason).toBe("WRITE_CAPABILITY_USER_MISMATCH");
    expect(c.calls).not.toContain("NextTokens");
  });

  it("takes identical bytes already at the position as written", async () => {
    const c = twoStripes();
    const data = bytes(4);
    c.node(2).entries.set(0n, { state: EntryState.DATA, payload: data });
    await upload(c, data);
    expect(c.files[0]!.positions).toEqual([0n]);
  });

  it("a refused write's read-back sends the position's capability", async () => {
    const c = twoStripes();
    const data = bytes(4);
    c.node(2).entries.set(0n, { state: EntryState.DATA, payload: data });
    await upload(c, data);
    const backs = c.node(2).reads.filter((r) => r.position === 0n);
    expect(backs).toHaveLength(1);
    expect(new TextDecoder().decode(backs[0]!.ticket)).toBe("cap-1");
  });

  it("a resumed upload's head probe sends the reservation's capability", async () => {
    const c = twoStripes();
    const data = bytes(8);
    c.node(1).entries.set(0n, { state: EntryState.DATA, payload: data.subarray(0, 4) });
    await upload(c, data);
    expect(c.node(1).reads[0]!.position).toBe(0n);
    expect(new TextDecoder().decode(c.node(1).reads[0]!.ticket)).toBe("cap-1");
  });

  it("a re-tokened chunk's read-back sends the newer capability", async () => {
    const c = twoStripes();
    const data = bytes(4);
    c.capability = (fileId, start) => new TextEncoder().encode(start === 0n ? `cap-${fileId}` : "cap-2");
    c.node(1).onWrite = (req) => (req.position === 0n ? nodeRefused(NodeReason.CAPACITY_EXHAUSTED, false, Code.ResourceExhausted) : undefined);
    c.node(5).entries.set(1n, { state: EntryState.DATA, payload: data }); // the re-token's position holds our bytes
    await upload(c, data);
    expect(c.files[0]!.positions).toEqual([1n]);
    const backs = c.node(5).reads.filter((r) => r.position === 1n);
    expect(backs).toHaveLength(1);
    expect(new TextDecoder().decode(backs[0]!.ticket)).toBe("cap-2");
  });

  it("an upload on an insecure layout reads back with an empty ticket", async () => {
    const c = twoStripes();
    const data = bytes(4);
    c.capability = () => new Uint8Array();
    c.node(2).entries.set(0n, { state: EntryState.DATA, payload: data });
    await upload(c, data);
    const backs = c.node(2).reads.filter((r) => r.position === 0n);
    expect(backs).toHaveLength(1);
    expect(backs[0]!.ticket).toHaveLength(0);
  });

  it("re-tokens a fenced position", async () => {
    const c = twoStripes();
    c.node(2).entries.set(0n, { state: EntryState.HOLE, payload: new Uint8Array() });
    await upload(c, bytes(4));
    expect(c.files[0]!.positions).toEqual([1n]);
  });

  it("fails loudly on other bytes at the position", async () => {
    const c = twoStripes();
    c.node(2).entries.set(0n, { state: EntryState.DATA, payload: bytes(4, 9) });
    await expect(upload(c, bytes(4))).rejects.toThrow(IntegrityError);
    expect(c.calls).not.toContain("NextTokens");
  });

  it("waits out a reconfiguration and writes the chain again from the head", async () => {
    const c = twoStripes();
    let sealed = false;
    c.node(2).onWrite = () => {
      if (!sealed) {
        sealed = true;
        for (const n of c.nodes.values()) n.epoch = 2n; // the nodes are sealed first...
        let polls = 0;
        c.onGetLayout = () => { if (++polls === 3) c.bumpEpoch(); }; // ...the layout publishes a moment later
      }
      return undefined;
    };
    await upload(c, bytes(4));
    expect(c.node(1).writes.map((w) => w.epoch)).toEqual([1n, 2n]);
    expect(c.files[0]!.status).toBe(FileStatus.AVAILABLE);
  });

  it("gives up re-tokening after reTokenAttempts positions", async () => {
    const c = twoStripes();
    c.node(1).onWrite = () => nodeRefused(NodeReason.OUT_OF_SPACE, false, Code.ResourceExhausted);
    c.node(4).onWrite = () => nodeRefused(NodeReason.OUT_OF_SPACE, false, Code.ResourceExhausted);
    await expect(upload(c, bytes(4))).rejects.toThrow(/not committed after 4 attempts/);
    expect(c.calls.filter((x) => x === "NextTokens")).toHaveLength(3);
  });

  it("ends the upload on the layout's RETRY_BUDGET", async () => {
    const c = twoStripes();
    c.node(1).onWrite = () => nodeRefused(NodeReason.OUT_OF_SPACE, false, Code.ResourceExhausted);
    c.onNextTokens = () => layoutRefused(LayoutReason.RETRY_BUDGET, false, Code.ResourceExhausted);
    const err = await upload(c, bytes(4)).catch((e) => e);
    expect(layoutRefusal(err)?.reason).toBe(LayoutReason.RETRY_BUDGET);
  });

  it("rides out the layout restarting under SubmitUpload", async () => {
    const c = twoStripes();
    let down = 3;
    c.onSubmit = () => (down-- > 0 ? unavailable() : undefined);
    await upload(c, bytes(4));
    expect(c.calls.filter((x) => x === "SubmitUpload")).toHaveLength(4);
  });

  it("resumes an upload, writing only the chunks not stored", async () => {
    const c = twoStripes();
    const data = bytes(12); // three chunks
    c.node(4).onWrite = () => new ConnectError("bad", Code.Internal); // the second chunk's stripe refuses for good...
    c.onNextTokens = () => new ConnectError("no", Code.FailedPrecondition); // ...and no fresh position is given
    await expect(upload(c, data)).rejects.toThrow();
    c.node(4).onWrite = undefined;
    c.onNextTokens = undefined;
    const got = await upload(c, data);
    expect(got).toMatchObject({ fileId: 1n, dedup: false });
    expect(c.node(1).writes.filter((w) => w.position === 0n)).toHaveLength(1); // chunk 0, stored, was not written again
    expect(c.node(4).entries.get(1n)?.payload).toEqual(data.subarray(4, 8));
    expect(c.files[0]!.status).toBe(FileStatus.AVAILABLE);
  });

  it("asks CompleteUpload again while a replica is unreachable, then succeeds", async () => {
    const c = twoStripes();
    let pending = 2;
    c.onComplete = () => (pending-- > 0 ? create(CompleteUploadResponseSchema, { status: FileStatus.PENDING, failures: [{ position: 0n, endpoint: "node-3:9000", unreachable: true }] }) : undefined);
    await upload(c, bytes(4));
    expect(c.calls.filter((x) => x === "CompleteUpload")).toHaveLength(3);
  });

  it("reports NotAvailableError once CompleteUpload stays PENDING", async () => {
    const c = twoStripes();
    c.onComplete = () => create(CompleteUploadResponseSchema, { status: FileStatus.PENDING, failures: [{ position: 0n, endpoint: "node-3:9000", state: "EMPTY" }] });
    const err = await upload(c, bytes(4)).catch((e) => e);
    expect(err).toBeInstanceOf(NotAvailableError);
    expect(err).toMatchObject({ fileId: 1n, attempts: fast.completeAttempts, failures: [{ position: 0n, endpoint: "node-3:9000", state: "EMPTY", unreachable: false }] });
  });

  it("fails on a CompleteUpload ResourceExhausted without retrying it", async () => {
    const c = twoStripes();
    c.onComplete = () => new ConnectError("too big to probe", Code.ResourceExhausted);
    await expect(upload(c, bytes(4))).rejects.toThrow("too big to probe");
    expect(c.calls.filter((x) => x === "CompleteUpload")).toHaveLength(1);
  });

  it("refuses a file of more chunks than a message carries, before reading it", async () => {
    const c = new FakeCluster([[1]], 1n);
    let reads = 0;
    const src = { size: BigInt(MAX_CHUNKS_PER_FILE + 1), read: async () => { reads++; return new Uint8Array(1); }, grewPastSize: async () => false, close: async () => {} };
    await expect(uploadFile(c.env(), USER, src)).rejects.toThrow(UsageError);
    expect(reads).toBe(0);
  });

  it("refuses a layout that cuts at another chunk size than it reported", async () => {
    const c = twoStripes();
    c.onSubmit = () => { c.layout = { ...c.layout, chunkSize: 8n }; return undefined; };
    await expect(upload(c, bytes(4))).rejects.toThrow(StorageError);
  });

  it("refuses a file that changed after it was hashed", async () => {
    const c = twoStripes();
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    const path = join(dir, "f");
    await writeFile(path, bytes(8));
    c.onSubmit = async () => { await writeFile(path, bytes(8, 5)); return undefined; };
    const src = await openSource(path);
    await expect(uploadFile(c.env(), USER, src)).rejects.toThrow(IntegrityError);
    await src.close();
  });

  it("uploads a stream through a private spool file it removes", async () => {
    const dir = await ownTmpdir();
    const c = twoStripes();
    const src = await openSource(Readable.from([bytes(5), bytes(5, 3)]));
    expect(src.size).toBe(10n);
    expect(await readdir(dir)).toHaveLength(1);
    await uploadFile(c.env(), USER, src);
    await src.close();
    expect(await readdir(dir)).toEqual([]);
  });

  it("stops spooling a stream that has not ended when the signal fires, and removes the spool", async () => {
    const dir = await ownTmpdir();
    const stalled = new Readable({ read() {} });
    stalled.push(bytes(5));
    const ac = new AbortController();
    setTimeout(() => ac.abort(new Error("stopped")), 20);
    await expect(openSource(stalled, ac.signal)).rejects.toThrow("stopped");
    expect(stalled.destroyed).toBe(true);
    expect(await readdir(dir)).toEqual([]);
  }, 2_000);

  it("keeps each upload's capability to its own writes when two run at once", async () => {
    const c = twoStripes();
    const env = c.env();
    const [a, b] = await Promise.all([
      uploadFile(env, USER, await openSource(bytes(12, 1))),
      uploadFile(env, "0x00000000000000000000000000000000000000bb", await openSource(bytes(12, 2))),
    ]);
    expect(new Set([a.fileId, b.fileId])).toEqual(new Set([1n, 2n]));
    for (const n of c.nodes.values()) {
      for (const w of n.writes) {
        const owner = c.files.find((f) => w.position >= f.startPos && w.position < f.startPos + BigInt(f.leaves.length))!;
        expect(new TextDecoder().decode(w.capability)).toBe(`cap-${owner.fileId}`);
      }
    }
  });

  it("refuses a file cut short after it was hashed", async () => {
    const c = twoStripes();
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    const path = join(dir, "f");
    await writeFile(path, bytes(8));
    c.onSubmit = async () => { await truncate(path, 3); return undefined; };
    const src = await openSource(path);
    await expect(uploadFile(c.env(), USER, src)).rejects.toThrow(IntegrityError);
    await src.close();
  });

  it("refuses a file that grew after it was hashed", async () => {
    const c = twoStripes();
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    const path = join(dir, "f");
    await writeFile(path, bytes(8));
    c.onSubmit = async () => { await appendFile(path, bytes(3)); return undefined; };
    const src = await openSource(path);
    await expect(uploadFile(c.env(), USER, src)).rejects.toThrow(/grew/);
    expect(c.calls).not.toContain("CompleteUpload");
    await src.close();
  });

  it("reports progress chunk by chunk", async () => {
    const c = twoStripes();
    const seen: [bigint, number][] = [];
    await uploadFile(c.env(), USER, await openSource(bytes(10)), { onProgress: (p) => seen.push([p.fileId, p.chunksDone]) });
    expect(seen).toEqual([[1n, 1], [1n, 2], [1n, 3]]);
  });

  it("stops when the signal is aborted", async () => {
    const c = twoStripes();
    const ac = new AbortController();
    c.node(1).onWrite = () => { ac.abort(new Error("stopped")); return unavailable(); };
    await expect(uploadFile(c.env(), USER, await openSource(bytes(4)), { signal: ac.signal })).rejects.toThrow("stopped");
  });
});

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

// watchWrites wraps env's node writes and counts those running. While hold
// is set a write waits until release, but at a position in free; otherwise
// it takes delay(position) milliseconds. done lists each finished write as
// [provider, position].
function watchWrites(env: Env, delay: (pos: bigint) => number = () => 1) {
  const inner = env.transport;
  const w = { running: 0, peak: 0, started: 0, hold: false, free: new Set<bigint>(), held: [] as (() => void)[], done: [] as [number, bigint][] };
  env.transport = {
    ...inner,
    write: async (ref, req, deadline, signal) => {
      w.started++;
      w.peak = Math.max(w.peak, ++w.running);
      try {
        if (w.hold && !w.free.has(req.position)) await new Promise<void>((r) => w.held.push(r));
        else await sleep(delay(req.position));
        await inner.write(ref, req, deadline, signal);
        w.done.push([Number(ref.providerId), req.position]);
      } finally {
        w.running--;
      }
    },
  };
  const release = () => {
    w.hold = false;
    for (const r of w.held.splice(0)) r();
  };
  return { w, release };
}

// pacedTokens makes the layout's NextTokens take ms() milliseconds, a
// layout's round trip, before it allocates, and counts the calls under way.
function pacedTokens(c: FakeCluster, ms: () => number) {
  const inner = c.api.nextTokens;
  const s = { running: 0, peak: 0, calls: 0 };
  c.api.nextTokens = async (req, opts) => {
    s.calls++;
    s.peak = Math.max(s.peak, ++s.running);
    try {
      await sleep(ms());
      return await inner(req, opts);
    } finally {
      s.running--;
    }
  };
  return s;
}

describe("uploadFile's window of chunks", () => {
  it("writes uploadConcurrency chunks at once, 4 by default, and no more", async () => {
    expect(DEFAULT_TUNING.uploadConcurrency).toBe(4);
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const { w, release } = watchWrites(env);
    w.hold = true;
    const done = upload(c, bytes(40), env); // 10 chunks
    await vi.waitFor(() => expect(w.held).toHaveLength(4));
    await sleep(20);
    expect(w.held).toHaveLength(4); // no fifth chunk started
    release();
    await done;
    expect(w.peak).toBe(4);
    expect(c.files[0]!.status).toBe(FileStatus.AVAILABLE);
  });

  it("writes one chunk at a time at uploadConcurrency 1, in chunk order", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 1 });
    const { w } = watchWrites(env, () => 2);
    await upload(c, bytes(24), env); // 6 chunks
    expect(w.peak).toBe(1);
    expect(w.done.filter(([id]) => id === 1 || id === 4).map(([, pos]) => pos)).toEqual([0n, 1n, 2n, 3n, 4n, 5n]);
  });

  it("completes with the positions in chunk order whatever order the chunks finish in", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    // Later chunks write faster, and chunk 1 moves to a fresh position.
    const { w } = watchWrites(env, (pos) => (pos < 8n ? (8 - Number(pos)) * 3 : 1));
    c.node(5).onWrite = (req) => (req.position === 1n ? nodeRefused(NodeReason.CAPACITY_EXHAUSTED, false, Code.ResourceExhausted) : undefined);
    const data = bytes(32); // 8 chunks
    await upload(c, data, env);
    const tails = w.done.filter(([id]) => id === 3 || id === 6).map(([, pos]) => pos);
    expect(tails.indexOf(3n)).toBeLessThan(tails.indexOf(0n));
    expect(c.files[0]!.status).toBe(FileStatus.AVAILABLE);
    expect(c.files[0]!.positions).toEqual([0n, 8n, 2n, 3n, 4n, 5n, 6n, 7n]);
    for (const n of c.replicas(8n)) expect(n.entries.get(8n)?.payload).toEqual(data.subarray(4, 8));
  });

  it("starts no chunk after a hard failure, lets those in flight finish, then throws it", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const { w } = watchWrites(env, () => 5);
    c.node(1).onWrite = (req) => (req.position === 2n ? nodeRefused(NodeReason.WRITE_CAPABILITY_USER_MISMATCH, false, Code.PermissionDenied) : undefined);
    const err = await upload(c, bytes(48), env).catch((e) => e); // 12 chunks
    expect(w.running).toBe(0); // no write outlives the upload
    expect(err).toBeInstanceOf(RefusedError);
    for (const n of c.nodes.values()) for (const x of n.writes) expect(x.position).toBeLessThan(4n);
    for (const pos of [0n, 1n, 3n]) for (const n of c.replicas(pos)) expect(n.entries.has(pos)).toBe(true);
    expect(c.calls).not.toContain("CompleteUpload");
    const started = w.started;
    await sleep(30);
    expect(w.started).toBe(started);
  });

  it("stops at an abort mid-window, the chunks in flight settled first", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const { w, release } = watchWrites(env);
    w.hold = true;
    const ac = new AbortController();
    let settled = false;
    const done = uploadFile(env, USER, await openSource(bytes(40)), { signal: ac.signal }).catch((e) => e).finally(() => (settled = true));
    await vi.waitFor(() => expect(w.held).toHaveLength(4));
    ac.abort(new Error("stopped"));
    await sleep(20);
    expect(settled).toBe(false); // the 4 writes in flight hold the upload
    release();
    const err = await done;
    expect(err).toEqual(new Error("stopped"));
    expect(w.running).toBe(0);
    expect(w.done).toHaveLength(4); // they ran to their end
    for (const n of c.nodes.values()) for (const x of n.writes) expect(x.position).toBeLessThan(4n);
  });

  // The refusal of chunk 2's head reaches the upload with no timer on its
  // way: once its write is seen and a timer has run, the upload has failed.
  const refusedAt = async (c: FakeCluster, pos: bigint) => {
    await vi.waitFor(() => expect(c.node(1).writes.some((x) => x.position === pos)).toBe(true));
    await sleep(10);
  };
  const mismatch = () => nodeRefused(NodeReason.WRITE_CAPABILITY_USER_MISMATCH, false, Code.PermissionDenied);

  it("throws a hard failure that came before an abort, not the abort", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const { w, release } = watchWrites(env);
    w.hold = true;
    w.free.add(2n);
    c.node(1).onWrite = (req) => (req.position === 2n ? mismatch() : undefined);
    const ac = new AbortController();
    const done = uploadFile(env, USER, await openSource(bytes(40)), { signal: ac.signal }).catch((e) => e);
    await vi.waitFor(() => expect(w.held).toHaveLength(3));
    await refusedAt(c, 2n);
    ac.abort(new Error("stopped"));
    release();
    const err = await done;
    expect(err).toBeInstanceOf(RefusedError);
    expect(err.reason).toBe("WRITE_CAPABILITY_USER_MISMATCH");
    expect(w.running).toBe(0);
  });

  it("throws the first hard failure, not one that came after it", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const { w, release } = watchWrites(env);
    w.hold = true;
    w.free.add(2n);
    c.node(1).onWrite = (req) =>
      req.position === 2n ? mismatch() : req.position === 0n ? nodeRefused(NodeReason.WRITE_CAPABILITY_INVALID, false, Code.PermissionDenied) : undefined;
    const done = upload(c, bytes(40), env).catch((e) => e);
    await vi.waitFor(() => expect(w.held).toHaveLength(3));
    await refusedAt(c, 2n);
    release();
    const err = await done;
    expect(err).toBeInstanceOf(RefusedError);
    expect(err.reason).toBe("WRITE_CAPABILITY_USER_MISMATCH");
    expect(c.node(1).writes.some((x) => x.position === 0n)).toBe(true); // the later failure did happen
  });

  it("writes no chunk whose read finished after a failure", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    c.node(1).onWrite = (req) => (req.position === 2n ? mismatch() : undefined);
    const inner = await openSource(bytes(40));
    let reads = 0;
    let reading = false;
    let unblock!: () => void;
    const blocked = new Promise<void>((r) => (unblock = r));
    const src = {
      size: inner.size,
      // Chunk 1's second read, the upload's after the hash's, waits.
      read: async (offset: bigint, length: number) => {
        if (offset === 4n && ++reads === 2) {
          reading = true;
          await blocked;
        }
        return inner.read(offset, length);
      },
      grewPastSize: () => inner.grewPastSize(),
      close: () => inner.close(),
    };
    const done = uploadFile(env, USER, src).catch((e) => e);
    await vi.waitFor(() => expect(reading).toBe(true));
    await refusedAt(c, 2n);
    unblock();
    const err = await done;
    expect(err).toBeInstanceOf(RefusedError);
    for (const n of c.nodes.values()) expect(n.writes.some((x) => x.position === 1n)).toBe(false);
  });

  it("throws the abort's reason for a hard failure met after the abort", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const inner = await openSource(bytes(8)); // 2 chunks
    let reads = 0;
    let reading = false;
    let unblock!: () => void;
    const blocked = new Promise<void>((r) => (unblock = r));
    const src = {
      size: inner.size,
      // Chunk 1's second read, the upload's after the hash's, waits and then
      // finds other bytes.
      read: async (offset: bigint, length: number) => {
        if (offset === 4n && ++reads === 2) {
          reading = true;
          await blocked;
          return new Uint8Array(length).fill(9);
        }
        return inner.read(offset, length);
      },
      grewPastSize: () => inner.grewPastSize(),
      close: () => inner.close(),
    };
    let stored = 0;
    const ac = new AbortController();
    const done = uploadFile(env, USER, src, { signal: ac.signal, onProgress: (p) => (stored = p.chunksDone) }).catch((e) => e);
    await vi.waitFor(() => expect([reading, stored]).toEqual([true, 1])); // chunk 1's read is all the upload has left
    ac.abort(new Error("stopped"));
    unblock();
    expect(await done).toEqual(new Error("stopped"));
  });

  it("reports progress in order up to n, the chunks already stored counted", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const data = bytes(32); // 8 chunks
    c.node(4).onWrite = () => new ConnectError("bad", Code.Internal); // the odd chunks' stripe refuses for good...
    c.onNextTokens = () => new ConnectError("no", Code.FailedPrecondition); // ...and no fresh position is given
    await expect(upload(c, data, env)).rejects.toThrow();
    c.node(4).onWrite = undefined;
    c.onNextTokens = undefined;
    const seen: number[] = [];
    await uploadFile(env, USER, await openSource(data), { onProgress: (p) => seen.push(p.chunksDone) });
    expect(seen).toEqual([1, 2, 3, 4, 5, 6, 7, 8]);
    expect(c.node(1).writes.filter((x) => x.position === 0n)).toHaveLength(1); // chunk 0, stored, was not written again
    expect(c.files[0]!.status).toBe(FileStatus.AVAILABLE);
  });

  // A node that refuses for want of room costs the chunks it refuses its
  // stripe, not their attempts, however many of the window it refuses at
  // once: re-tokens are taken in turn, so a chunk's fresh positions are
  // consecutive and walk the stripes, as with one chunk in flight.
  it("moves the chunks a full node refuses off its stripe on their next re-token", async () => {
    const c = twoStripes();
    c.node(6).onWrite = () => nodeRefused(NodeReason.CAPACITY_EXHAUSTED, false, Code.ResourceExhausted); // the tail of every odd position
    const tokens = pacedTokens(c, () => 20); // the window's other refusals come within one round trip
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const data = bytes(32); // 8 chunks
    await upload(c, data, env);
    const positions = c.files[0]!.positions;
    expect(positions.filter((p, i) => p !== BigInt(i))).toHaveLength(4); // the 4 chunks of odd positions moved
    for (const p of positions) expect(p % 2n).toBe(0n);
    expect(tokens.peak).toBe(1);
    // Each chunk met a head at most 3 times: its first position and at most
    // 2 fresh ones, consecutive, so one of them off the full stripe.
    for (let i = 0; i < 8; i++) {
      const chunk = data.subarray(i * 4, i * 4 + 4);
      const heads = [1, 4].flatMap((id) => c.node(id).writes.filter((x) => Buffer.compare(x.payload, chunk) === 0).map((x) => x.position));
      expect(heads.length, `chunk ${i} written at ${heads}`).toBeLessThanOrEqual(3);
    }
  });

  it("uploads past a full node however the window's re-tokens are paced", async () => {
    const c = twoStripes();
    c.node(6).onWrite = () => nodeRefused(NodeReason.CAPACITY_EXHAUSTED, false, Code.ResourceExhausted);
    const tokens = pacedTokens(c, () => 5 + Math.random() * 15);
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    await upload(c, bytes(256), env); // 64 chunks, 32 refused
    expect(c.files[0]!.status).toBe(FileStatus.AVAILABLE);
    for (const p of c.files[0]!.positions) expect(p % 2n).toBe(0n);
    expect(tokens.peak).toBe(1);
  });

  // A chunk that spends its attempts while it holds the turn passes it on:
  // the chunk waiting for it re-tokens in its turn, and the upload ends.
  it("passes the turn on from a chunk that gives up to the chunk waiting for it", async () => {
    const c = twoStripes();
    c.node(1).onWrite = () => nodeRefused(NodeReason.OUT_OF_SPACE, false, Code.ResourceExhausted);
    c.node(4).onWrite = () => nodeRefused(NodeReason.OUT_OF_SPACE, false, Code.ResourceExhausted);
    const env = c.env({ ...fast, uploadConcurrency: 2 });
    await expect(upload(c, bytes(8), env)).rejects.toThrow(/not committed after 4 attempts/); // 2 chunks, both refused
    expect(c.calls.filter((x) => x === "NextTokens")).toHaveLength(6); // 3 for each chunk
  }, 2_000);

  it("calls NextTokens no more once an abort meets chunks waiting for the turn", async () => {
    const c = twoStripes();
    c.node(6).onWrite = () => nodeRefused(NodeReason.CAPACITY_EXHAUSTED, false, Code.ResourceExhausted);
    // The first NextTokens waits until open: its chunk holds the turn meanwhile.
    const inner = c.api.nextTokens;
    let calls = 0;
    let open!: () => void;
    const opened = new Promise<void>((r) => (open = r));
    c.api.nextTokens = async (req, opts) => {
      calls++;
      await opened;
      return inner(req, opts);
    };
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const ac = new AbortController();
    const done = uploadFile(env, USER, await openSource(bytes(32)), { signal: ac.signal }).catch((e) => e);
    // Chunks 1 and 3 are refused by node 6: one holds the turn, and the
    // other, its refusal seen and a timer run, waits for it.
    await vi.waitFor(() => expect(calls).toBe(1));
    await vi.waitFor(() => expect(c.node(6).writes.filter((x) => x.position === 1n || x.position === 3n)).toHaveLength(2));
    await sleep(10);
    ac.abort(new Error("stopped"));
    open();
    expect(await done).toEqual(new Error("stopped"));
    expect(calls).toBe(1);
  }, 2_000);

  it("reads a file's chunks several at once", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, uploadConcurrency: 4 });
    const { w } = watchWrites(env, () => 2);
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    onTestFinished(() => rm(dir, { recursive: true, force: true }));
    const path = join(dir, "f");
    const data = bytes(38); // 10 chunks, the last partial
    await writeFile(path, data);
    const src = await openSource(path);
    await uploadFile(env, USER, src);
    await src.close();
    expect(w.peak).toBe(4);
    for (const [i, pos] of c.files[0]!.positions.entries()) expect(c.node(Number(pos % 2n) * 3 + 1).entries.get(pos)?.payload).toEqual(data.subarray(i * 4, i * 4 + 4));
  });
});

// reTokenFrom makes the layout re-token at start, start + step, ...: a step
// of 2 keeps every re-token on one stripe, as a layout steering re-tokens off
// a node it marked down does.
function reTokenFrom(c: FakeCluster, start: bigint, step: bigint): void {
  const inner = c.api.nextTokens;
  let next = start;
  c.api.nextTokens = async (req, opts) => {
    c.nextPos = next;
    next += step;
    return inner(req, opts);
  };
}

const NODE_7 = { providerId: 7n, endpoint: "node-7:9000", operatorAddress: "" };
const NextTokensOf = (c: FakeCluster) => c.calls.filter((x) => x === "NextTokens").length;
const writesAt = (c: FakeCluster, id: number) => c.node(id).writes.map((w) => w.position);

// The write cooldown, as the Go client keeps it (client/transfer/cooldown_test.go):
// a replica a chunk gave up on, unanswered after its retries and window,
// makes the chunks after it whose chains hold it re-token at once, once,
// until it answers a write or the cooldown ends. retryWindowMs 0 gives each
// replica 1 + retriesPerReplica writes.
describe("uploadFile's write cooldown", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("costs a replica back within the retry window no re-token", async () => {
    const c = twoStripes();
    let fails = 5; // past its retries, within the window
    c.node(1).onWrite = () => (fails-- > 0 ? unavailable() : undefined);
    await upload(c, bytes(24), c.env({ ...fast, uploadConcurrency: 1, retryWindowMs: 60_000 })); // 6 chunks
    expect(c.files[0]!.positions).toEqual([0n, 1n, 2n, 3n, 4n, 5n]);
    expect(writesAt(c, 1)).toEqual([0n, 0n, 0n, 0n, 0n, 0n, 2n, 4n]);
    expect(NextTokensOf(c)).toBe(0);
  });

  it("re-tokens at once the next chunks whose chains hold a replica given up on", async () => {
    const c = twoStripes();
    c.node(1).onWrite = () => unavailable(); // the head of every even position
    reTokenFrom(c, 101n, 2n);
    await upload(c, bytes(20), c.env({ ...fast, uploadConcurrency: 1, retryWindowMs: 0 })); // 5 chunks
    expect(c.files[0]!.positions).toEqual([101n, 1n, 103n, 3n, 105n]);
    expect(writesAt(c, 1)).toEqual([0n, 0n, 0n]); // all chunk 0's
  });

  // The chain is written head to tail: a down middle or tail costs each chunk
  // its retries as a down head does, so it cools the chain as well.
  it.each([
    ["middle", 2],
    ["tail", 3],
  ])("re-tokens at once the next chunks whose chains hold a %s replica given up on", async (_, down) => {
    const c = twoStripes();
    c.node(down).onWrite = () => unavailable(); // in every even position's chain
    reTokenFrom(c, 101n, 2n);
    await upload(c, bytes(20), c.env({ ...fast, uploadConcurrency: 1, retryWindowMs: 0 })); // 5 chunks
    expect(c.files[0]!.positions).toEqual([101n, 1n, 103n, 3n, 105n]);
    expect(writesAt(c, 1)).toEqual([0n]); // only chunk 0 reached the chain
    expect(writesAt(c, down)).toEqual([0n, 0n, 0n]);
  });

  // The window: a chunk checks the cooldown before it writes, so a chunk
  // already writing when another gives up on the replica spends its own
  // retries; one that starts after skips at once. Chunks 1 and 2 are held
  // until chunk 0 has given up, chunk 2 past its first write to node 1.
  it("skips a replica given up on only in the chunks of the window that start after", async () => {
    const c = twoStripes();
    c.node(1).onWrite = () => unavailable();
    let gaveUp!: () => void;
    const given = new Promise<void>((r) => (gaveUp = r));
    reTokenFrom(c, 101n, 2n);
    const tokens = c.api.nextTokens;
    c.api.nextTokens = async (req, opts) => {
      gaveUp();
      return tokens(req, opts);
    };
    const env = c.env({ ...fast, uploadConcurrency: 3, retryWindowMs: 0 });
    const write = env.transport.write.bind(env.transport);
    let held = false;
    env.transport = {
      ...env.transport,
      write: async (ref, req, deadline, signal) => {
        const chunk2 = ref.providerId === 1n && req.position === 2n && !held;
        if (chunk2) held = true;
        if (chunk2 || (ref.providerId === 4n && req.position === 1n)) await given;
        return write(ref, req, deadline, signal);
      },
    };
    await upload(c, bytes(20), env); // 5 chunks
    // Re-tokens are taken in turn, not in chunk order: no position is pinned to a chunk.
    expect([...c.files[0]!.positions].sort((a, b) => Number(a - b))).toEqual([1n, 3n, 101n, 103n, 105n]);
    expect(writesAt(c, 1)).toEqual([0n, 0n, 0n, 2n, 2n, 2n]); // chunk 4 skipped node 1
    expect(NextTokensOf(c)).toBe(3);
  });

  it("skips a cooling replica once a chunk, and still re-tokens at most reTokenAttempts - 1 times", async () => {
    const c = twoStripes();
    c.node(1).onWrite = () => unavailable();
    reTokenFrom(c, 100n, 2n); // every re-token on the down head's stripe
    await expect(upload(c, bytes(4), c.env({ ...fast, retryWindowMs: 0, reTokenAttempts: 3 }))).rejects.toThrow(/not committed after 3 attempts/);
    expect(NextTokensOf(c)).toBe(2);
    expect(writesAt(c, 1)).toEqual([0n, 0n, 0n, 102n, 102n, 102n]); // 100 skipped
  });

  // A pause is for a replica a retry may find back; a skip waits on none.
  it("re-tokens past a cooling replica with no pause", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, retryBackoffMs: 60_000, retryMaxBackoffMs: 60_000 });
    env.writeCooldown.gaveUp(c.node(1).ref);
    await upload(c, bytes(4), env);
    expect(c.files[0]!.positions).toEqual([1n]);
    expect(writesAt(c, 1)).toEqual([]);
  }, 2_000);

  it("writes to a cooling replica on a chunk's last attempt rather than re-token", async () => {
    const c = twoStripes();
    const env = c.env({ ...fast, reTokenAttempts: 1 });
    env.writeCooldown.gaveUp(c.node(1).ref);
    await upload(c, bytes(4), env);
    expect(c.files[0]!.positions).toEqual([0n]);
    expect(NextTokensOf(c)).toBe(0);
  });

  it("lets a replica out once it answers a write: the chunks after it write to it again", async () => {
    const c = twoStripes();
    c.node(1).onWrite = () => unavailable();
    c.onNextTokens = () => (c.node(1).onWrite = undefined); // back once chunk 0 gave up on it
    reTokenFrom(c, 100n, 2n);
    await upload(c, bytes(12), c.env({ ...fast, uploadConcurrency: 1, retryWindowMs: 0 })); // 3 chunks
    expect(c.files[0]!.positions).toEqual([102n, 1n, 2n]); // chunk 0 past the skip, chunk 2 at its position
    expect(NextTokensOf(c)).toBe(2);
  });

  // Only a node that never answered is down: one that answers with a
  // transient error until the chunk gives up is up, and stays in use.
  it("keeps a replica out of the write cooldown when a chunk gives up on it answering", async () => {
    const c = twoStripes();
    c.node(1).onWrite = (req) => (req.position < 100n ? new ConnectError("aborted", Code.Aborted) : undefined);
    reTokenFrom(c, 101n, 2n);
    await upload(c, bytes(12), c.env({ ...fast, uploadConcurrency: 1, retryWindowMs: 0 })); // 3 chunks
    expect(c.files[0]!.positions).toEqual([101n, 1n, 103n]);
    expect(writesAt(c, 1)).toEqual([0n, 0n, 0n, 2n, 2n, 2n]); // chunk 2 still tries node 1
  });

  // Any answer is an answer: a node that refuses a write is up.
  it("lets a replica out once it refuses a write", async () => {
    const c = twoStripes();
    c.node(1).onWrite = (req) => (req.position === 100n ? nodeRefused(NodeReason.CAPACITY_EXHAUSTED, false, Code.ResourceExhausted) : undefined);
    reTokenFrom(c, 100n, 1n);
    const env = c.env({ ...fast, uploadConcurrency: 1 });
    env.writeCooldown.gaveUp(c.node(1).ref);
    await upload(c, bytes(12), env); // 3 chunks
    expect(c.files[0]!.positions).toEqual([101n, 1n, 2n]); // chunk 0 skips 0, refused at 100; chunk 2 at its position
    expect(writesAt(c, 1)).toEqual([100n, 2n]);
  });

  it("lets a replica out once it answers OVERWRITE for bytes it already holds", async () => {
    const c = twoStripes();
    let lost = true; // the first write at 100 lands, its answer is lost
    c.node(1).onWrite = (req) => {
      if (req.position !== 100n || !lost) return undefined;
      lost = false;
      c.node(1).entries.set(100n, { state: EntryState.DATA, payload: req.payload });
      return new ConnectError("slow", Code.DeadlineExceeded);
    };
    reTokenFrom(c, 100n, 1n);
    const env = c.env({ ...fast, uploadConcurrency: 1 });
    env.writeCooldown.gaveUp(c.node(1).ref);
    await upload(c, bytes(12), env); // 3 chunks
    expect(c.files[0]!.positions).toEqual([100n, 1n, 2n]); // chunk 0 skips 0, commits 100 on the read-back; chunk 2 at its position
    expect(writesAt(c, 1)).toEqual([100n, 100n, 2n]);
  });

  it("ends unreachableCooldownMs after the chunk gave up", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const c = twoStripes();
    c.node(1).onWrite = () => unavailable();
    reTokenFrom(c, 101n, 2n);
    const env = c.env({ ...fast, retryWindowMs: 0, unreachableCooldownMs: 1_000 });
    await upload(c, bytes(4, 1), env);
    expect(c.files[0]!.positions).toEqual([101n]);
    c.node(1).onWrite = undefined;
    vi.advanceTimersByTime(1_000);
    await upload(c, bytes(4, 2), env); // reserved at 102, on the head's stripe
    expect(c.files[1]!.positions).toEqual([102n]);
    expect(NextTokensOf(c)).toBe(1);
  });

  it("drops a cooling replica a refreshed layout no longer names", async () => {
    const c = twoStripes();
    c.node(1).onWrite = () => unavailable();
    reTokenFrom(c, 101n, 2n);
    const env = c.env({ ...fast, retryWindowMs: 0 });
    await upload(c, bytes(4), env);
    expect(env.writeCooldown.cooled([c.node(1).ref])).toEqual(c.node(1).ref);
    const [s0, s1] = c.layout.segments[0]!.stripes;
    c.layout = { ...c.layout, epoch: 2n, segments: [{ startPos: 0n, stripes: [[NODE_7, ...s0!.slice(1)], s1!] }] };
    await env.placement.refresh();
    expect(env.writeCooldown.cooled([c.node(1).ref])).toBeUndefined();
  });
});
