import { once } from "node:events";
import { randomBytes } from "node:crypto";
import { open, rename, rm } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import type { Writable } from "node:stream";
import { equal, leaf, verify } from "./datahash.js";
import {
  ChunkUnavailableError, IntegrityError, MissingChunkError, StorageError, isNodeBusy, isTransient, isWrongEpoch,
} from "./errors.js";
import type { Env } from "./env.js";
import { EntryState } from "./gen/storage/v1/storage_pb.js";
import { firstReplica, type NodeRef } from "./layout.js";
import { awaitEpochChange, retryControlPlane, sleep } from "./retry.js";
import { rpcDeadlineMs } from "./tuning.js";
// DownloadProgress is reported after each chunk is written.
export interface DownloadProgress {
  chunksDone: number;
  chunks: number;
}

export interface DownloadOptions {
  onProgress?: (p: DownloadProgress) => void;
  signal?: AbortSignal;
  // hot reads the file from hot nodes through the relayer
  // (hot-storage-design.md §11.2): fast, and billed per byte to userKey's
  // account. It needs userKey and a relayer. A refused one throws, naming
  // the free path; it never falls back on its own.
  hot?: boolean;
}

// Sink takes a download's bytes in order.
export interface Sink {
  write(b: Uint8Array): Promise<void>;
}

// downloadToPath downloads into a temporary file beside path, renamed to
// path once every chunk is verified and written: a failed download leaves
// nothing at path, and no partial file.
export async function downloadToPath(env: Env, dataHash: Uint8Array, path: string, opts: DownloadOptions = {}): Promise<void> {
  await intoPath(path, (sink) => downloadByHash(env, dataHash, sink, opts));
}

// intoPath runs fill into a temporary file beside path, renamed to path once
// fill succeeds: a failed fill leaves nothing at path, and no partial file.
export async function intoPath(path: string, fill: (sink: Sink) => Promise<void>): Promise<void> {
  const tmp = join(dirname(path), `.${basename(path)}.download-${randomBytes(6).toString("hex")}`);
  const fh = await open(tmp, "wx", 0o600);
  try {
    await fill({ write: (b) => writeAll(fh, b) });
    await fh.close();
    await rename(tmp, path);
  } catch (e) {
    await fh.close().catch(() => {});
    await rm(tmp, { force: true });
    throw e;
  }
}

// writeAll writes all of b to fh. A write may take fewer bytes than given (a
// disk filling up): the rest must follow, or a short last chunk would leave a
// truncated file renamed into place.
export async function writeAll(fh: { write(b: Uint8Array, offset: number, length: number): Promise<{ bytesWritten: number }> }, b: Uint8Array): Promise<void> {
  for (let off = 0; off < b.length;) {
    const { bytesWritten } = await fh.write(b, off, b.length - off);
    if (bytesWritten === 0) throw new StorageError(`the file took no bytes of a ${b.length}-byte chunk`);
    off += bytesWritten;
  }
}

// downloadToStream writes a download to w in order, each chunk once w took
// the one before; w stays open: the caller ends it.
export async function downloadToStream(env: Env, dataHash: Uint8Array, w: Writable, opts: DownloadOptions = {}): Promise<void> {
  await downloadByHash(env, dataHash, streamSink(w, opts.signal), opts);
}

// streamSink is w as a download's sink, each write awaited until w took it.
export function streamSink(w: Writable, signal?: AbortSignal): Sink {
  return { write: (b) => writeStream(w, b, signal) };
}

// writeStream writes b to w and waits until w took it. A stream destroyed or
// ended by someone else emits no error, and would never take it: that fails
// the download, as w's own error and the signal do.
async function writeStream(w: Writable, b: Uint8Array, signal?: AbortSignal): Promise<void> {
  const closed = () => new StorageError("the stream was closed before the download ended");
  if (w.destroyed || w.writableEnded) throw closed();
  const done = new AbortController();
  try {
    await Promise.race([
      new Promise<void>((resolve, reject) => { w.write(b, (e) => (e ? reject(e) : resolve())); }),
      once(w, "close", { signal: signal ? AbortSignal.any([signal, done.signal]) : done.signal }).then(() => { throw closed(); }),
    ]);
  } catch (e) {
    signal?.throwIfAborted();
    throw e;
  } finally {
    done.abort();
  }
}

// downloadByHash fetches the file whose data hash is dataHash from any
// AVAILABLE copy the layout lists, every chunk checked against its leaf
// before it is written. sized, when given, sees the file's size before any
// chunk is read, and may refuse it by throwing.
export async function downloadByHash(env: Env, dataHash: Uint8Array, sink: Sink, opts: DownloadOptions, sized?: (size: bigint) => void): Promise<void> {
  const { signal } = opts;
  const t = env.tuning;
  const resp = await retryControlPlane(t, isTransient, () => env.layout.getFileByHash({ dataHash }, signal ? { signal } : {}), signal);
  // The layout's chunk hashes must produce the data hash asked for, and each
  // copy must list a position per chunk, before any byte is read.
  const leaves = verify(dataHash, resp.chunkSize, resp.fileSize, resp.chunkHashes);
  if (leaves.length > 0 && resp.copies.length === 0) throw new StorageError("the layout lists no copy of the file");
  const copies = resp.copies.map((c) => {
    if (c.positions.length !== leaves.length) throw new IntegrityError(`copy ${c.fileId} lists ${c.positions.length} positions for ${leaves.length} chunks`);
    return c.positions;
  });
  sized?.(resp.fileSize);
  await retryControlPlane(t, isTransient, () => env.placement.refresh(signal), signal);

  const n = leaves.length;
  const len = (i: number) => Number(resp.fileSize - BigInt(i) * resp.chunkSize < resp.chunkSize ? resp.fileSize - BigInt(i) * resp.chunkSize : resp.chunkSize);
  // Up to downloadConcurrency chunks are read at once and written in order;
  // the first that fails stops the others.
  const stop = new AbortController();
  const sig = signal ? AbortSignal.any([signal, stop.signal]) : stop.signal;
  let failed!: (e: unknown) => void;
  const failure = new Promise<never>((_, reject) => { failed = reject; });
  failure.catch(() => {});
  const reads = new Map<number, Promise<Uint8Array>>();
  let dispatched = 0;
  try {
    for (let next = 0; next < n; next++) {
      sig.throwIfAborted();
      while (dispatched < n && dispatched < next + t.downloadConcurrency) {
        const p = readChunk(env, copies, dispatched, len(dispatched), leaves[dispatched]!, sig);
        p.catch((e) => { stop.abort(e); failed(e); });
        reads.set(dispatched++, p);
      }
      const data = await Promise.race([reads.get(next)!, failure]);
      reads.delete(next);
      await sink.write(data);
      opts.onProgress?.({ chunksDone: next + 1, chunks: n });
    }
  } catch (e) {
    stop.abort(e);
    await Promise.allSettled(reads.values());
    signal?.throwIfAborted();
    throw e;
  }
}

// readChunk reads chunk i from the first copy that serves it.
async function readChunk(env: Env, copies: bigint[][], i: number, n: number, want: Uint8Array, signal: AbortSignal): Promise<Uint8Array> {
  const tried: string[] = [];
  const causes: unknown[] = [];
  for (const positions of copies) {
    const pos = positions[i]!;
    try {
      return await chainRead(env, pos, n, want, signal);
    } catch (e) {
      signal.throwIfAborted();
      causes.push(e);
      if (e instanceof Exhausted) tried.push(...e.tried.map((a) => `position ${pos} on ${a.endpoint}: ${a.outcome}`));
      else if (e instanceof MissingChunkError) tried.push(`position ${pos} on ${e.tail}: ${e.state} at the commit point`);
      else tried.push(`position ${pos}: ${(e as Error).message}`);
    }
  }
  throw new ChunkUnavailableError(i, tried, causes);
}

interface Attempt {
  endpoint: string;
  outcome: string;
  err: unknown; // the call's failure; undefined for an answer (EMPTY, HOLE, bytes failing the check)
}

// Exhausted is a read every replica of the chain was asked for and none
// served.
class Exhausted extends StorageError {
  constructor(readonly position: bigint, readonly tried: Attempt[]) {
    super(`chunk at position ${position}: no replica served it: ${tried.map((a) => `${a.endpoint}: ${a.outcome}`).join("; ")}`);
  }

  // busy is whether a replica may yet serve it: one answered NODE_BUSY, and
  // the others did too or failed transiently, none with an answer or a
  // permanent error.
  busy(): boolean {
    let busy = false;
    for (const a of this.tried) {
      if (isNodeBusy(a.err)) busy = true;
      else if (a.err === undefined || !isTransient(a.err)) return false;
    }
    return busy;
  }
}

const wrongEpoch = Symbol("wrong epoch");

// chainRead reads the chunk committed at pos, n bytes, checked against want.
// A WRONG_EPOCH that restarts the read waits for the layout's next epoch; a
// read only busy replicas turned away is tried again after a backoff, for
// retriesPerReplica retries and until the chunk's retry window closes.
async function chainRead(env: Env, pos: bigint, n: number, want: Uint8Array, signal: AbortSignal): Promise<Uint8Array> {
  const t = env.tuning;
  const until = Date.now() + t.retryWindowMs;
  let pause = t.retryBackoffMs;
  for (let retries = 0; ;) {
    const { epoch, replicas } = await env.placement.resolve(pos, signal);
    if (replicas.length === 0) throw new StorageError(`position ${pos}: no replicas`);
    try {
      return await readVerified(env, epoch, replicas, pos, n, want, signal);
    } catch (e) {
      if (e === wrongEpoch) {
        await awaitEpochChange(env.placement, pos, epoch, t, signal);
        continue;
      }
      if (e instanceof Exhausted && e.busy() && (retries < t.retriesPerReplica || Date.now() < until)) {
        await sleep(Math.min(pause, t.retryMaxBackoffMs), signal);
        pause = Math.min(2 * pause, t.retryMaxBackoffMs);
        retries++;
        continue;
      }
      throw e;
    }
  }
}

// readVerified reads pos from the first replica that serves bytes matching
// want: firstReplica(pos), then the others in random order, those recently
// unreachable last. Every replica is asked once before any is asked again: a
// transient failure but NODE_BUSY earns its replica another turn after the
// others', up to retriesPerReplica more. A WRONG_EPOCH from any replica but
// the first restarts the read; the first may be sealed ahead while the others
// still serve, so its WRONG_EPOCH restarts the read only when no other
// replica serves it. With none serving it, a tail holding no data is loss
// (MissingChunkError).
async function readVerified(env: Env, epoch: bigint, replicas: NodeRef[], pos: bigint, n: number, want: Uint8Array, signal: AbortSignal): Promise<Uint8Array> {
  const t = env.tuning;
  const last = replicas.length - 1;
  const start = firstReplica(pos, replicas.length);
  const others = replicas.map((_, i) => i).filter((i) => i !== start);
  for (let i = others.length - 1; i > 0; i--) {
    const j = Math.floor(Math.random() * (i + 1));
    [others[i], others[j]] = [others[j]!, others[i]!];
  }
  const order = env.cooldown.reachableFirst(replicas, [start, ...others]);
  const first = order[0];
  const tried: Attempt[] = [];
  let lost: MissingChunkError | undefined;
  let ahead = false;
  const turns = order.map((replica) => ({ replica, try: 1 }));
  while (turns.length > 0) {
    signal.throwIfAborted();
    const turn = turns.shift()!;
    const node = replicas[turn.replica]!;
    let read;
    try {
      read = await env.transport.read(node, { epoch, position: pos }, Date.now() + rpcDeadlineMs(t, n), signal);
      env.cooldown.note(node, undefined);
    } catch (err) {
      signal.throwIfAborted();
      env.cooldown.note(node, err);
      if (isWrongEpoch(err)) {
        if (turn.replica !== first) throw wrongEpoch;
        ahead = true;
      } else if (isTransient(err) && !isNodeBusy(err) && turn.try <= t.retriesPerReplica) {
        turns.push({ replica: turn.replica, try: turn.try + 1 });
      } else {
        tried.push({ endpoint: node.endpoint, outcome: (err as Error).message, err });
      }
      continue;
    }
    if (read.state !== EntryState.DATA) {
      if (turn.replica === last) lost = new MissingChunkError(pos, node.endpoint, EntryState[read.state]);
      tried.push({ endpoint: node.endpoint, outcome: EntryState[read.state], err: undefined });
    } else if (!equal(leaf(read.payload), want)) {
      tried.push({ endpoint: node.endpoint, outcome: "bytes do not match the chunk's hash", err: undefined });
    } else {
      return read.payload;
    }
  }
  if (ahead) throw wrongEpoch;
  if (lost) throw lost;
  throw new Exhausted(pos, tried);
}
