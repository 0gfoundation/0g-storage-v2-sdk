import { UsageError } from "../errors.js";
import { accountBytes } from "./keys.js";
import {
  KV_BLIND,
  KV_HEADER_SIZE,
  KV_MAGIC,
  KV_MAX_ENTRIES,
  KV_MAX_KEY_SIZE,
  KV_MAX_NAME_SIZE,
  KV_MAX_RECORD,
  KV_OP,
  KV_RIGHTS,
  KV_VERSION,
  KV_WRITE,
} from "./limits.js";

// The KV record format K1, as Go's kvrecord encodes it: a 76-byte header
// (magic, version, flags, nonce, stream, snapshot, entry counts), the reads,
// writes and ops, then the puts' values in write order, all big-endian with
// no padding. kvrecord.json holds Go, Rust and TS to the same bytes. The
// client only writes records, so there is no parser.

// KvWrite is a put of value at key, or a delete of key.
export type KvWrite = { kind: "put"; key: Uint8Array; value: Uint8Array } | { kind: "delete"; key: Uint8Array };

// KvOp is one op: CREATE names the stream, GRANT and REVOKE an account (its
// UUID text) and the rights (a KV_RIGHTS bit set), SET_PUBLIC the stream's
// public flag; DROP carries nothing.
export type KvOp =
  | { op: "create"; name: Uint8Array }
  | { op: "grant" | "revoke"; account: string; rights: number }
  | { op: "setPublic"; public: boolean }
  | { op: "drop" };

// KvRecord is one KV transaction on one stream: a 16-byte nonce, the 32-byte
// stream id, the snapshot its reads were taken at (KV_BLIND for none), the
// keys it read, its writes and its ops.
export interface KvRecord {
  nonce: Uint8Array;
  stream: Uint8Array;
  snapshot: bigint;
  reads: Uint8Array[];
  writes: KvWrite[];
  ops: KvOp[];
}

// valueOf is a write's value bytes: a delete's are none.
const valueOf = (w: KvWrite): Uint8Array => (w.kind === "put" ? w.value : new Uint8Array(0));

// size is r's encoded length.
function size(r: KvRecord): number {
  let n = KV_HEADER_SIZE;
  for (const k of r.reads) n += 2 + k.length;
  for (const w of r.writes) n += 1 + 2 + w.key.length + 4 + valueOf(w).length;
  for (const o of r.ops) {
    n++;
    if (o.op === "create") n += 2 + o.name.length;
    else if (o.op === "grant" || o.op === "revoke") n += 16 + 1;
    else if (o.op === "setPublic") n++;
  }
  return n;
}

// ALL_RIGHTS is every right a grant or a revoke may name.
const ALL_RIGHTS = KV_RIGHTS.read | KV_RIGHTS.write | KV_RIGHTS.admin;

// checkKey refuses a key outside 1 to KV_MAX_KEY_SIZE bytes.
function checkKey(k: Uint8Array): void {
  if (k.length < 1 || k.length > KV_MAX_KEY_SIZE) throw new UsageError(`a KV key is 1 to ${KV_MAX_KEY_SIZE} bytes, not ${k.length}`);
}

// check refuses, before anything is sent, every record K1 refuses: as Go's
// kvrecord.Encode, then the header fields a Go array type would hold.
function check(r: KvRecord): void {
  if (r.nonce.length !== 16) throw new UsageError(`a KV record's nonce is 16 bytes, not ${r.nonce.length}`);
  if (r.stream.length !== 32) throw new UsageError(`a KV record's stream id is 32 bytes, not ${r.stream.length}`);
  if (r.snapshot < 0n || r.snapshot > KV_BLIND) throw new UsageError(`a KV record's snapshot is 0 to 2^64-1, not ${r.snapshot}`);
  const n = size(r);
  if (n > KV_MAX_RECORD) throw new UsageError(`a KV record is at most ${KV_MAX_RECORD} bytes, not ${n}`);
  const entries = r.reads.length + r.writes.length + r.ops.length;
  if (entries > KV_MAX_ENTRIES) throw new UsageError(`a KV record holds at most ${KV_MAX_ENTRIES} entries, not ${entries}`);
  if (r.writes.length + r.ops.length === 0) throw new UsageError("a KV record with no write and no op changes nothing");
  const once = (keys: Uint8Array[], what: string): void => {
    const seen = new Set<string>();
    for (const k of keys) {
      checkKey(k);
      const h = Buffer.from(k).toString("hex");
      if (seen.has(h)) throw new UsageError(`a KV record lists the ${what} key 0x${h} twice`);
      seen.add(h);
    }
  };
  once(r.reads, "read");
  once(r.writes.map((w) => w.key), "written");
  for (const o of r.ops) {
    if ((o.op === "create" || o.op === "drop") && entries !== 1) throw new UsageError(`a KV record's ${o.op} stands alone, with no other entry`);
    if (o.op === "create" && (o.name.length < 1 || o.name.length > KV_MAX_NAME_SIZE))
      throw new UsageError(`a KV stream name is 1 to ${KV_MAX_NAME_SIZE} bytes, not ${o.name.length}`);
    if (o.op === "grant" || o.op === "revoke") {
      accountBytes(o.account);
      if (!Number.isInteger(o.rights) || o.rights === 0 || (o.rights & ~ALL_RIGHTS) !== 0)
        throw new UsageError(`a KV ${o.op}'s rights are a non-empty set of KV_RIGHTS, not ${o.rights}`);
    }
  }
}

// encodeRecord is r's K1 bytes. A record K1 refuses (a key, a name or rights
// out of bounds, too many entries or bytes, a CREATE or a DROP beside
// another entry, a key listed twice, no write and no op) is a UsageError
// naming the bound.
export function encodeRecord(r: KvRecord): Uint8Array {
  check(r);
  const out = new Uint8Array(size(r));
  const view = new DataView(out.buffer);
  let at = 0;
  const put = (b: Uint8Array): void => {
    out.set(b, at);
    at += b.length;
  };
  const u8 = (v: number): void => view.setUint8(at++, v);
  const u16 = (v: number): void => {
    view.setUint16(at, v);
    at += 2;
  };
  const u32 = (v: number): void => {
    view.setUint32(at, v);
    at += 4;
  };

  put(new TextEncoder().encode(KV_MAGIC));
  u16(KV_VERSION);
  u16(0);
  put(r.nonce);
  put(r.stream);
  view.setBigUint64(at, r.snapshot);
  at += 8;
  u32(r.reads.length);
  u32(r.writes.length);
  u32(r.ops.length);
  for (const k of r.reads) {
    u16(k.length);
    put(k);
  }
  for (const w of r.writes) {
    u8(KV_WRITE[w.kind]);
    u16(w.key.length);
    put(w.key);
    u32(valueOf(w).length);
  }
  for (const o of r.ops) {
    u8(KV_OP[o.op]);
    if (o.op === "create") {
      u16(o.name.length);
      put(o.name);
    } else if (o.op === "grant" || o.op === "revoke") {
      put(accountBytes(o.account));
      u8(o.rights);
    } else if (o.op === "setPublic") u8(o.public ? 1 : 0);
  }
  for (const w of r.writes) put(valueOf(w));
  return out;
}
