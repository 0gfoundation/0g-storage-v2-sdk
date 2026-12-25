import type { MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { Leaves } from "../datahash.js";
import { StorageError } from "../errors.js";
import { sleep } from "../retry.js";
import { Reason, WriteVerdict, type WriteHeaderSchema, type WritePartSchema } from "../gen/kvinstance/v1/instance_pb.js";
import { signUpload, type KvDomain, type KvSigner } from "./auth.js";
import type { KvClient, KvOutcome, KvStorage, KvStream } from "./client.js";
import { KvPendingError, KvRefused, REASONS } from "./errors.js";
import { accountBytes, accountText, KV_LABEL } from "./keys.js";
import { KV_MAX_PART_SIZE } from "./limits.js";
import type { NodeConn } from "./node.js";
import { encodeRecord, type KvRecord } from "./record.js";
import { newNonce } from "./txn.js";

// KvResult is a write's record: its position (K3) and the outcome the node
// gave it.
export interface KvResult {
  position: bigint;
  outcome: KvOutcome;
}

// Writer is what a write goes through: the node, or storage when given;
// the signer of the node's Upload statement in domain, over the record's
// data hash at the node's chunk size.
export interface Writer {
  node: NodeConn;
  signer: KvSigner;
  domain: KvDomain;
  storage: KvStorage | undefined;
  chunkSize: bigint;
}

// Sent is a sent record's position, or the node's pre-check conflict:
// nothing was uploaded.
export type Sent = { position: bigint } | { conflict: true };

// CommitOptions are a commit's policy: at most maxResends re-runs or
// re-sends; the wait asks again every outcomePollMs; drop marks a DROP
// record; signal is the caller's, the one thing besides the node's answer
// that ends the wait.
export interface CommitOptions {
  maxResends: number;
  outcomePollMs: number;
  drop?: boolean;
  signal?: AbortSignal;
}

// A pre-check conflict: the node uploaded nothing.
const PRECHECK_CONFLICT: KvOutcome = { kind: "conflict", applied: 0n };

// commit encodes the record build makes, sends it on s's owner and waits
// for its fate (K8). A record K1 refuses is a UsageError before anything is
// sent. A committed record answers its result.
//   - A conflict, stored or the pre-check's, calls build again, so a run's
//     transaction re-runs from new reads at a new snapshot: the same writes
//     under a newer snapshot would overwrite the write they conflicted with.
//   - A hole (fate) re-sends the same record with a new nonce.
// Re-runs and re-sends share one budget of o.maxResends, at most
// 1 + maxResends records in all; past it the conflict or none is a
// KvRefused at the last record's position (0n for a pre-check). An
// unfollowed answer is a KvPendingError (fate); any other outcome is a
// KvRefused at its position. A build answering undefined, a
// run whose transaction writes nothing, sends nothing and answers
// undefined.
export function commit(c: KvClient, w: Writer, s: KvStream, build: () => KvRecord, o: CommitOptions): Promise<KvResult>;
export function commit(c: KvClient, w: Writer, s: KvStream, build: () => Promise<KvRecord | undefined>, o: CommitOptions): Promise<KvResult | undefined>;
export async function commit(c: KvClient, w: Writer, s: KvStream, build: () => KvRecord | Promise<KvRecord | undefined>, o: CommitOptions): Promise<KvResult | undefined> {
  let rec = await build();
  for (let left = o.maxResends; rec !== undefined; left--) {
    const sent = await send(w, s.owner, encodeRecord(rec), o.signal);
    const position = "conflict" in sent ? 0n : sent.position;
    const f = "conflict" in sent ? PRECHECK_CONFLICT : await fate(c, s, position, o);
    if (f !== HOLE && f.kind === "committed") return { position, outcome: f };
    if (f !== HOLE && f.kind !== "conflict") throw new KvRefused(f, position);
    if (left === 0) throw new KvRefused(f === HOLE ? { kind: "none" } : f, position);
    rec = f === HOLE ? { ...rec, nonce: newNonce() } : await build();
  }
  return undefined;
}

// HOLE is fate's answer for a record whose upload storage released or
// deleted: its stream existed, created below it.
const HOLE = Symbol("hole");

// fate waits for the outcome of the record at position, at once and then
// every o.outcomePollMs while it is pending. Storage decides a record's
// fate and the node reports it: nothing here infers one from time, so only
// the node's answer or the caller's abort ends the wait (asked). An
// unfollowed answer is no fate, the node does not follow the owner: the
// wait ends as a KvPendingError marked unfollowed, never re-sent. A none
// covers a hole, a record naming a missing stream, an outcome hidden from
// the caller and a committed DROP, so it asks the node's Stream:
//   - at an applied position at or below the record, a lagging node may
//     show a dropped stream as existing: nothing is decided, and the
//     outcome is asked again;
//   - above it, the stream existing, created below the record, is a HOLE;
//   - anything else is the none, or for a DROP its commit; but Stream
//     shows every stream missing to a key that cannot see it, so a DROP's
//     missing stream is its commit only for a key Status answers, the
//     owner's reading key (owns).
// A key holding none of its account's rights at the node (its storage.read
// flag off) reads none and every stream missing: it writes blind and
// learns no outcome, and its record is never re-sent.
async function fate(c: KvClient, s: KvStream, position: bigint, o: CommitOptions): Promise<KvOutcome | typeof HOLE> {
  const call = o.signal ? { signal: o.signal } : {};
  for (;; await pause(position, o)) {
    const out = await asked(position, o, () => c.outcome(s, position, call));
    if (out === undefined || out.kind === "pending") continue;
    if (out.kind === "unfollowed") throw new KvPendingError(position, undefined, true);
    if (out.kind !== "none") return out;
    const info = await asked(position, o, () => c.info(s, call));
    if (info === undefined || info.applied <= position) continue;
    if (info.exists && info.createdAt < position) return HOLE;
    if (!o.drop) return out;
    const seen = info.exists || (await asked(position, o, () => owns(c, s, call)));
    if (seen === undefined) continue;
    return seen ? { kind: "committed", applied: info.applied } : out;
  }
}

// owns is whether the client's key reads as s's owner: Status answers the
// owner's keys whose read flag is on, and PermissionDenied any other.
async function owns(c: KvClient, s: KvStream, call: { signal?: AbortSignal }): Promise<boolean> {
  try {
    await c.status(s.owner, call);
    return true;
  } catch (e) {
    if (e instanceof ConnectError && e.code === Code.PermissionDenied) return false;
    throw e;
  }
}

// asked is a node call made while the fate of the record at position is
// unknown. The node's FailedPrecondition (the owner halted), Unavailable
// (the owner unserved, the node restarting or out of reach) and
// ResourceExhausted (too many reads in flight; retry) say nothing of the
// record: asked answers undefined, and the wait asks again. A halted owner
// waits for storage's repair or the operator, never the client. Any
// other error, or the caller's abort, is a KvPendingError at position, its
// cause the error or the abort's reason: nothing is re-sent or deleted.
const WAITS: ReadonlySet<Code> = new Set([Code.FailedPrecondition, Code.Unavailable, Code.ResourceExhausted]);

async function asked<T>(position: bigint, o: CommitOptions, call: () => Promise<T>): Promise<T | undefined> {
  try {
    return await call();
  } catch (e) {
    if (o.signal?.aborted) throw new KvPendingError(position, o.signal.reason);
    if (e instanceof ConnectError && WAITS.has(e.code)) return undefined;
    throw new KvPendingError(position, e);
  }
}

// pause waits o.outcomePollMs between a wait's asks; an abort is a
// KvPendingError at position.
async function pause(position: bigint, o: CommitOptions): Promise<void> {
  try {
    await sleep(o.outcomePollMs, o.signal);
  } catch {
    throw new KvPendingError(position, o.signal?.reason);
  }
}

// send uploads record as a zg-kv file of owner (UUID text) and answers its
// position, or the node's pre-check conflict. Through the node, a pre-check
// refusal is a KvRefused at 0n. With storage, the record is the caller's
// own upload, with no pre-check (K7), at file id − 1 (K3). Any other error,
// a broken write or a thrown upload, is thrown as is: the record may exist,
// so it is never re-sent. The owner is named in its lowercase form, the
// one the node and the relayer rebuild the Upload statement with.
export async function send(w: Writer, ownerText: string, record: Uint8Array, signal?: AbortSignal): Promise<Sent> {
  const owner = accountText(accountBytes(ownerText));
  const call = signal ? { signal } : {};
  if (w.storage) {
    const { fileId } = await w.storage.upload(record, { owner, label: KV_LABEL, ...call });
    return { position: fileId - 1n };
  }
  const r = await w.node.client.write(parts(await header(w, owner, record), record), call);
  switch (r.verdict) {
    case WriteVerdict.UPLOADED:
      return { position: r.position };
    case WriteVerdict.CONFLICT:
      return { conflict: true };
    case WriteVerdict.REFUSED:
      throw new KvRefused({ kind: "refused" }, 0n);
    case WriteVerdict.INVALID: {
      const reason = REASONS[r.reason - 1];
      if (reason === undefined) throw new StorageError(`kv: the node answered an invalid write with reason ${r.reason}`);
      // Replay stores a record missing a right as denied, the rest as
      // invalid (K5): the pre-check reports the kind it would store.
      throw new KvRefused({ kind: r.reason >= Reason.NOT_OWNER ? "denied" : "invalid", reason, entryIndex: r.entryIndex }, 0n);
    }
    default:
      throw new StorageError(`kv: the node answered write verdict ${r.verdict}`);
  }
}

// header is record's Write header: the relayer's Upload statement of a
// zg-kv file of owner, over its data hash at the node's chunk size, signed
// now. It always names the owner, the writer's own account included, so
// the node recovers one statement form.
async function header(w: Writer, owner: string, record: Uint8Array): Promise<MessageInitShape<typeof WriteHeaderSchema>> {
  const leaves = new Leaves(w.chunkSize);
  leaves.add(record);
  const size = BigInt(record.length);
  const dataHash = leaves.sum(size);
  const signedAt = BigInt(Math.floor(Date.now() / 1000));
  const signature = await signUpload(w.signer, w.domain, { owner, dataHash, size, signedAt });
  return { owner: accountBytes(owner), dataHash, size, signedAt, signature };
}

// parts is a Write's stream: the header, then record in parts of at most
// KV_MAX_PART_SIZE.
async function* parts(h: MessageInitShape<typeof WriteHeaderSchema>, record: Uint8Array): AsyncIterable<MessageInitShape<typeof WritePartSchema>> {
  yield { part: { case: "header", value: h } };
  for (let off = 0; off < record.length; off += KV_MAX_PART_SIZE) {
    yield { part: { case: "data", value: record.subarray(off, off + KV_MAX_PART_SIZE) } };
  }
}
