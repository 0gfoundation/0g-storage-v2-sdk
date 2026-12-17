import { randomBytes } from "node:crypto";
import { create, toBinary } from "@bufbuild/protobuf";
import { StorageError, UsageError } from "../errors.js";
import { Outcome } from "../gen/kv/v1/kv_pb.js";
import {
  CommitAckSchema, CommitEndSchema, CommitHeaderSchema, CommitPartSchema, CommitWriteSchema, Instance, type CommitPart, type CommitReply,
} from "../gen/kvinstance/v1/instance_pb.js";
import type { KvCallOptions, KvClient, KvValue } from "./client.js";
import { KvAbortError, KvTxnDoneError, KvUnknownOutcomeError, abortRefusal, kvError, type KvOutcome } from "./errors.js";
import { KV_MAX_PART_SIZE, bytesOf, streamBytes, type Bytes } from "./keys.js";
import { KvIterator, count, inRange, mergeScan, readerWrite, type KvEntry, type KvScanOptions, type LocalWrite } from "./scan.js";
import type { Signed } from "./sign.js";

const COMMIT = `/${Instance.typeName}/${Instance.method.commit.name}`;
const SALT_BYTES = 16;

// Write is a buffered write: a delete, a value, or the size bytes a source
// yields, read at Commit.
export interface Write {
  stream: Uint8Array;
  key: Uint8Array;
  del: boolean;
  value: Uint8Array | undefined;
  source: AsyncIterable<Uint8Array> | Iterable<Uint8Array> | undefined;
  size: bigint;
}

interface ReadSet {
  stream: Uint8Array;
  keys: Uint8Array[];
  seen: Set<string>;
  whole: boolean;
}

const idOf = (stream: Uint8Array, key: Uint8Array): string => Buffer.from(stream).toString("hex") + ":" + Buffer.from(key).toString("hex");
const quote = (key: Uint8Array): string => JSON.stringify(new TextDecoder().decode(key));
const part = (p: CommitPart["part"]): CommitPart => create(CommitPartSchema, { part: p });
const sixteen = (b: Uint8Array): Uint8Array => {
  const out = new Uint8Array(16);
  out.set(b.subarray(0, 16));
  return out;
};

// KvTxn is a serializable transaction (transactional-kv-design.md §4):
// reads at one snapshot, buffered writes, and a read set, all kept here;
// commit sends them in one call. A transaction commits once.
export class KvTxn {
  // reads and writes are in the order they were made; a later write of a
  // key replaces the earlier in its place.
  readonly reads: ReadSet[] = [];
  private readonly readIdx = new Map<string, ReadSet>();
  readonly writes: Write[] = [];
  private readonly writeIdx = new Map<string, number>();
  // An unknown outcome's record and the declaration its uploaded event
  // carried, which a resolve sends back.
  private record = 0n;
  private declaration: Uint8Array = new Uint8Array();
  done = false;
  // The client is #private, out of every log of the transaction.
  readonly #client: KvClient;

  constructor(client: KvClient, readonly snapshot: bigint) {
    this.#client = client;
  }

  readsOf(stream: Uint8Array): ReadSet {
    const id = Buffer.from(stream).toString("hex");
    let rs = this.readIdx.get(id);
    if (!rs) {
      rs = { stream, keys: [], seen: new Set(), whole: false };
      this.readIdx.set(id, rs);
      this.reads.push(rs);
    }
    return rs;
  }

  // get is key's value: the transaction's own write if it made one, else
  // the value at its snapshot, which joins the read set.
  async get(stream: Uint8Array, key: Bytes, options: KvCallOptions = {}): Promise<KvValue> {
    if (this.done) throw new KvTxnDoneError();
    const s = streamBytes(stream);
    const k = bytesOf(key);
    const i = this.writeIdx.get(idOf(s, k));
    if (i !== undefined) {
      const w = this.writes[i]!;
      if (w.del) return { found: false, version: 0n, at: this.snapshot, value: undefined };
      if (w.source) throw readerWrite();
      return { found: true, version: 0n, at: this.snapshot, value: w.value!.slice() };
    }
    // At commit 0 nothing exists; at 0 would mean the applied number.
    const v = this.snapshot > 0n ? await this.#client.get(s, k, { ...options, at: this.snapshot }) : { found: false, version: 0n, at: 0n, value: undefined };
    const rs = this.readsOf(s);
    const id = Buffer.from(k).toString("hex");
    if (!rs.seen.has(id)) {
      rs.seen.add(id);
      rs.keys.push(k.slice());
    }
    return v;
  }

  // scan iterates stream's keys at the snapshot merged with the
  // transaction's own buffered writes (puts added or replaced, deletes
  // removed), and reads the whole stream: any later commit to it conflicts.
  // The snapshot's keys are paged as the iteration goes, so a limit reads no
  // more than it needs.
  scan(stream: Uint8Array, options: KvScanOptions = {}): KvIterator {
    const call = options.signal ? { signal: options.signal } : {};
    return new KvIterator(this.#client, stream, this.snapshot, () => this.merged(stream, options), call);
  }

  private async *merged(stream: Uint8Array, o: KvScanOptions): AsyncGenerator<KvEntry> {
    if (this.done) throw new KvTxnDoneError();
    const s = streamBytes(stream);
    const limit = count("limit", o.limit);
    this.readsOf(s).whole = true;
    const local: LocalWrite[] = this.writes
      .filter((w) => Buffer.from(w.stream).equals(s) && inRange(w.key, o))
      .map((w) => ({ del: w.del, entry: { key: w.key, version: 0n, size: w.size, value: w.value, inline: w.source === undefined } }))
      .sort((a, b) => Buffer.compare(a.entry.key, b.entry.key) * (o.reverse ? -1 : 1));
    const deletes = local.filter((w) => w.del).length;
    let remote: KvIterator | undefined;
    if (this.snapshot > 0n) { // at commit 0 nothing exists; at 0 would mean the applied number
      const pageSize = count("pageSize", o.pageSize) || (limit > 0 ? limit + deletes : 0); // enough for the limit, even past every buffered delete
      const range: KvScanOptions = { ...o, at: this.snapshot, pageSize };
      delete range.limit;
      delete range.fresh;
      remote = this.#client.scan(s, range);
    }
    yield* mergeScan(local, remote, o.reverse ?? false, limit);
  }

  private buffer(w: Write): void {
    if (this.done) throw new KvTxnDoneError();
    const id = idOf(w.stream, w.key);
    const i = this.writeIdx.get(id);
    if (i !== undefined) {
      this.writes[i] = w;
      return;
    }
    this.writeIdx.set(id, this.writes.length);
    this.writes.push(w);
  }

  // put buffers key = value.
  put(stream: Uint8Array, key: Bytes, value: Bytes): void {
    const v = bytesOf(value).slice();
    this.buffer({ stream: streamBytes(stream).slice(), key: bytesOf(key).slice(), del: false, value: v, source: undefined, size: BigInt(v.length) });
  }

  // putStream buffers key = the size bytes source yields, read at commit: a
  // source yielding fewer or more fails the commit before its upload. A
  // source is read once, so a transaction that wrote one cannot read the key
  // back, and a commit refused once source was read is not sent again.
  putStream(stream: Uint8Array, key: Bytes, source: AsyncIterable<Uint8Array> | Iterable<Uint8Array>, size: bigint | number): void {
    const n = typeof size === "bigint" ? size : Number.isSafeInteger(size) ? BigInt(size) : -1n;
    if (n < 0n) throw new UsageError(`a value's size must be a whole number, not negative, got ${size}`);
    this.buffer({ stream: streamBytes(stream).slice(), key: bytesOf(key).slice(), del: false, value: undefined, source, size: n });
  }

  // delete buffers a delete of key.
  delete(stream: Uint8Array, key: Bytes): void {
    this.buffer({ stream: streamBytes(stream).slice(), key: bytesOf(key).slice(), del: true, value: undefined, source: undefined, size: 0n });
  }

  // commit commits the transaction: its commit number, a KvAbortError or a
  // KvUnknownOutcomeError. After it returned, whatever it returned, every
  // call but resolve is a KvTxnDoneError, and the values are let go.
  async commit(options: KvCallOptions = {}): Promise<bigint> {
    if (this.done) throw new KvTxnDoneError();
    this.done = true;
    try {
      return await this.send(false, options);
    } finally {
      for (const w of this.writes) {
        w.value = undefined;
        w.source = undefined;
      }
    }
  }

  // resolve asks again for the outcome of a Commit that was unknown, with the
  // same record: the reads and writes go again in their order, with no
  // values, and the declaration its uploaded event carried; the original
  // answer comes back. A call that fails leaves the outcome unknown.
  async resolve(options: KvCallOptions = {}): Promise<bigint> {
    if (this.record === 0n) throw new StorageError("kv: no unknown outcome to resolve");
    return this.send(true, options);
  }

  // send runs the Commit, signed with a fresh salt, once more after a stale
  // statement's refusal while the client still holds every value it sends.
  private async send(resolving: boolean, options: KvCallOptions): Promise<bigint> {
    const c = this.#client;
    for (let again = false; ; again = true) {
      const at: Attempt = { signed: undefined, readSource: false };
      try {
        return await this.attempt(resolving, options.signal, at);
      } catch (e) {
        // A stale statement's refusal sets the clock either way; the Commit
        // goes again only while every value it sends is still held.
        if (c.resignable(e, at.signed) && !again && !at.readSource) continue;
        throw kvError(e, "kv Commit", c.signer);
      }
    }
  }

  // attempt streams the header, the writes and their values, and the end;
  // answers the uploaded event with an ack naming its record; and maps the
  // reply. A call that ends after uploaded, broken or by an event it does
  // not expect, is an unknown outcome naming the record; one that ends
  // before it committed nothing. The call ends on every return.
  private async attempt(resolving: boolean, signal: AbortSignal | undefined, at: Attempt): Promise<bigint> {
    const c = this.#client;
    const header = {
      snapshot: this.snapshot,
      salt: new Uint8Array(randomBytes(SALT_BYTES)),
      reads: this.reads.map((r) => ({ stream: r.stream, keys: r.keys, wholeStream: r.whole })),
      ...(resolving && { record: this.record, declaration: this.declaration }),
    };
    const first = part({ case: "header", value: create(CommitHeaderSchema, header) });
    at.signed = c.sign(COMMIT, toBinary(CommitPartSchema, first));
    const ending = new AbortController();
    let acked: (p: CommitPart | undefined) => void = () => {};
    const ack = new Promise<CommitPart | undefined>((r) => { acked = r; });
    const failed: { err?: StorageError } = {};
    const parts = this.parts(first, resolving, ack, at, failed);
    let record = 0n;
    try {
      const res = await c.transport.stream(Instance.method.commit, signal ? AbortSignal.any([signal, ending.signal]) : ending.signal, undefined, at.signed?.headers, parts);
      for await (const ev of res.message) {
        if (ev.event.case === "uploaded" && !resolving && record === 0n) {
          record = ev.event.value.record;
          this.declaration = ev.event.value.declaration.slice();
          acked(part({ case: "ack", value: create(CommitAckSchema, { record }) }));
          continue;
        }
        if (ev.event.case === "reply") return this.outcome(ev.event.value, record);
        // An event of no known kind, or a second uploaded, ends the call as a
        // break does: never read as an answer.
        throw new StorageError("kv Commit: an event the client did not expect");
      }
      throw new StorageError("kv Commit: the call ended without a reply");
    } catch (e) {
      if (failed.err) throw failed.err;
      if (e instanceof KvAbortError || e instanceof KvUnknownOutcomeError) throw e;
      if (record !== 0n && !resolving) {
        this.record = record;
        throw new KvUnknownOutcomeError(record, this, { cause: e });
      }
      throw e;
    } finally {
      acked(undefined);
      ending.abort();
    }
  }

  // parts are a Commit's parts: the header, each write and its value in
  // parts of at most KV_MAX_PART_SIZE (none when resolving), the end, and
  // the ack once the uploaded event names its record.
  private async *parts(first: CommitPart, resolving: boolean, ack: Promise<CommitPart | undefined>, at: Attempt, failed: { err?: StorageError }): AsyncGenerator<CommitPart> {
    yield first;
    for (const w of this.writes) {
      yield part({ case: "write", value: create(CommitWriteSchema, { stream: w.stream, key: w.key, delete: w.del, size: w.size }) });
      if (w.del || resolving) continue;
      if (w.value) {
        for (let o = 0; o < w.value.length; o += KV_MAX_PART_SIZE) yield part({ case: "data", value: w.value.subarray(o, o + KV_MAX_PART_SIZE) });
        continue;
      }
      at.readSource = true;
      yield* fromSource(w, failed);
    }
    yield part({ case: "end", value: create(CommitEndSchema) });
    const a = await ack;
    if (a) yield a;
  }

  // outcome maps a Commit's reply; an unknown one keeps its record for
  // resolve. An outcome the client does not know is an error naming it,
  // never taken for a commit or an abort to re-run.
  private outcome(r: CommitReply, record: bigint): bigint {
    if (r.unknown) {
      this.record = record || this.record || r.record;
      throw new KvUnknownOutcomeError(this.record, this);
    }
    this.record = 0n;
    switch (r.outcome) {
      case Outcome.COMMITTED:
        return r.commit;
      case Outcome.CONFLICT:
      case Outcome.SNAPSHOT_TOO_OLD:
      case Outcome.NEW_SEQUENCER:
      case Outcome.REFUSED:
        throw new KvAbortError(Outcome[r.outcome] as KvOutcome, r.conflictCommit, sixteen(r.conflictStream), sixteen(r.conflictKey), r.detail, abortRefusal(r.refusal));
    }
    throw new StorageError(`kv: the instance answered outcome ${r.outcome}, which the client does not know`);
  }
}

interface Attempt {
  signed: Signed | undefined;
  readSource: boolean;
}

// fromSource is a source's bytes as data parts of at most
// KV_MAX_PART_SIZE, failing a source that yields fewer or more than its
// size: never a prefix of its value committed. Only the source's own
// failures go in failed, which the Commit reports ahead of its call's error;
// a throw at a yield is the call failing (connect throws its error into the
// parts), which propagates as the call's. A source left unfinished is
// closed.
async function* fromSource(w: Write, failed: { err?: StorageError }): AsyncGenerator<CommitPart> {
  const fail = (e: unknown): StorageError =>
    (failed.err = e instanceof StorageError ? e : new StorageError(`kv: the value of ${quote(w.key)} failed: ${(e as Error).message}`, { cause: e }));
  const src = w.source!;
  const it = (Symbol.asyncIterator in src ? src[Symbol.asyncIterator]() : src[Symbol.iterator]()) as AsyncIterator<Uint8Array> | Iterator<Uint8Array>;
  let left = w.size;
  let finished = false;
  try {
    for (;;) {
      let r: IteratorResult<Uint8Array>;
      try {
        r = await it.next();
      } catch (e) {
        finished = true;
        throw fail(e);
      }
      if (r.done) {
        finished = true;
        break;
      }
      for (let c = r.value; c.length > 0; ) {
        if (left === 0n) throw fail(new StorageError(`kv: the value of ${quote(w.key)} yields more than its size, ${w.size} bytes`));
        const n = Math.min(c.length, KV_MAX_PART_SIZE, Number(left));
        yield part({ case: "data", value: c.slice(0, n) });
        c = c.subarray(n);
        left -= BigInt(n);
      }
    }
  } finally {
    if (!finished) await it.return?.();
  }
  if (left > 0n) throw fail(new StorageError(`kv: the value of ${quote(w.key)} ended ${left} bytes short`));
}
