import { StorageError, UsageError } from "../errors.js";
import { Instance } from "../gen/kvinstance/v1/instance_pb.js";
import type { KvCallOptions, KvClient } from "./client.js";
import { KV_MAX_SCAN_LIMIT, bytesOf, streamBytes, type Bytes } from "./keys.js";

// KvScanOptions bound a scan: [from, to) (no to: to the end) or the keys
// with prefix; at most limit keys in all (0, the default: every one), last
// first when reverse; at commit at (0: the instance's applied number), or
// synced to the layout's last first when fresh; pageSize keys per request
// (0, or above KV_MAX_SCAN_LIMIT: that limit).
export interface KvScanOptions extends KvCallOptions {
  from?: Bytes;
  to?: Bytes;
  prefix?: Bytes;
  limit?: number;
  reverse?: boolean;
  at?: bigint;
  fresh?: boolean;
  pageSize?: number;
}

// KvEntry is one live key of a scan. value is set when inline; otherwise
// KvIterator.value reads it at the scan's commit.
export interface KvEntry {
  key: Uint8Array;
  version: bigint;
  size: bigint;
  value: Uint8Array | undefined;
  inline: boolean;
}

// readerWrite is a transaction's own write from a source, which cannot be
// read back without consuming it.
export const readerWrite = () => new StorageError("kv: the transaction wrote this key from a source");

// KvIterator walks a scan's keys, page by page, all at the first page's
// commit, so later commits never show in it; once.
export class KvIterator implements AsyncIterable<KvEntry> {
  private commit: bigint;
  private readonly entries: AsyncGenerator<KvEntry>;
  // The client is #private, out of every log of the iterator.
  readonly #client: KvClient;

  constructor(
    client: KvClient,
    private readonly stream: Uint8Array,
    at: bigint,
    entries: (it: KvIterator) => AsyncGenerator<KvEntry>,
    private readonly options: KvCallOptions = {},
  ) {
    this.#client = client;
    this.commit = at;
    this.entries = entries(this);
  }

  // at is the commit the scan reads, known once the first page arrived.
  get at(): bigint {
    return this.commit;
  }

  set at(n: bigint) {
    this.commit = n;
  }

  // value is entry's value: inline, or read at the scan's commit.
  async value(entry: KvEntry): Promise<Uint8Array> {
    if (entry.inline && entry.value) return entry.value;
    if (entry.version === 0n) throw readerWrite();
    return (await this.#client.get(this.stream, entry.key, { at: this.commit, ...this.options })).value ?? new Uint8Array();
  }

  [Symbol.asyncIterator](): AsyncIterator<KvEntry> {
    return this.entries;
  }
}

export const count = (name: string, n: number | undefined): number => {
  if (n !== undefined && !(Number.isSafeInteger(n) && n >= 0)) throw new UsageError(`${name} must be a whole number, not negative, got ${n}`);
  return n ?? 0;
};

// scanPages is the entries of stream's live keys, fetched a page at a time
// at the iterator's commit, each page asking for at most what the limit
// leaves.
export async function* scanPages(c: KvClient, stream: Uint8Array, o: KvScanOptions, it: KvIterator): AsyncGenerator<KvEntry> {
  const limit = count("limit", o.limit);
  const pageSize = count("pageSize", o.pageSize);
  const req = { stream: streamBytes(stream), from: bytesOf(o.from ?? ""), to: bytesOf(o.to ?? ""), prefix: bytesOf(o.prefix ?? ""), reverse: o.reverse ?? false };
  const call = o.signal ? { signal: o.signal } : {};
  if (o.fresh) it.at = (await c.unary(Instance.method.begin, { fresh: true }, call)).snapshot;
  let cursor: Uint8Array = new Uint8Array();
  for (let n = 0; limit === 0 || n < limit; ) {
    let page = pageSize;
    if (limit > 0 && (page === 0 || page > limit - n)) page = limit - n;
    if (page <= 0 || page > KV_MAX_SCAN_LIMIT) page = KV_MAX_SCAN_LIMIT;
    const r = await c.unary(Instance.method.scan, { ...req, limit: page, at: it.at, cursor }, call);
    it.at = r.at;
    for (const e of r.entries) {
      if (limit > 0 && n >= limit) return;
      n++;
      yield { key: e.key, version: e.version, size: e.size, inline: e.inline, value: e.inline ? e.value : undefined };
    }
    if (r.cursor.length === 0) return;
    cursor = r.cursor;
  }
}

// LocalWrite is one of a transaction's buffered writes in a scan's range.
export interface LocalWrite {
  entry: KvEntry;
  del: boolean;
}

// inRange is whether key falls in o's range or prefix. An empty field is
// none, as on the wire, where proto3 cannot tell it from an unset one: the
// instance scans the same range.
export function inRange(key: Uint8Array, o: KvScanOptions): boolean {
  const prefix = bytesOf(o.prefix ?? "");
  if (prefix.length > 0) return Buffer.from(key).subarray(0, prefix.length).equals(prefix);
  const from = bytesOf(o.from ?? "");
  const to = bytesOf(o.to ?? "");
  return (from.length === 0 || Buffer.compare(key, from) >= 0) && (to.length === 0 || Buffer.compare(key, to) < 0);
}

// mergeScan yields the snapshot's keys (remote, paged) and a transaction's
// buffered writes (local, sorted in the scan's order) in the scan's order,
// at most limit (0: all); a buffered write replaces or removes the
// snapshot's key of the same name.
export async function* mergeScan(local: LocalWrite[], remote: AsyncIterable<KvEntry> | undefined, reverse: boolean, limit: number): AsyncGenerator<KvEntry> {
  const order = (a: Uint8Array, b: Uint8Array) => Buffer.compare(a, b) * (reverse ? -1 : 1);
  const r = remote?.[Symbol.asyncIterator]();
  let held: KvEntry | undefined;
  for (let n = 0; limit === 0 || n < limit; ) {
    if (!held && r) {
      const x = await r.next();
      if (!x.done) held = x.value;
    }
    const w = local[0];
    if (!w && !held) return;
    if (w && (!held || order(w.entry.key, held.key) <= 0)) {
      local.shift();
      if (held && order(w.entry.key, held.key) === 0) held = undefined; // the buffered write replaces or removes it
      if (w.del) continue;
      n++;
      yield w.entry;
      continue;
    }
    n++;
    yield held!;
    held = undefined;
  }
}
