import { dataHashOf, equal, leaf, numChunks, pack, root, toHex } from "./datahash.js";
import {
  IntegrityError, NotAvailableError, StorageError, UsageError, isCompleteTransient, isNodeBusy, isTransient, type ProbeFailure,
} from "./errors.js";
import type { Env } from "./env.js";
import { FileStatus, type ProbeFailure as WireProbeFailure } from "./gen/layout/v1/layout_pb.js";
import { EntryState } from "./gen/storage/v1/storage_pb.js";
import { MAX_CHUNKS_PER_FILE } from "./layout.js";
import { retryControlPlane, sleep } from "./retry.js";
import type { Source } from "./source.js";
import { rpcDeadlineMs } from "./tuning.js";
import { Grants, NotCommitted, chainWrite } from "./write.js";

export interface UploadResult {
  fileId: bigint;
  dataHash: string;
  dedup: boolean;
}

// UploadProgress is reported after each chunk is stored: the file's id (known
// from the start, so a caller can ask for its status), and the chunks done.
export interface UploadProgress {
  fileId: bigint;
  chunksDone: number;
  chunks: number;
}

export interface UploadOptions {
  onProgress?: (p: UploadProgress) => void;
  signal?: AbortSignal;
}

// uploadFile uploads src for user: hash it, SubmitUpload, write each chunk
// not already stored, CompleteUpload (the Go client's Client.UploadFile).
// With want, src must hash to it: a source that changed since it was hashed
// to want is an IntegrityError before anything is submitted.
export async function uploadFile(env: Env, user: string, src: Source, opts: UploadOptions = {}, want?: Uint8Array): Promise<UploadResult> {
  const { signal } = opts;
  const t = env.tuning;

  // The data hash commits to the chunk size, so the layout's comes first.
  const { chunkSize } = await retryControlPlane(t, isTransient, () => env.placement.refresh(signal), signal);
  const n = numChunks(src.size, chunkSize);
  if (n > MAX_CHUNKS_PER_FILE) {
    throw new UsageError(`${src.size} bytes is ${n} chunks of ${chunkSize} bytes, more than one message carries (${MAX_CHUNKS_PER_FILE}); at most ${BigInt(MAX_CHUNKS_PER_FILE) * chunkSize} bytes at this chunk size`);
  }
  const chunkLen = (i: number) => Number(src.size - BigInt(i) * chunkSize < chunkSize ? src.size - BigInt(i) * chunkSize : chunkSize);
  const leaves: Uint8Array[] = [];
  for (let i = 0; i < n; i++) {
    signal?.throwIfAborted();
    leaves.push(leaf(await src.read(BigInt(i) * chunkSize, chunkLen(i))));
  }
  const dataHash = dataHashOf(chunkSize, src.size, root(leaves));
  checkHashed(dataHash, want);

  const resp = await retryControlPlane(t, isTransient,
    () => env.layout.submitUpload({ user, fileSize: src.size, dataHash, chunkHashes: pack(leaves) }, signal ? { signal } : {}), signal);
  const fileId = resp.fileId;
  if (resp.dedup) return { fileId, dataHash: toHex(dataHash), dedup: true };
  if (resp.chunkSize !== chunkSize) throw new StorageError(`the layout cut at ${resp.chunkSize} bytes after GetLayout reported ${chunkSize}`);

  const grants = new Grants();
  grants.add(resp.startPos, BigInt(n), resp.writeCapability);
  let stored: boolean[] | undefined;
  try {
    stored = await storedChunks(env, fileId, resp.startPos, n, chunkSize, signal);
  } catch (e) {
    signal?.throwIfAborted();
    process.emitWarning(`upload of file ${fileId}: rewriting all ${n} chunks: could not learn which are stored: ${(e as Error).message}`);
  }

  const positions: bigint[] = [];
  for (let i = 0; i < n; i++) {
    signal?.throwIfAborted();
    const chunk = await src.read(BigInt(i) * chunkSize, chunkLen(i));
    // Positions are write-once: other bytes than those hashed could never
    // complete the file.
    if (!equal(leaf(chunk), leaves[i]!)) throw new IntegrityError(`chunk ${i} changed since it was hashed: the file was modified during the upload`);
    const initial = resp.startPos + BigInt(i);
    positions.push(stored?.[i] ? initial : await uploadChunk(env, grants, fileId, i, initial, chunk, signal));
    opts.onProgress?.({ fileId, chunksDone: i + 1, chunks: n });
  }
  // What was hashed is what is stored; a source that has grown since would
  // be stored cut short.
  if (await src.grewPastSize()) throw new IntegrityError(`the file grew during the upload: it holds more than the ${src.size} bytes hashed`);

  await complete(env, fileId, positions, signal);
  return { fileId, dataHash: toHex(dataHash), dedup: false };
}

// checkHashed refuses a source that hashed to dataHash when it was to hash
// to want: it changed since it was hashed to want.
export function checkHashed(dataHash: Uint8Array, want: Uint8Array | undefined): void {
  if (want && !equal(dataHash, want)) {
    throw new IntegrityError(`the source no longer hashes to ${toHex(want)}, but to ${toHex(dataHash)}: it changed since it was hashed`);
  }
}

// uploadChunk commits chunk i, first at initial. A chunk not committed
// leaves its position to the layout and is written at a fresh one from
// NextTokens, up to reTokenAttempts positions in all, after a backoff when a
// replica could not be reached and at once when it refused. All share the
// chunk's one retry window.
async function uploadChunk(env: Env, grants: Grants, fileId: bigint, i: number, initial: bigint, chunk: Uint8Array, signal?: AbortSignal): Promise<bigint> {
  const t = env.tuning;
  const until = Date.now() + t.retryWindowMs;
  let pause = t.retryBackoffMs;
  let pos = initial;
  let last: NotCommitted | undefined;
  for (let attempt = 1; attempt <= t.reTokenAttempts; attempt++) {
    try {
      await chainWrite(env, grants, pos, chunk, until, signal);
      return pos;
    } catch (e) {
      if (!(e instanceof NotCommitted)) throw e;
      last = e;
    }
    signal?.throwIfAborted();
    if (attempt === t.reTokenAttempts) break;
    if (isTransient(last.cause)) {
      // The replica could not be reached, and a fresh position may well be
      // on its stripe too: give it a moment first.
      await sleep(Math.min(pause, t.retryMaxBackoffMs), signal);
      pause = Math.min(2 * pause, t.retryMaxBackoffMs);
    }
    const tok = await retryControlPlane(t, isTransient, () => env.placement.tokens(fileId, 1, signal), signal);
    grants.add(tok.startPos, 1n, tok.capability);
    pos = tok.startPos;
  }
  throw new StorageError(`chunk ${i}: not committed after ${t.reTokenAttempts} attempts (last position ${pos}): ${last!.message}`, { cause: last });
}

// storedChunks tells a resumed upload which of its n chunks, reserved from
// start, are stored already. A reservation whose first position is EMPTY on
// its head is fresh: nothing is. Otherwise CompleteUpload over the whole
// reservation names the positions not yet on every replica; the rest are.
async function storedChunks(env: Env, fileId: bigint, start: bigint, n: number, chunkSize: bigint, signal?: AbortSignal): Promise<boolean[] | undefined> {
  if (n === 0) return undefined;
  const t = env.tuning;
  const { epoch, replicas } = await env.placement.resolve(start, signal);
  const head = replicas[0];
  if (!head) throw new StorageError(`position ${start}: no replicas`);
  const read = () => env.transport.read(head, { epoch, position: start }, Date.now() + rpcDeadlineMs(t, Number(chunkSize)), signal);
  let first;
  for (let retries = 0; ; retries++) {
    try {
      first = await read();
      break;
    } catch (e) {
      // A busy head is not asked again; nor is one past its retries.
      if (!isTransient(e) || isNodeBusy(e) || retries >= t.retriesPerReplica) throw e;
    }
  }
  if (first.state === EntryState.EMPTY) return undefined;
  const positions = Array.from({ length: n }, (_, i) => start + BigInt(i));
  const resp = await retryControlPlane(t, isCompleteTransient, () => env.layout.completeUpload({ fileId, positions }, signal ? { signal } : {}), signal);
  if (resp.status !== FileStatus.AVAILABLE && (resp.status !== FileStatus.PENDING || resp.failures.length === 0)) {
    throw new StorageError(`the layout answered ${FileStatus[resp.status]} with ${resp.failures.length} failures`);
  }
  const stored = new Array<boolean>(n).fill(true);
  for (const f of resp.failures) if (f.position >= start && f.position - start < BigInt(n)) stored[Number(f.position - start)] = false;
  return stored;
}

// complete asks the layout to verify the upload. PENDING is asked again,
// after a pause doubling from completeRetryBackoffMs: completeAttempts times
// in all, and for as long as controlPlaneWaitMs while every failure is a
// replica unreachable or behind the epoch, which waiting heals.
async function complete(env: Env, fileId: bigint, positions: bigint[], signal?: AbortSignal): Promise<void> {
  const t = env.tuning;
  const deadline = Date.now() + t.controlPlaneWaitMs;
  let pause = t.completeRetryBackoffMs;
  for (let attempt = 1; ; attempt++) {
    const resp = await retryControlPlane(t, isCompleteTransient, () => env.layout.completeUpload({ fileId, positions }, signal ? { signal } : {}), signal);
    if (resp.status === FileStatus.AVAILABLE) return;
    const failures = resp.failures;
    const healing = failures.length > 0 && failures.every((f) => f.unreachable || f.epochBehind);
    if (attempt >= t.completeAttempts && !(healing && Date.now() < deadline)) throw new NotAvailableError(fileId, attempt, failures.map(toProbeFailure));
    await sleep(pause, signal);
    pause = Math.min(2 * pause, Math.max(t.controlPlaneMaxBackoffMs, t.completeRetryBackoffMs));
  }
}

const toProbeFailure = (f: WireProbeFailure): ProbeFailure => ({
  position: f.position, endpoint: f.endpoint, state: f.state, unreachable: f.unreachable, epochBehind: f.epochBehind, hashMismatch: f.hashMismatch,
});
