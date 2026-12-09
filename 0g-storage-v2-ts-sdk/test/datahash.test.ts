import { describe, expect, it } from "vitest";
import { Leaves, dataHashOf, fromHex, leaf, numChunks, pack, root, toHex, unpack, verify } from "../src/datahash.js";
import { IntegrityError, UsageError } from "../src/errors.js";
import { hex, vector } from "./support/vectors.js";

interface HashVector { chunk_size: number; file_size: number; leaves: string[]; data_hash: string }
const vectors = vector<HashVector[]>("datahash/testdata/vectors.json");

// The file every vector hashes: byte i is i mod 251 (datahash_test.go).
function content(size: number): Uint8Array {
  return Uint8Array.from({ length: size }, (_, i) => i % 251);
}

describe("the data hash, against Go's vectors", () => {
  it.each(vectors.map((v) => [`${v.file_size} bytes at ${v.chunk_size}`, v] as const))("%s", (_name, v) => {
    const data = content(v.file_size);
    const leaves: Uint8Array[] = [];
    for (let off = 0; off < v.file_size; off += v.chunk_size) leaves.push(leaf(data.subarray(off, off + v.chunk_size)));
    expect(leaves.map(hex)).toEqual(v.leaves);
    const dh = dataHashOf(BigInt(v.chunk_size), BigInt(v.file_size), root(leaves));
    expect(hex(dh)).toBe(v.data_hash);
    expect(verify(dh, BigInt(v.chunk_size), BigInt(v.file_size), pack(leaves)).map(hex)).toEqual(v.leaves);
  });
});

describe("verify", () => {
  const leaves = [leaf(new Uint8Array([1])), leaf(new Uint8Array([2])), leaf(new Uint8Array([3]))];
  const dh = dataHashOf(1n, 3n, root(leaves));
  it("refuses a list one leaf short", () => {
    expect(() => verify(dh, 1n, 3n, pack(leaves.slice(0, 2)))).toThrow(IntegrityError);
  });
  it("refuses leaves that produce another hash", () => {
    expect(() => verify(dh, 1n, 3n, pack([leaves[0]!, leaves[2]!, leaves[1]!]))).toThrow(IntegrityError);
  });
  it("refuses a list of a ragged length", () => {
    expect(() => unpack(new Uint8Array(33))).toThrow(IntegrityError);
  });
  it("counts chunks as Go does", () => {
    expect([numChunks(0n, 4n), numChunks(1n, 4n), numChunks(4n, 4n), numChunks(5n, 4n)]).toEqual([0, 1, 1, 2]);
  });
});

describe("hex", () => {
  it("round-trips, with or without 0x", () => {
    const h = "ab".repeat(32);
    expect(toHex(fromHex(h))).toBe(h);
    expect(toHex(fromHex("0x" + h))).toBe(h);
  });
  it("refuses anything but 64 hex digits", () => {
    expect(() => fromHex("ab")).toThrow(UsageError);
    expect(() => fromHex("zz".repeat(32))).toThrow(UsageError);
  });
});

describe("Leaves", () => {
  it("hashes bytes given in pieces of any size as the file's own leaves do", () => {
    const data = Uint8Array.from({ length: 1000 }, (_, i) => (i * 31) % 251);
    const want = (size: number) => {
      const leaves = [];
      for (let i = 0; i < size; i += 64) leaves.push(leaf(data.subarray(i, Math.min(size, i + 64))));
      return toHex(dataHashOf(64n, BigInt(size), root(leaves)));
    };
    for (const [size, cut] of [[1000, 1], [1000, 7], [1000, 64], [1000, 1000], [640, 64], [0, 1]] as const) {
      const l = new Leaves(64n);
      for (let i = 0; i < size; i += cut) l.add(data.subarray(i, Math.min(size, i + cut)));
      expect([toHex(l.sum(BigInt(size))), l.done()]).toEqual([want(size), Math.floor(size / 64)]);
    }
  });
});
