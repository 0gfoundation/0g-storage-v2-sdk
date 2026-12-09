import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { dataHashOf, leaf, root } from "../src/datahash.js";
import { IntegrityError, NotAnObjectError, UsageError } from "../src/errors.js";
import {
  MAX_LIST_SIZE, MAX_PIECES, MAX_PIECE_SIZE, checkListSize, checkPiece, contentId, decodeList, encodeList, hashObject, pieceSize, pieceSource, spans, trailer,
} from "../src/object.js";
import { openSource, type Source } from "../src/source.js";
import { hex, unhex, vector } from "./support/vectors.js";

interface ObjectPiece { raw: string; stored: string; trailer: string }
interface ObjectCase {
  name: string; chunk_size: number; piece_size: number; size: number; content_id: string; pieces: ObjectPiece[]; list: string; id: string;
}
interface PieceSizeCase { chunk_size: number; max_file_size: number; piece_size: number }
interface MalformedList { name: string; list?: string; size?: number; refusal: string }
const { objects, piece_sizes, malformed } = vector<{ objects: ObjectCase[]; piece_sizes: PieceSizeCase[]; malformed: MalformedList[] }>(
  "testdata/conformance/object.json",
);

// content is the object every vector hashes: byte i is i mod 251.
const content = (size: number): Uint8Array => Uint8Array.from({ length: size }, (_, i) => i % 251);

// refusal is the message of the NotAnObjectError f throws.
function refusal(f: () => unknown): string {
  try {
    f();
  } catch (e) {
    if (e instanceof NotAnObjectError) return e.message;
    throw e;
  }
  return "accepted";
}

describe("the piece size, against Go's vectors", () => {
  it.each(piece_sizes.map((v) => [`${v.chunk_size}-byte chunks, files to ${v.max_file_size} bytes`, v] as const))("%s", (_name, v) => {
    const p = () => pieceSize(BigInt(v.chunk_size), BigInt(v.max_file_size));
    if (v.piece_size === 0) expect(p).toThrow(UsageError);
    else expect(p()).toBe(BigInt(v.piece_size));
  });
});

describe("content ids and trailers, against Go's vectors", () => {
  it.each(objects.map((v) => [v.name, v] as const))("%s", (_name, v) => {
    const id = contentId(BigInt(v.chunk_size), BigInt(v.size), BigInt(v.piece_size), v.pieces.map((p) => unhex(p.raw)));
    expect(hex(id)).toBe(v.content_id);
    expect(v.pieces.map((_p, i) => hex(trailer(id, i, v.pieces.length)))).toEqual(v.pieces.map((p) => p.trailer));
  });
});

describe("piece lists, against Go's vectors", () => {
  it.each(objects.map((v) => [v.name, v] as const))("%s reads back as Go wrote it", (_name, v) => {
    const l = decodeList(unhex(v.list));
    expect([l.size, l.pieceSize, hex(l.contentId)]).toEqual([BigInt(v.size), BigInt(v.piece_size), v.content_id]);
    expect(l.pieces.map(hex)).toEqual(v.pieces.map((p) => p.stored));
    expect(hex(encodeList(l))).toBe(v.list);
  });
  it.each(malformed.map((v) => [v.name, v] as const))("refuses %s, for Go's reason", (_name, v) => {
    const b = v.size !== undefined ? new Uint8Array(v.size) : unhex(v.list ?? "");
    expect(refusal(() => decodeList(b))).toBe(`not an object: ${v.refusal}`);
  });
  // Both caps take their bound, and every list cut at the default piece size
  // sits on the 4 GiB one, while the vectors' lists are far below both.
  it("reads back the largest list, 10,000 pieces of 4 GiB", () => {
    const l = {
      size: BigInt(MAX_PIECES) * MAX_PIECE_SIZE,
      pieceSize: MAX_PIECE_SIZE,
      contentId: new Uint8Array(32).fill(0xc0),
      pieces: Array.from({ length: MAX_PIECES }, (_, i) => leaf(Uint8Array.of(i, i >> 8))),
    };
    const b = encodeList(l);
    expect(b.length).toBe(MAX_LIST_SIZE);
    const got = decodeList(b);
    expect([got.size, got.pieceSize, hex(got.contentId)]).toEqual([l.size, l.pieceSize, hex(l.contentId)]);
    expect(got.pieces.map(hex)).toEqual(l.pieces.map(hex));
  });
  it("refuses a file too large to be a list before reading it", () => {
    expect(() => checkListSize(BigInt(MAX_LIST_SIZE))).not.toThrow();
    expect(refusal(() => checkListSize(BigInt(MAX_LIST_SIZE + 1)))).toMatch(/^not an object: a 320061-byte file/);
  });
});

describe("hashObject, against Go's vectors", () => {
  it.each(objects.map((v) => [v.name, v] as const))("%s", async (_name, v) => {
    const h = await hashObject(await openSource(content(v.size)), BigInt(v.chunk_size), BigInt(v.piece_size));
    expect(hex(h.list.contentId)).toBe(v.content_id);
    expect(h.raw.map(hex)).toEqual(v.pieces.map((p) => p.raw));
    expect(h.list.pieces.map(hex)).toEqual(v.pieces.map((p) => p.stored));
    expect(hex(encodeList(h.list))).toBe(v.list);
    expect(hex(h.id)).toBe(v.id);
  });

  it("hashes a file as it hashes the same bytes in memory", async () => {
    const dir = await mkdtemp(join(tmpdir(), "0g-object-"));
    try {
      for (const v of objects) {
        await writeFile(join(dir, v.name), content(v.size));
        const file = await openSource(join(dir, v.name));
        try {
          const [cs, p] = [BigInt(v.chunk_size), BigInt(v.piece_size)];
          expect(await hashObject(file, cs, p)).toEqual(await hashObject(await openSource(content(v.size)), cs, p));
        } finally {
          await file.close();
        }
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  it("refuses what the format cannot cut before reading a byte", async () => {
    const unread: Source = { size: 100n, read: () => Promise.reject(new Error("read")), grewPastSize: async () => false, close: async () => {} };
    for (const [cs, p] of [[0n, 64n], [16n, 72n], [16n, 48n], [16n, 32n], [1n << 20n, 8n << 30n]] as const) {
      await expect(hashObject(unread, cs, p), `chunks of ${cs}, pieces of ${p}`).rejects.toThrow(UsageError);
    }
    await expect(hashObject({ ...unread, size: 10_001n * 64n }, 16n, 64n)).rejects.toThrow(UsageError);
  });

  it("cuts an object into as many as 10,000 pieces", async () => {
    const h = await hashObject(await openSource(content(MAX_PIECES * 64)), 64n, 64n);
    expect(h.list.pieces).toHaveLength(MAX_PIECES);
  });

  it("reads nothing when the signal is already aborted", async () => {
    const ac = new AbortController();
    ac.abort(new Error("stopped"));
    const unread: Source = { size: 150n, read: () => Promise.reject(new Error("read")), grewPastSize: async () => false, close: async () => {} };
    await expect(hashObject(unread, 16n, 64n, ac.signal)).rejects.toThrow("stopped");
  });

  // An object may be terabytes: an aborted pass stops at the next chunk
  // rather than hashing the rest.
  it("stops part way through when the signal fires", async () => {
    const ac = new AbortController();
    const src = await openSource(content(150));
    let reads = 0;
    const aborting: Source = { ...src, read: (offset, length) => { if (++reads === 3) ac.abort(new Error("stopped")); return src.read(offset, length); } };
    await expect(hashObject(aborting, 16n, 64n, ac.signal)).rejects.toThrow("stopped");
    expect(reads).toBe(3);
  });
});

// An object of 150 bytes in pieces of 64 at 16-byte chunks: pieces [0, 64),
// [64, 128) and [128, 150).
const data = content(150);
const hashed = async () => (await hashObject(await openSource(data), 16n, 64n)).list;

describe("pieceSource", () => {
  it("reads a piece as its range and its trailer, hashing to the list's data hash for it", async () => {
    const l = await hashed();
    for (const [i, [from, to]] of [[0, 64], [64, 128], [128, 150]].entries()) {
      const p = pieceSource(await openSource(data), l, i);
      const want = new Uint8Array([...data.subarray(from, to), ...trailer(l.contentId, i, 3)]);
      expect(p.size).toBe(BigInt(want.length));
      const got = await p.read(0n, want.length);
      expect(got).toEqual(want);
      const chunks = Array.from({ length: Math.ceil(got.length / 16) }, (_, k) => leaf(got.subarray(k * 16, k * 16 + 16)));
      expect(hex(dataHashOf(16n, p.size, root(chunks)))).toBe(hex(l.pieces[i]!));
    }
  });

  it("reads across the end of the range into the trailer, and no further", async () => {
    const l = await hashed();
    const p = pieceSource(await openSource(data), l, 2);
    expect(await p.read(18n, 10)).toEqual(new Uint8Array([...data.subarray(146), ...trailer(l.contentId, 2, 3).subarray(0, 6)]));
    await expect(p.read(62n, 10)).rejects.toThrow(RangeError);
    expect(await p.grewPastSize()).toBe(false);
  });

  // The byte before a piece is the previous piece's, which this one never
  // reads.
  it("refuses a read from before the piece's first byte", async () => {
    const l = await hashed();
    await expect(pieceSource(await openSource(data), l, 2).read(-1n, 1)).rejects.toThrow(RangeError);
  });

  // An object shorter than its list says fails the read, rather than sending
  // zeros for the bytes it lacks, as in Go's TestPieceOfAShortObjectFails.
  it("fails the read of an object shorter than its list says", async () => {
    const l = await hashed();
    const p = pieceSource(await openSource(data.subarray(0, 140)), l, 2);
    await expect(p.read(0n, 70)).rejects.toThrow(IntegrityError);
  });
});

describe("spans", () => {
  it.each([
    ["inside the first piece", 2n, 3n, [[0, 2n, 3n]]],
    ["the whole middle piece", 64n, 64n, [[1, 0n, 64n]]],
    ["across a piece edge", 60n, 10n, [[0, 60n, 4n], [1, 0n, 6n]]],
    ["across every piece", 10n, 130n, [[0, 10n, 54n], [1, 0n, 64n], [2, 0n, 12n]]],
    ["inside the last piece", 130n, 15n, [[2, 2n, 15n]]],
    ["the last byte", 149n, 1n, [[2, 21n, 1n]]],
    ["the whole object", 0n, 150n, [[0, 0n, 64n], [1, 0n, 64n], [2, 0n, 22n]]],
    ["nothing", 150n, 0n, []],
  ] as const)("%s", async (_name, offset, length, want) => {
    expect(spans(await hashed(), offset, length)).toEqual(want.map(([piece, o, n]) => ({ piece, offset: o, length: n })));
  });

  it("refuses a range outside the object", async () => {
    const l = await hashed();
    for (const [offset, length] of [[-1n, 1n], [0n, -1n], [150n, 1n], [100n, 51n]] as const) expect(() => spans(l, offset, length)).toThrow(UsageError);
  });
});

describe("checkPiece", () => {
  it("takes a piece's file only at its range plus the trailer", async () => {
    const l = await hashed();
    for (const [i, size] of [[0, 112n], [1, 112n], [2, 70n]] as const) expect(() => checkPiece(l, i, size)).not.toThrow();
    for (const [i, size] of [[0, 111n], [0, 113n], [2, 69n], [2, 112n]] as const) expect(() => checkPiece(l, i, size)).toThrow(IntegrityError);
  });
});
