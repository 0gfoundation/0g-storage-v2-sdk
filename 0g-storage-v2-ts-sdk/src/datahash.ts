import { sha256 } from "@noble/hashes/sha2.js";
import { IntegrityError, UsageError } from "./errors.js";

// A file's data hash: a domain-separated Merkle root over its chunks, as the
// Go client's datahash package computes it.
//
//   leaf_i    = SHA-256(0x00 ‖ chunk_i)
//   node(a,b) = SHA-256(0x01 ‖ a ‖ b)
//   root      = MTH(leaves), RFC 6962 §2.1; 32 zero bytes for no leaves
//   data_hash = SHA-256(0x02 ‖ u64be(chunk_size) ‖ u64be(file_size) ‖ root)

export const HASH_SIZE = 32;

export function leaf(chunk: Uint8Array): Uint8Array {
  return sha256.create().update(new Uint8Array([0x00])).update(chunk).digest();
}

function node(a: Uint8Array, b: Uint8Array): Uint8Array {
  return sha256.create().update(new Uint8Array([0x01])).update(a).update(b).digest();
}

// root is the RFC 6962 Merkle tree hash of leaves: the tree splits at the
// largest power of two below n.
export function root(leaves: readonly Uint8Array[]): Uint8Array {
  if (leaves.length === 0) return new Uint8Array(HASH_SIZE);
  if (leaves.length === 1) return leaves[0]!;
  let k = 1;
  while (k * 2 < leaves.length) k *= 2;
  return node(root(leaves.slice(0, k)), root(leaves.slice(k)));
}

export function dataHashOf(chunkSize: bigint, fileSize: bigint, r: Uint8Array): Uint8Array {
  const buf = new Uint8Array(1 + 8 + 8 + HASH_SIZE);
  const v = new DataView(buf.buffer);
  buf[0] = 0x02;
  v.setBigUint64(1, chunkSize);
  v.setBigUint64(9, fileSize);
  buf.set(r, 17);
  return sha256(buf);
}

// Leaves takes a file's bytes in order, in pieces of any size, and keeps
// the leaf of each chunk, for the file's data hash once all of them came.
export class Leaves {
  private readonly buf: Uint8Array;
  private fill = 0;
  private readonly list: Uint8Array[] = [];

  constructor(private readonly chunkSize: bigint) {
    this.buf = new Uint8Array(Number(chunkSize));
  }

  add(b: Uint8Array): void {
    for (let off = 0; off < b.length;) {
      const take = Math.min(b.length - off, this.buf.length - this.fill);
      this.buf.set(b.subarray(off, off + take), this.fill);
      this.fill += take;
      off += take;
      if (this.fill === this.buf.length) {
        this.list.push(leaf(this.buf));
        this.fill = 0;
      }
    }
  }

  // done is how many whole chunks it was given.
  done(): number {
    return this.list.length;
  }

  // sum is the data hash of the size bytes it was given.
  sum(size: bigint): Uint8Array {
    const leaves = this.fill > 0 ? [...this.list, leaf(this.buf.subarray(0, this.fill))] : this.list;
    return dataHashOf(this.chunkSize, size, root(leaves));
  }
}

// numChunks is ceil(fileSize / chunkSize); zero for an empty file.
export function numChunks(fileSize: bigint, chunkSize: bigint): number {
  if (fileSize <= 0n || chunkSize <= 0n) return 0;
  return Number((fileSize + chunkSize - 1n) / chunkSize);
}

// pack concatenates leaves, 32 bytes each: the wire form.
export function pack(leaves: readonly Uint8Array[]): Uint8Array {
  const out = new Uint8Array(leaves.length * HASH_SIZE);
  leaves.forEach((l, i) => out.set(l, i * HASH_SIZE));
  return out;
}

export function unpack(b: Uint8Array): Uint8Array[] {
  if (b.length % HASH_SIZE !== 0) {
    throw new IntegrityError(`chunk hash list is ${b.length} bytes, not a multiple of ${HASH_SIZE}`);
  }
  const out: Uint8Array[] = [];
  for (let i = 0; i < b.length; i += HASH_SIZE) out.push(b.subarray(i, i + HASH_SIZE));
  return out;
}

// verify checks that packed holds one leaf per chunk of a fileSize-byte file
// cut at chunkSize, and that they produce dataHash; it returns the leaves.
export function verify(dataHash: Uint8Array, chunkSize: bigint, fileSize: bigint, packed: Uint8Array): Uint8Array[] {
  if (dataHash.length !== HASH_SIZE) throw new IntegrityError(`data hash is ${dataHash.length} bytes, want ${HASH_SIZE}`);
  if (chunkSize <= 0n) throw new IntegrityError(`chunk size must be positive, got ${chunkSize}`);
  if (fileSize < 0n) throw new IntegrityError(`file size must be non-negative, got ${fileSize}`);
  const leaves = unpack(packed);
  const want = numChunks(fileSize, chunkSize);
  if (leaves.length !== want) {
    throw new IntegrityError(`${leaves.length} chunk hashes for a ${fileSize}-byte file of ${chunkSize}-byte chunks, want ${want}`);
  }
  if (!equal(dataHashOf(chunkSize, fileSize, root(leaves)), dataHash)) {
    throw new IntegrityError("the chunk hashes do not produce the data hash");
  }
  return leaves;
}

export function equal(a: Uint8Array, b: Uint8Array): boolean {
  return a.length === b.length && a.every((x, i) => x === b[i]);
}

// toHex and fromHex spell a data hash as the Go client prints it: 64
// lowercase hex digits; fromHex also takes a 0x prefix.
export const toHex = (b: Uint8Array): string => Buffer.from(b).toString("hex");

export function fromHex(s: string): Uint8Array {
  const h = s.startsWith("0x") ? s.slice(2) : s;
  if (!/^[0-9a-fA-F]{64}$/.test(h)) throw new UsageError(`${JSON.stringify(s)} is not a data hash: want 64 hex digits`);
  return new Uint8Array(Buffer.from(h, "hex"));
}
