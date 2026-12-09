import { appendFile, mkdtemp, readdir, rm, truncate, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Readable } from "node:stream";
import { describe, expect, it, onTestFinished, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { dataHashOf, leaf, root, toHex } from "../src/datahash.js";
import { IntegrityError, NotAvailableError, RefusedError, StorageError, UsageError, layoutRefusal } from "../src/errors.js";
import { CompleteUploadResponseSchema, FileStatus, RefusalReason as LayoutReason } from "../src/gen/layout/v1/layout_pb.js";
import { EntryState, RefusalReason as NodeReason } from "../src/gen/storage/v1/storage_pb.js";
import { MAX_CHUNKS_PER_FILE } from "../src/layout.js";
import { openSource } from "../src/source.js";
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
