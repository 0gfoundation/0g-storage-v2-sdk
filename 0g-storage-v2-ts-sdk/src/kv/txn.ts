import { UsageError } from "../errors.js";
import type { KvClient, KvStream, KvValue } from "./client.js";
import { bytesOf, type Bytes } from "./keys.js";
import { KV_BLIND, KV_MAX_SCAN_LIMIT } from "./limits.js";
import type { KvOp, KvRecord, KvWrite } from "./record.js";
import type { KvEntry } from "./scan.js";

// randomNonce is a record's nonce: 16 bytes from a CSPRNG, so two records of
// the same body are two files.
const randomNonce = (): Uint8Array => crypto.getRandomValues(new Uint8Array(16));
let nonceOf = randomNonce;

// __setNonce makes f every record's nonce source, for tests alone; the
// function it answers restores the CSPRNG.
export function __setNonce(f: () => Uint8Array): () => void {
  nonceOf = f;
  return () => {
    nonceOf = randomNonce;
  };
}

// KvTxnScanOptions pick a transaction's scan: its range ([from, to), or the
// keys with prefix), order and size, 1 to KV_MAX_SCAN_LIMIT entries. It
// reads at the transaction's snapshot.
export interface KvTxnScanOptions {
  from?: Bytes;
  to?: Bytes;
  prefix?: Bytes;
  limit: number;
  reverse?: boolean;
}

// hex is a key's map key.
const hex = (b: Uint8Array): string => Buffer.from(b).toString("hex");

// KvTxn is one transaction on a stream, buffered into one K1 record. Its
// first node read fixes its snapshot to the position that read was taken at
// (K5), and every later read is asked at the snapshot. Reads made together
// before a snapshot is fixed each read at their own position, and the
// snapshot is the lowest: never above a read, it can only add conflicts,
// which re-run. Every key it asks the node
// for, found or not, is a read, so a check-then-insert conflicts with a
// concurrent insert. A key written twice keeps its last write. A key it
// wrote is read back from the buffer, with no node call and no read.
export class KvTxn {
  private snapshot: bigint | undefined;
  private readonly reads = new Map<string, Uint8Array>();
  private readonly writes = new Map<string, KvWrite>();
  private readonly ops: KvOp[] = [];

  // A transaction reads s through c; signal aborts its reads in flight.
  constructor(
    private readonly c: KvClient,
    private readonly s: KvStream,
    private readonly signal?: AbortSignal,
  ) {}

  // get reads key at the snapshot. A key the transaction wrote answers its
  // buffered value (found false for a delete, version and applied 0).
  async get(key: Bytes): Promise<KvValue> {
    const k = bytesOf(key);
    const w = this.writes.get(hex(k));
    if (w) return w.kind === "put" ? { found: true, version: 0n, applied: 0n, value: w.value.slice() } : { found: false, version: 0n, applied: 0n, value: undefined };
    const at = this.snapshot;
    const v = await this.c.get(this.s, k, { at: at ?? 0n, ...this.call() });
    this.pin(at, v.applied);
    this.addRead(k);
    return v;
  }

  // scan reads at most o.limit entries, 1 to KV_MAX_SCAN_LIMIT, at the
  // snapshot; a limit outside them is a UsageError. Every key it returns is
  // a read. It answers the node's state, without the transaction's writes,
  // and a key that enters its range later is not detected: K1 reads are
  // keys, not ranges.
  async scan(o: KvTxnScanOptions): Promise<KvEntry[]> {
    if (!(Number.isInteger(o.limit) && o.limit >= 1 && o.limit <= KV_MAX_SCAN_LIMIT))
      throw new UsageError(`a transaction's scan limit is 1 to ${KV_MAX_SCAN_LIMIT}, not ${o.limit}`);
    const at = this.snapshot;
    const it = this.c.scan(this.s, { ...o, at: at ?? 0n, ...this.call() });
    const es: KvEntry[] = [];
    for await (const e of it) es.push(e);
    // A walk asks one page at least, so the iterator knows its position.
    this.pin(at, it.at!);
    for (const e of es) this.addRead(e.key);
    return es;
  }

  // put writes value at key when the transaction commits.
  put(key: Bytes, value: Bytes): void {
    const k = bytesOf(key).slice();
    this.writes.set(hex(k), { kind: "put", key: k, value: bytesOf(value).slice() });
  }

  // delete deletes key when the transaction commits.
  delete(key: Bytes): void {
    const k = bytesOf(key).slice();
    this.writes.set(hex(k), { kind: "delete", key: k });
  }

  // grant ors rights (KV_RIGHTS bits) into account's (UUID text) grant when
  // the transaction commits.
  grant(account: string, rights: number): void {
    this.ops.push({ op: "grant", account, rights });
  }

  // revoke clears rights from account's grant when the transaction commits.
  revoke(account: string, rights: number): void {
    this.ops.push({ op: "revoke", account, rights });
  }

  // record is the transaction's K1 record with a new nonce, blind when no
  // node read fixed a snapshot; undefined when it writes nothing and grants
  // nothing, since K1 has no record for that. The limits are
  // encodeRecord's to refuse.
  record(): KvRecord | undefined {
    if (this.writes.size + this.ops.length === 0) return undefined;
    return { ...blind(this.s, [...this.writes.values()], [...this.ops]), snapshot: this.snapshot ?? KV_BLIND, reads: [...this.reads.values()] };
  }

  // pin takes in a node read sent at sentAt (undefined: before a snapshot
  // was fixed) and taken at readAt: the snapshot is the lowest readAt of the
  // reads sent before it was fixed.
  private pin(sentAt: bigint | undefined, readAt: bigint): void {
    if (sentAt === undefined && (this.snapshot === undefined || readAt < this.snapshot)) this.snapshot = readAt;
  }

  private addRead(key: Uint8Array): void {
    const h = hex(key);
    if (!this.reads.has(h)) this.reads.set(h, key.slice());
  }

  private call(): { signal?: AbortSignal } {
    return this.signal ? { signal: this.signal } : {};
  }
}

// newTxn is an empty transaction on s, reading through c; signal aborts its
// reads in flight.
export function newTxn(c: KvClient, s: KvStream, signal?: AbortSignal): KvTxn {
  return new KvTxn(c, s, signal);
}

// newNonce is a new record's nonce.
export const newNonce = (): Uint8Array => nonceOf();

// blind is a record on s that reads nothing, with a new nonce.
export function blind(s: KvStream, writes: KvWrite[], ops: KvOp[]): KvRecord {
  return { nonce: newNonce(), stream: s.id, snapshot: KV_BLIND, reads: [], writes, ops };
}
