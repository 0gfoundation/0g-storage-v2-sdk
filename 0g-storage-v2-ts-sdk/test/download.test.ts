import { mkdtemp, readFile, readdir } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Writable } from "node:stream";
import { describe, expect, it } from "vitest";
import { Code } from "@connectrpc/connect";
import { fromHex } from "../src/datahash.js";
import { ChunkUnavailableError, IntegrityError, MissingChunkError } from "../src/errors.js";
import { EntryState, RefusalReason as NodeReason } from "../src/gen/storage/v1/storage_pb.js";
import { firstReplica } from "../src/layout.js";
import { downloadByHash, downloadToPath, downloadToStream, writeAll } from "../src/download.js";
import { openSource } from "../src/source.js";
import { uploadFile } from "../src/upload.js";
import { FakeCluster } from "./support/cluster.js";
import { fast, nodeRefused, unavailable } from "./support/fakes.js";

const USER = "0x00000000000000000000000000000000000000aa";
const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);

// stored uploads data and forgets the reads the upload made (its probe of
// the reservation), so a test counts the download's alone.
async function stored(c: FakeCluster, data: Uint8Array, user = USER) {
  const h = fromHex((await uploadFile(c.env(), user, await openSource(data))).dataHash);
  for (const n of c.nodes.values()) n.reads.length = 0;
  return h;
}

function collector() {
  const parts: Buffer[] = [];
  const w = new Writable({ write(chunk, _enc, cb) { parts.push(chunk); cb(); } });
  return { w, bytes: () => new Uint8Array(Buffer.concat(parts)) };
}

const twoStripes = () => new FakeCluster([[1, 2, 3], [4, 5, 6]]);

describe("download", () => {
  it("shows the file's size to sized before any chunk is read, which may refuse it", async () => {
    const c = twoStripes();
    const data = bytes(37);
    const h = await stored(c, data);
    const sizes: bigint[] = [];
    await downloadByHash(c.env(), h, { write: async () => {} }, {}, (size) => { sizes.push(size); });
    expect(sizes).toEqual([37n]);
    for (const n of c.nodes.values()) n.reads.length = 0;
    const refused = new Error("too large");
    await expect(downloadByHash(c.env(), h, { write: async () => {} }, {}, () => { throw refused; })).rejects.toBe(refused);
    expect([...c.nodes.values()].every((n) => n.reads.length === 0)).toBe(true);
  });

  it("writes the file byte for byte, in order", async () => {
    const c = twoStripes();
    const data = bytes(37);
    const h = await stored(c, data);
    const out = collector();
    await downloadToStream(c.env(), h, out.w);
    expect(out.bytes()).toEqual(data);
  });

  it("asks firstReplica(pos) first", async () => {
    const c = twoStripes();
    const h = await stored(c, bytes(4));
    await downloadToStream(c.env(), h, collector().w);
    const first = c.replicas(0n)[firstReplica(0n, 3)]!;
    expect(first.reads.filter((r) => r.position === 0n)).toHaveLength(1);
    expect([...c.nodes.values()].reduce((n, x) => n + x.reads.length, 0)).toBe(1);
  });

  it("passes over a replica serving other bytes", async () => {
    const c = twoStripes();
    const data = bytes(4);
    const h = await stored(c, data);
    const first = c.replicas(0n)[firstReplica(0n, 3)]!;
    first.entries.set(0n, { state: EntryState.DATA, payload: bytes(4, 9) });
    const out = collector();
    await downloadToStream(c.env(), h, out.w);
    expect(out.bytes()).toEqual(data);
  });

  it("asks every replica once before asking one again", async () => {
    const c = twoStripes();
    const h = await stored(c, bytes(4));
    const order: number[] = [];
    for (const n of c.replicas(0n)) {
      const id = Number(n.ref.providerId);
      n.onRead = () => { order.push(id); return order.length < 4 ? unavailable() : undefined; };
    }
    await downloadToStream(c.env(), h, collector().w);
    expect(new Set(order.slice(0, 3)).size).toBe(3);
    expect(order[3]).toBe(order[0]);
  });

  it("reports loss when the tail holds no data and no replica serves it", async () => {
    const c = twoStripes();
    const h = await stored(c, bytes(4));
    for (const n of c.replicas(0n)) n.entries.set(0n, { state: EntryState.HOLE, payload: new Uint8Array() });
    const err = await downloadToStream(c.env(), h, collector().w).catch((e) => e);
    expect(err).toBeInstanceOf(ChunkUnavailableError);
    expect((err as ChunkUnavailableError).causes[0]).toBeInstanceOf(MissingChunkError);
  });

  it("falls through to another user's copy of the same content", async () => {
    const c = twoStripes();
    const data = bytes(4);
    const h = await stored(c, data);
    await stored(c, data, "0x00000000000000000000000000000000000000bb");
    for (const n of c.replicas(0n)) n.entries.delete(0n); // the first copy is gone
    const out = collector();
    await downloadToStream(c.env(), h, out.w);
    expect(out.bytes()).toEqual(data);
  });

  it("waits for busy replicas, then reads", async () => {
    const c = twoStripes();
    const data = bytes(4);
    const h = await stored(c, data);
    let busy = 6;
    for (const n of c.replicas(0n)) n.onRead = () => (busy-- > 0 ? nodeRefused(NodeReason.NODE_BUSY, true, Code.ResourceExhausted) : undefined);
    const out = collector();
    await downloadToStream(c.env(), h, out.w);
    expect(out.bytes()).toEqual(data);
  });

  it("does not ask a busy replica again within one pass", async () => {
    const c = twoStripes();
    const h = await stored(c, bytes(4));
    const first = c.replicas(0n)[firstReplica(0n, 3)]!;
    first.onRead = () => nodeRefused(NodeReason.NODE_BUSY, true, Code.ResourceExhausted);
    await downloadToStream(c.env(), h, collector().w);
    expect(first.reads).toHaveLength(1);
  });

  it("restarts the read at the new epoch on a WRONG_EPOCH from a replica after the first", async () => {
    const c = twoStripes();
    const data = bytes(4);
    const h = await stored(c, data);
    const first = c.replicas(0n)[firstReplica(0n, 3)]!;
    first.onRead = () => unavailable();
    let sealed = false;
    for (const n of c.replicas(0n)) {
      if (n === first) continue;
      n.onRead = () => {
        if (!sealed) { sealed = true; c.bumpEpoch(); }
        return undefined;
      };
    }
    const out = collector();
    await downloadToStream(c.env(), h, out.w);
    expect(out.bytes()).toEqual(data);
  });

  it("asks a node it could not reach last, for the cooldown", async () => {
    const c = twoStripes();
    const h = await stored(c, bytes(8));
    const env = c.env();
    const first = c.replicas(0n)[firstReplica(0n, 3)]!;
    first.onRead = () => unavailable();
    await downloadToStream(env, h, collector().w);
    first.onRead = undefined;
    first.reads.length = 0;
    await downloadToStream(env, h, collector().w);
    expect(first.reads.filter((r) => r.position === 0n)).toHaveLength(0);
  });

  it("refuses chunk hashes that do not produce the data hash", async () => {
    const c = twoStripes();
    const h = await stored(c, bytes(8));
    c.files[0]!.leaves.reverse();
    await expect(downloadToStream(c.env(), h, collector().w)).rejects.toThrow(IntegrityError);
  });

  it("reads at most downloadConcurrency chunks at once", async () => {
    const c = twoStripes();
    const data = bytes(80); // 20 chunks
    const h = await stored(c, data);
    const out = collector();
    await downloadToStream(c.env({ ...fast, downloadConcurrency: 3 }), h, out.w);
    expect(out.bytes()).toEqual(data);
    expect(c.maxInFlightReads).toBeLessThanOrEqual(3);
    expect(c.maxInFlightReads).toBeGreaterThan(1);
  });

  it("downloads an empty file to an empty file", async () => {
    const c = twoStripes();
    const h = await stored(c, new Uint8Array());
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    await downloadToPath(c.env(), h, join(dir, "empty"));
    expect(await readFile(join(dir, "empty"))).toHaveLength(0);
  });

  it("leaves nothing at the path when the download is aborted part way", async () => {
    const c = twoStripes();
    const h = await stored(c, bytes(40));
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    const ac = new AbortController();
    await expect(downloadToPath(c.env(), h, join(dir, "out"), { signal: ac.signal, onProgress: (p) => { if (p.chunksDone === 3) ac.abort(new Error("stopped")); } })).rejects.toThrow("stopped");
    expect(await readdir(dir)).toEqual([]);
  });

  it("fails, rather than waits for ever, when the stream is destroyed part way", async () => {
    const c = twoStripes();
    const h = await stored(c, bytes(40));
    let written = 0;
    const w: Writable = new Writable({ write(_chunk, _enc, cb) { cb(); if (++written === 2) w.destroy(); } });
    await expect(downloadToStream(c.env(), h, w)).rejects.toThrow("closed");
  }, 2_000);

  it("writes a chunk whole when the file takes it in parts", async () => {
    const got: number[] = [];
    // A disk filling up takes part of a write; the rest must follow.
    const fh = { write: async (b: Uint8Array, off: number, len: number) => {
      const n = Math.min(len, 3);
      got.push(...b.subarray(off, off + n));
      return { bytesWritten: n };
    } };
    await writeAll(fh, bytes(8));
    expect(got).toEqual([...bytes(8)]);
  });

  it("writes to a path only once the whole file is read", async () => {
    const c = twoStripes();
    const data = bytes(10);
    const h = await stored(c, data);
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    await downloadToPath(c.env(), h, join(dir, "out"));
    expect(new Uint8Array(await readFile(join(dir, "out")))).toEqual(data);
    for (const n of c.replicas(1n)) n.entries.delete(1n);
    await expect(downloadToPath(c.env(), h, join(dir, "second"))).rejects.toThrow(ChunkUnavailableError);
    expect(await readdir(dir)).toEqual(["out"]);
  });
});
