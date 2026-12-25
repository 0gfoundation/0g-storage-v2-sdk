import { describe, expect, it } from "vitest";
import { UsageError } from "../src/errors.js";
import { KV_BLIND, KV_MAX_ENTRIES, KV_MAX_KEY_SIZE, KV_MAX_NAME_SIZE, KV_MAX_RECORD, KV_OP } from "../src/kv/limits.js";
import { encodeRecord, type KvOp, type KvRecord, type KvWrite } from "../src/kv/record.js";
import { hex, unhex, vector } from "./support/vectors.js";

interface RecordVector {
  name: string;
  record: {
    nonce: string;
    stream: string;
    snapshot: string;
    reads: string[];
    writes: { delete: boolean; key: string; value: string }[];
    ops: { code: number; name?: string; account?: string; rights?: number; public?: boolean }[];
  };
  hex: string;
}

const vectors = vector<{ encodings: RecordVector[] }>("testdata/conformance/kvrecord.json").encodings;

const bytes = (s: string): Uint8Array => unhex(s.slice(2));

// op maps a vector's op onto a KvOp by its code.
function op(o: RecordVector["record"]["ops"][number]): KvOp {
  switch (o.code) {
    case KV_OP.create:
      return { op: "create", name: bytes(o.name!) };
    case KV_OP.grant:
      return { op: "grant", account: o.account!, rights: o.rights! };
    case KV_OP.revoke:
      return { op: "revoke", account: o.account!, rights: o.rights! };
    case KV_OP.setPublic:
      return { op: "setPublic", public: o.public! };
    case KV_OP.drop:
      return { op: "drop" };
  }
  throw new Error(`unknown op code ${o.code}`);
}

// fields maps a vector's structured record one to one onto a KvRecord.
function fields(v: RecordVector): KvRecord {
  const r = v.record;
  return {
    nonce: bytes(r.nonce),
    stream: bytes(r.stream),
    snapshot: BigInt(r.snapshot),
    reads: r.reads.map(bytes),
    writes: r.writes.map((w): KvWrite => (w.delete ? { kind: "delete", key: bytes(w.key) } : { kind: "put", key: bytes(w.key), value: bytes(w.value) })),
    ops: r.ops.map(op),
  };
}

describe("the K1 encoder, against kvrecord.json", () => {
  // TS-04: encodeRecord of every valid vector's fields equals its hex, byte
  // for byte.
  it.each(vectors.map((v) => [v.name, v] as const))("%s", (_n, v) => {
    expect("0x" + hex(encodeRecord(fields(v)))).toBe(v.hex);
  });
});

// base is a valid record of one put: each refusal case changes one thing.
const base = (): KvRecord => ({
  nonce: new Uint8Array(16).fill(1),
  stream: new Uint8Array(32).fill(2),
  snapshot: 5n,
  reads: [],
  writes: [{ kind: "put", key: unhex("6b"), value: unhex("76") }],
  ops: [],
});

const OWNER = "01938a8e-0000-7000-8000-00000000000a";
const key = (n: number): Uint8Array => new Uint8Array(n).fill(0x6b);
// distinct is n distinct 3-byte keys.
const distinct = (n: number): Uint8Array[] => Array.from({ length: n }, (_, i) => new Uint8Array([i >> 16, (i >> 8) & 0xff, i & 0xff]));

describe("the K1 encoder's limits", () => {
  // TS-05: each case throws UsageError naming the limit it breaks.
  it.each([
    ["a read key of 0 bytes", { reads: [key(0)] }, /key/],
    ["a read key of 1025 bytes", { reads: [key(KV_MAX_KEY_SIZE + 1)] }, /key/],
    ["a write key of 0 bytes", { writes: [{ kind: "delete", key: key(0) }] }, /key/],
    ["a write key of 1025 bytes", { writes: [{ kind: "put", key: key(KV_MAX_KEY_SIZE + 1), value: key(1) }] }, /key/],
    ["a name of 0 bytes", { writes: [], ops: [{ op: "create", name: key(0) }] }, /name/],
    ["a name of 257 bytes", { writes: [], ops: [{ op: "create", name: key(KV_MAX_NAME_SIZE + 1) }] }, /name/],
    ["rights 0", { ops: [{ op: "grant", account: OWNER, rights: 0 }] }, /rights/],
    ["rights 8", { ops: [{ op: "revoke", account: OWNER, rights: 8 }] }, /rights/],
    ["65,537 entries", { writes: distinct(KV_MAX_ENTRIES + 1).map((k) => ({ kind: "delete", key: k })) }, /entries/],
    ["over 64 MiB", { writes: [{ kind: "put", key: key(1), value: new Uint8Array(KV_MAX_RECORD) }] }, /bytes/],
    ["a CREATE with a write", { ops: [{ op: "create", name: key(1) }] }, /alone/],
    ["a DROP with a write", { ops: [{ op: "drop" }] }, /alone/],
    ["a read key listed twice", { reads: [key(1), key(1)] }, /twice/],
    ["a write key listed twice", { writes: [{ kind: "delete", key: key(1) }, { kind: "delete", key: key(1) }] }, /twice/],
    ["no write and no op", { reads: [key(1)], writes: [] }, /no write and no op/],
    ["an account that is not a UUID", { ops: [{ op: "grant", account: "alice", rights: 1 }] }, /account/],
    ["a nonce of 15 bytes", { nonce: new Uint8Array(15) }, /nonce/],
    ["a stream of 31 bytes", { stream: new Uint8Array(31) }, /stream/],
    ["a snapshot below 0", { snapshot: -1n }, /snapshot/],
    ["a snapshot over KV_BLIND", { snapshot: KV_BLIND + 1n }, /snapshot/],
  ] as [string, Partial<KvRecord>, RegExp][])("refuses %s", (_n, change, names) => {
    const encode = () => encodeRecord({ ...base(), ...change });
    expect(encode).toThrow(UsageError);
    expect(encode).toThrow(names);
  });

  // TS-05's bounds are inclusive: the largest key, name, rights and entry
  // count encode.
  it.each([
    ["a key of 1024 bytes", { reads: [key(KV_MAX_KEY_SIZE)] }],
    ["a name of 256 bytes", { writes: [], ops: [{ op: "create", name: key(KV_MAX_NAME_SIZE) }] }],
    ["rights 7", { ops: [{ op: "grant", account: OWNER, rights: 7 }] }],
    ["65,536 entries", { writes: distinct(KV_MAX_ENTRIES).map((k) => ({ kind: "delete", key: k })) }],
    ["a key both read and written", { reads: [unhex("6b")] }],
  ] as [string, Partial<KvRecord>][])("encodes %s", (_n, change) => {
    expect(() => encodeRecord({ ...base(), ...change })).not.toThrow();
  });
});
