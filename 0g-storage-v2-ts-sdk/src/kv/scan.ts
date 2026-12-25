import { StorageError, UsageError } from "../errors.js";
import type { ScanReply } from "../gen/kvinstance/v1/instance_pb.js";
import type { KvCallOptions, KvValue } from "./client.js";
import { bytesOf, type Bytes } from "./keys.js";
import { KV_MAX_SCAN_LIMIT } from "./limits.js";

// KvScanOptions pick a scan's range ([from, to), or the keys with prefix),
// order, size (limit entries in all; 0 or absent: no limit) and position
// (at; 0 or absent: the stream's applied position, read from the first
// page).
export interface KvScanOptions extends KvCallOptions {
  from?: Bytes;
  to?: Bytes;
  prefix?: Bytes;
  limit?: number;
  reverse?: boolean;
  at?: bigint;
}

// KvEntry is a key's value at the scan's position; version is the position
// of the record that wrote it.
export interface KvEntry {
  key: Uint8Array;
  value: Uint8Array;
  version: bigint;
}

// ScanPage is one page's ask: the range, at most limit entries, from cursor
// (empty: the start), at `at`.
export interface ScanPage {
  from: Uint8Array;
  to: Uint8Array;
  prefix: Uint8Array;
  limit: number;
  reverse: boolean;
  at: bigint;
  cursor: Uint8Array;
}

// KvIterator walks a scan page by page, once. Every page after the first,
// and every value a page leaves out, is asked at the first page's applied
// position, so the scan reads one state. Nothing is asked until the first
// entry is.
export class KvIterator implements AsyncIterable<KvEntry> {
  #at: bigint | undefined;
  private readonly entries: AsyncGenerator<KvEntry>;

  // page asks the node one page; get reads a value a page left out.
  constructor(o: KvScanOptions, page: (p: ScanPage) => Promise<ScanReply>, get: (key: Uint8Array, at: bigint) => Promise<KvValue>) {
    const limit = o.limit ?? 0;
    if (!(Number.isSafeInteger(limit) && limit >= 0)) throw new UsageError(`a scan's limit is a whole number, 0 or more (0: no limit), got ${limit}`);
    this.entries = this.walk(o, limit, page, get);
  }

  // at is the position every page was read at: the `at` given, or the
  // first page's applied; known once the first page arrived. A later page's
  // applied may be higher, but the scan did not read there.
  get at(): bigint | undefined {
    return this.#at;
  }

  [Symbol.asyncIterator](): AsyncIterator<KvEntry> {
    return this.entries;
  }

  // walk yields the entries, each page asking min(what limit leaves,
  // KV_MAX_SCAN_LIMIT) from the last page's cursor.
  private async *walk(o: KvScanOptions, limit: number, page: (p: ScanPage) => Promise<ScanReply>, get: (key: Uint8Array, at: bigint) => Promise<KvValue>): AsyncGenerator<KvEntry> {
    const range = { from: bytesOf(o.from ?? ""), to: bytesOf(o.to ?? ""), prefix: bytesOf(o.prefix ?? ""), reverse: o.reverse ?? false };
    let at = o.at ?? 0n;
    let cursor: Uint8Array = new Uint8Array();
    for (let n = 0, first = true; ; first = false) {
      const ask = limit > 0 ? Math.min(limit - n, KV_MAX_SCAN_LIMIT) : KV_MAX_SCAN_LIMIT;
      const r = await page({ ...range, limit: ask, at, cursor });
      if (first && at === 0n) at = r.applied;
      this.#at = at;
      for (const e of r.entries) {
        if (limit > 0 && n === limit) return;
        n++;
        yield { key: e.key, value: e.valueOmitted ? await omitted(get, e.key, at) : e.value, version: e.version };
      }
      if (r.cursor.length === 0 || (limit > 0 && n === limit)) return;
      cursor = r.cursor;
    }
  }
}

// omitted reads a value a page left out, by a get at the scan's position.
async function omitted(get: (key: Uint8Array, at: bigint) => Promise<KvValue>, key: Uint8Array, at: bigint): Promise<Uint8Array> {
  const v = await get(key, at);
  if (!v.found || !v.value) throw new StorageError(`kv: the scanned key ${Buffer.from(key).toString("hex")} is not found at ${at}`);
  return v.value;
}
