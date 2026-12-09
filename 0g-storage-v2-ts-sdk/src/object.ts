import { sha256 } from "@noble/hashes/sha2.js";
import { HASH_SIZE, dataHashOf, equal, leaf, numChunks, root } from "./datahash.js";
import { IntegrityError, NotAnObjectError, UsageError } from "./errors.js";
import type { Source } from "./source.js";

// The format of objects bigger than one file, as the Go client's object
// package defines it (relayer-design.md §7.4). An object is stored as
// ordinary files, its pieces, plus one more ordinary file, its piece list,
// which names them; the list's data hash is the object id.
//
//   piece i    = object[i·P, min((i+1)·P, size)) ‖ trailer i
//   trailer i  = "0GPIECE1" ‖ content id ‖ u32be(i) ‖ u32be(n)
//   content id = SHA-256("0G-OBJECT-CONTENT" ‖ u64be(chunk_size) ‖ u64be(size) ‖ u64be(P) ‖ raw data hashes)
//   list       = "0GOBJ001" ‖ u64be(size) ‖ u64be(P) ‖ u32be(n) ‖ content id ‖ n × stored data hash
//
// A raw data hash is the data hash of a piece's bytes without its trailer.

export const LIST_MAGIC = "0GOBJ001";
export const TRAILER_MAGIC = "0GPIECE1";
export const CONTENT_DOMAIN = "0G-OBJECT-CONTENT";
// The trailer: its magic, the content id, the piece's index and the count.
export const TRAILER_SIZE = 48;
// The list before its pieces' data hashes: its magic, the object's size, P,
// the piece count and the content id.
export const HEADER_SIZE = 60;
// The most pieces an object has, and the largest: 40 TiB in all.
export const MAX_PIECES = 10_000;
export const MAX_PIECE_SIZE = 4n << 30n;
export const MAX_LIST_SIZE = HEADER_SIZE + MAX_PIECES * HASH_SIZE;

const ascii = (s: string): Uint8Array => new TextEncoder().encode(s);

function u64be(x: bigint): Uint8Array {
  const b = new Uint8Array(8);
  new DataView(b.buffer).setBigUint64(0, x);
  return b;
}

// pieceSize is the piece size P an object of chunkSize-byte chunks is cut at
// when no smaller one is asked for: the largest chunkSize × 2^k that is at
// most MAX_PIECE_SIZE and leaves room for the trailer under maxFileSize, the
// layout's largest file. P also spans at least the trailer's chunks, which
// holds for any chunk size of 48 bytes or more. It throws a UsageError when
// none fits.
export function pieceSize(chunkSize: bigint, maxFileSize: bigint): bigint {
  if (chunkSize <= 0n) throw new UsageError(`chunk size must be positive, got ${chunkSize}`);
  const t = BigInt(TRAILER_SIZE);
  let p = chunkSize;
  while (p * 2n <= MAX_PIECE_SIZE && p * 2n + t <= maxFileSize) p *= 2n;
  if (p + t > maxFileSize || pieceSizeProblem(p, chunkSize) !== undefined) {
    throw new UsageError(`no piece size fits ${chunkSize}-byte chunks under the ${maxFileSize}-byte file limit`);
  }
  return p;
}

// pieceSizeProblem is why an object cannot be cut at pieceSize, undefined
// when it can. P is chunkSize × 2^k, at most MAX_PIECE_SIZE, and spans at
// least the trailer's chunks: RFC 6962 splits a tree at the largest power of
// two below its leaf count, so only then does a full piece's tree split
// between its bytes and its trailer, and its stored root follow from its raw
// root. The trailer is one chunk at any chunk size of 48 bytes or more.
function pieceSizeProblem(pieceSize: bigint, chunkSize: bigint): string | undefined {
  if (chunkSize <= 0n) return `chunk size must be positive, got ${chunkSize}`;
  const k = pieceSize / chunkSize;
  if (pieceSize < chunkSize || pieceSize % chunkSize !== 0n || (k & (k - 1n)) !== 0n) {
    return `piece size ${pieceSize} is not the ${chunkSize}-byte chunk times a power of two`;
  }
  if (pieceSize > MAX_PIECE_SIZE) return `piece size ${pieceSize} exceeds ${MAX_PIECE_SIZE}`;
  if (k < BigInt(numChunks(BigInt(TRAILER_SIZE), chunkSize))) return `a ${pieceSize}-byte piece spans fewer ${chunkSize}-byte chunks than its trailer`;
  return undefined;
}

// trailer is the 48 bytes that end stored piece i of an object of n pieces
// whose content id is id.
export function trailer(id: Uint8Array, i: number, n: number): Uint8Array {
  const t = new Uint8Array(TRAILER_SIZE);
  t.set(ascii(TRAILER_MAGIC));
  t.set(id, TRAILER_MAGIC.length);
  const v = new DataView(t.buffer);
  v.setUint32(TRAILER_SIZE - 8, i);
  v.setUint32(TRAILER_SIZE - 4, n);
  return t;
}

// contentId is SHA-256 over CONTENT_DOMAIN, the chunk size, the object's
// size, P and the raw pieces' data hashes in order. It depends on the content
// alone, so the object uploaded again dedups whole.
export function contentId(chunkSize: bigint, size: bigint, pieceSize: bigint, raw: readonly Uint8Array[]): Uint8Array {
  const h = sha256.create().update(ascii(CONTENT_DOMAIN)).update(u64be(chunkSize)).update(u64be(size)).update(u64be(pieceSize));
  for (const r of raw) h.update(r);
  return h.digest();
}

// PieceList is an object's piece list.
export interface PieceList {
  size: bigint;
  pieceSize: bigint;
  contentId: Uint8Array;
  // The stored pieces' data hashes, in order.
  pieces: Uint8Array[];
}

// encodeList is the list as it is stored.
export function encodeList(l: PieceList): Uint8Array {
  const b = new Uint8Array(HEADER_SIZE + l.pieces.length * HASH_SIZE);
  const v = new DataView(b.buffer);
  b.set(ascii(LIST_MAGIC));
  v.setBigUint64(8, l.size);
  v.setBigUint64(16, l.pieceSize);
  v.setUint32(24, l.pieces.length);
  b.set(l.contentId, 28);
  l.pieces.forEach((p, i) => b.set(p, HEADER_SIZE + i * HASH_SIZE));
  return b;
}

// checkListSize refuses a file too large to be a piece list, before it is
// read.
export function checkListSize(fileSize: bigint): void {
  if (fileSize > BigInt(MAX_LIST_SIZE)) throw new NotAnObjectError(`a ${fileSize}-byte file, larger than any list (${MAX_LIST_SIZE} bytes)`);
}

// decodeList reads a piece list. It refuses as not an object a file larger
// than any list, and a list whose magic differs, whose length is not 60 +
// 32n, whose P is 0 or above MAX_PIECE_SIZE, or whose n is not ceil(size / P)
// or exceeds MAX_PIECES, in the order Go's object.Decode checks them.
export function decodeList(b: Uint8Array): PieceList {
  checkListSize(BigInt(b.length));
  if (b.length < HEADER_SIZE) throw new NotAnObjectError(`${b.length} bytes, shorter than the ${HEADER_SIZE}-byte header`);
  if (!equal(b.subarray(0, LIST_MAGIC.length), ascii(LIST_MAGIC))) throw new NotAnObjectError(`the magic is not ${LIST_MAGIC}`);
  const v = new DataView(b.buffer, b.byteOffset, b.byteLength);
  const size = v.getBigUint64(8);
  const p = v.getBigUint64(16);
  const n = v.getUint32(24);
  if (n > MAX_PIECES) throw new NotAnObjectError(`n = ${n}, more than ${MAX_PIECES} pieces`);
  const want = HEADER_SIZE + n * HASH_SIZE;
  if (b.length !== want) throw new NotAnObjectError(`${b.length} bytes for n = ${n}, want ${want}`);
  if (p === 0n) throw new NotAnObjectError("piece size 0");
  if (p > MAX_PIECE_SIZE) throw new NotAnObjectError(`piece size ${p}, more than ${MAX_PIECE_SIZE}`);
  const count = numPieces(size, p);
  if (BigInt(n) !== count) throw new NotAnObjectError(`n = ${n} for ${size} bytes in ${p}-byte pieces, want ${count}`);
  const pieces = Array.from({ length: n }, (_, i) => b.slice(HEADER_SIZE + i * HASH_SIZE, HEADER_SIZE + (i + 1) * HASH_SIZE));
  return { size, pieceSize: p, contentId: b.slice(28, HEADER_SIZE), pieces };
}

// numPieces is ceil(size / pieceSize); zero for an empty object.
const numPieces = (size: bigint, pieceSize: bigint): bigint => (size + pieceSize - 1n) / pieceSize;

// HashedObject is what one pass over an object yields: its piece list, the
// pieces' data hashes without their trailers (which the content id commits
// to), and the object id, the list's data hash.
export interface HashedObject {
  list: PieceList;
  raw: Uint8Array[];
  id: Uint8Array;
}

// hashObject hashes the object src holds, cut into pieces of pieceSize bytes
// and chunks of chunkSize, in one pass, as Go's object.Compute does. A full
// piece's trailer starts a chunk of its own, and the piece has 2^k chunks, at
// least as many as the trailer, so its stored root is Root([raw root, root of
// the trailer's chunks]): no full piece's leaves are held. Only the last
// piece's leaves and its final partial chunk are kept, for its trailer to
// complete once the content id is known.
export async function hashObject(src: Source, chunkSize: bigint, pieceSize: bigint, signal?: AbortSignal): Promise<HashedObject> {
  const problem = pieceSizeProblem(pieceSize, chunkSize);
  if (problem !== undefined) throw new UsageError(problem);
  const { size } = src;
  const count = numPieces(size, pieceSize);
  if (count > BigInt(MAX_PIECES)) throw new UsageError(`${size} bytes is ${count} pieces of ${pieceSize} bytes, more than ${MAX_PIECES}`);
  const n = Number(count);
  const perPiece = Number(pieceSize / chunkSize);
  const lastFirst = (n - 1) * perPiece; // the last piece's first chunk
  const roots: Uint8Array[] = []; // the full pieces' raw roots
  let tree = new PerfectTree();
  const kept: Uint8Array[] = []; // the last piece's whole chunks' leaves
  let tail: Uint8Array = new Uint8Array(); // and its final partial chunk
  for (let i = 0, read = 0n; read < size; i++) {
    signal?.throwIfAborted();
    const want = size - read < chunkSize ? size - read : chunkSize;
    const chunk = await src.read(read, Number(want));
    read += want;
    if (i < lastFirst) {
      if (tree.add(leaf(chunk)) === perPiece) {
        roots.push(tree.root());
        tree = new PerfectTree();
      }
    } else if (want === chunkSize) kept.push(leaf(chunk));
    else tail = chunk;
  }

  const raw = roots.map((r) => dataHashOf(chunkSize, pieceSize, r));
  const lastSize = size - BigInt(roots.length) * pieceSize;
  if (n > 0) raw.push(dataHashOf(chunkSize, lastSize, root(tail.length > 0 ? [...kept, leaf(tail)] : kept)));
  const id = contentId(chunkSize, size, pieceSize, raw);
  const t = BigInt(TRAILER_SIZE);
  const pieces = roots.map((r, i) => dataHashOf(chunkSize, pieceSize + t, pair(r, root(leaves(trailer(id, i, n), chunkSize)))));
  if (n > 0) {
    const end = new Uint8Array(tail.length + TRAILER_SIZE);
    end.set(tail);
    end.set(trailer(id, n - 1, n), tail.length);
    pieces.push(dataHashOf(chunkSize, lastSize + t, root([...kept, ...leaves(end, chunkSize)])));
  }
  const list = { size, pieceSize, contentId: id, pieces };
  const encoded = encodeList(list);
  return { list, raw, id: dataHashOf(chunkSize, BigInt(encoded.length), root(leaves(encoded, chunkSize))) };
}

// PerfectTree folds the 2^k leaves of a full piece into their root as they
// arrive, holding one subtree root per level.
class PerfectTree {
  private readonly stack: Uint8Array[] = [];
  private n = 0;

  // add folds in the next leaf and returns how many the tree holds.
  add(h: Uint8Array): number {
    this.n++;
    for (let c = this.n; c % 2 === 0; c /= 2) h = pair(this.stack.pop()!, h);
    this.stack.push(h);
    return this.n;
  }

  // root is the tree's root once it holds a power of two of leaves.
  root(): Uint8Array {
    return this.stack[0]!;
  }
}

// pair is the inner node over a and b: the root of a two-leaf tree.
const pair = (a: Uint8Array, b: Uint8Array): Uint8Array => root([a, b]);

// leaves are the leaves of b cut into chunkSize-byte chunks, the last
// possibly shorter.
function leaves(b: Uint8Array, chunkSize: bigint): Uint8Array[] {
  const cs = Number(chunkSize);
  const out: Uint8Array[] = [];
  for (let off = 0; off < b.length; off += cs) out.push(leaf(b.subarray(off, off + cs)));
  return out;
}

// pieceRange is piece i's range of the object: its first byte and its size.
function pieceRange(l: PieceList, i: number): [bigint, bigint] {
  const start = BigInt(i) * l.pieceSize;
  return [start, l.size - start < l.pieceSize ? l.size - start : l.pieceSize];
}

// pieceSource is stored piece i of the object src holds: its range of the
// object, then its trailer, for an upload to hash and send. It never closes
// src. An object shorter than the list says fails the read with an
// IntegrityError, as it does in Go.
export function pieceSource(src: Source, l: PieceList, i: number): Source {
  const [start, len] = pieceRange(l, i);
  const tr = trailer(l.contentId, i, l.pieces.length);
  const size = len + BigInt(TRAILER_SIZE);
  return {
    size,
    async read(offset, length) {
      if (offset < 0n || offset + BigInt(length) > size) throw new RangeError(`${length} bytes from byte ${offset} of a ${size}-byte piece`);
      const out = new Uint8Array(length);
      const fromObject = offset < len ? Number(len - offset < BigInt(length) ? len - offset : BigInt(length)) : 0;
      if (fromObject > 0) {
        // A file's source fails a short read itself, but a buffer's returns
        // what it has, and the bytes missing would be sent as zeros.
        const b = await src.read(start + offset, fromObject);
        if (b.length < fromObject) throw new IntegrityError(`the object has no byte ${start + offset + BigInt(b.length)}, which piece ${i} holds: it is shorter than its list says`);
        out.set(b);
      }
      if (fromObject < length) {
        const at = Number(offset + BigInt(fromObject) - len); // into the trailer
        out.set(tr.subarray(at, at + length - fromObject), fromObject);
      }
      return out;
    },
    // A piece is a fixed range and trailer; the object's own growth is its
    // upload's to check.
    grewPastSize: async () => false,
    close: async () => {},
  };
}

// Span is the part of one piece that a byte range of the object covers: the
// piece's index, and the offset and length in its file.
export interface Span {
  piece: number;
  offset: bigint;
  length: bigint;
}

// spans maps the object's bytes [offset, offset+length) onto its pieces, in
// order, as Go's List.Spans does. No span reaches a trailer.
export function spans(l: PieceList, offset: bigint, length: bigint): Span[] {
  if (offset < 0n || length < 0n || offset + length > l.size) throw new UsageError(`${length} bytes from byte ${offset} are outside the ${l.size}-byte object`);
  const out: Span[] = [];
  for (let at = offset, end = offset + length; at < end;) {
    const piece = Number(at / l.pieceSize);
    const [start, size] = pieceRange(l, piece);
    const n = (end < start + size ? end : start + size) - at;
    out.push({ piece, offset: at - start, length: n });
    at += n;
  }
  return out;
}

// checkPiece refuses a file of fileSize bytes as piece i: a piece is its
// range of the object and the trailer, and nothing else is read as one.
export function checkPiece(l: PieceList, i: number, fileSize: bigint): void {
  const [, size] = pieceRange(l, i);
  const want = size + BigInt(TRAILER_SIZE);
  if (fileSize !== want) throw new IntegrityError(`piece ${i} is a ${fileSize}-byte file, want ${want}: its ${size} bytes and the trailer`);
}
