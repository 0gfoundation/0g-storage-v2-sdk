import { Code } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";
import type { Deletion } from "../src/client.js";
import { dataHashOf, equal, leaf, numChunks, root } from "../src/datahash.js";
import { IntegrityError, NoSuchFileError, NotAnObjectError, RefusedError, UsageError } from "../src/errors.js";
import { TRAILER_SIZE, encodeList, hashObject, pieceSource, type HashedObject } from "../src/object.js";
import { deleteObject, downloadObject, uploadObject, type Files } from "../src/objects.js";
import { openSource, type Source } from "../src/source.js";
import { hex } from "./support/vectors.js";

// hashOf is b's data hash at chunkSize.
function hashOf(b: Uint8Array, chunkSize: bigint): Uint8Array {
  const leaves: Uint8Array[] = [];
  for (let off = 0; off < b.length; off += Number(chunkSize)) leaves.push(leaf(b.subarray(off, off + Number(chunkSize))));
  return dataHashOf(chunkSize, BigInt(b.length), root(leaves));
}

// short is how a call names a hash: its first four hex digits.
const short = (h: Uint8Array) => hex(h).slice(0, 4);

// FakeFiles are one user's files in memory, as an object is stored on them:
// a file is its bytes under their data hash at chunkSize. An upload of bytes
// that hash otherwise than asked is an IntegrityError, and of content stored
// already a dedup; a delete is the owner's, reported again afterwards. Every
// call is recorded, as "upload <hash>", "dedup <hash>", "download <hash>",
// "delete <hash>" and "list"; fail, when set, fails a call.
class FakeFiles implements Files {
  readonly stored = new Map<string, Uint8Array>();
  readonly deleted = new Map<string, Deletion>();
  readonly calls: string[] = [];
  writes = 0; // chunks written to a download's sink
  readonly lists: (Uint8Array | undefined)[] = []; // the object list each download was handed
  fail: ((call: string) => Error | undefined) | undefined;
  constructor(readonly chunkSize = 16n, readonly maxFileSize = 1n << 20n) {}

  private call(c: string): void {
    this.calls.push(c);
    const e = this.fail?.(c);
    if (e) throw e;
  }

  async limits() {
    return { chunkSize: this.chunkSize, maxFileSize: this.maxFileSize };
  }

  async upload(src: Source, dataHash: Uint8Array): Promise<void> {
    const b = await src.read(0n, Number(src.size));
    if (!equal(hashOf(b, this.chunkSize), dataHash)) throw new IntegrityError("the source no longer hashes to the data hash asked for");
    if (this.stored.has(hex(dataHash))) return this.call(`dedup ${short(dataHash)}`);
    this.call(`upload ${short(dataHash)}`);
    this.stored.set(hex(dataHash), b);
    this.deleted.delete(hex(dataHash));
  }

  async download(dataHash: Uint8Array, sink: { write(b: Uint8Array): Promise<void> }, sized: (size: bigint) => void, _signal?: AbortSignal, objectList?: Uint8Array): Promise<void> {
    this.call(`download ${short(dataHash)}`);
    this.lists.push(objectList);
    const b = this.stored.get(hex(dataHash));
    if (!b) throw new NoSuchFileError(`no file with data hash ${hex(dataHash)}`);
    sized(BigInt(b.length));
    for (let off = 0; off < b.length; off += Number(this.chunkSize)) {
      this.writes++;
      await sink.write(b.subarray(off, off + Number(this.chunkSize)));
    }
  }

  async checkRead(): Promise<void> {
    this.call("list");
  }

  async delete(dataHash: Uint8Array): Promise<Deletion | undefined> {
    this.call(`delete ${short(dataHash)}`);
    const before = this.deleted.get(hex(dataHash));
    if (before) return before;
    const b = this.stored.get(hex(dataHash));
    if (!b) return undefined;
    this.stored.delete(hex(dataHash));
    const d = { fileId: BigInt(this.deleted.size + 1), deletedAt: new Date(1_790_000_000_000), deletedNow: false, erasing: BigInt(numChunks(BigInt(b.length), this.chunkSize)) };
    this.deleted.set(hex(dataHash), d);
    return { ...d, deletedNow: true };
  }
}

// content is an object's bytes: byte i is i mod 251.
const content = (size: number): Uint8Array => Uint8Array.from({ length: size }, (_, i) => i % 251);

// hashed is content's object at 16-byte chunks and 64-byte pieces, the cut
// the tests store objects at.
const hashed = async (data: Uint8Array): Promise<HashedObject> => hashObject(await openSource(data), 16n, 64n);

// pieceBytes is piece i of data's object as it is stored: its range, then its
// trailer.
async function pieceBytes(data: Uint8Array, h: HashedObject, i: number): Promise<Uint8Array> {
  const p = pieceSource(await openSource(data), h.list, i);
  return p.read(0n, Number(p.size));
}

// stored is data stored as an object on fresh files, the calls forgotten.
async function stored(data: Uint8Array): Promise<{ files: FakeFiles; h: HashedObject }> {
  const files = new FakeFiles();
  await uploadObject(files, await openSource(data), 64n);
  files.calls.length = 0;
  return { files, h: await hashed(data) };
}

// collect is a sink gathering what is written to it.
function collect(): { write(b: Uint8Array): Promise<void>; bytes(): Uint8Array } {
  const parts: Uint8Array[] = [];
  return { write: async (b) => { parts.push(b.slice()); }, bytes: () => new Uint8Array(Buffer.concat(parts)) };
}

describe("uploadObject", () => {
  it("stores the list first, then each piece, its range and its trailer, a file each", async () => {
    const files = new FakeFiles();
    const data = content(2 * 64 + 20);
    const h = await hashed(data);
    expect(await uploadObject(files, await openSource(data), 64n)).toEqual({ objectId: hex(h.id), size: 148n, pieces: 3 });
    expect(files.calls).toEqual([`upload ${short(h.id)}`, ...h.list.pieces.map((p) => `upload ${short(p)}`)]);
    expect(files.stored.get(hex(h.id))).toEqual(encodeList(h.list));
    for (const [i, p] of h.list.pieces.entries()) expect(files.stored.get(hex(p))).toEqual(await pieceBytes(data, h, i));
  });

  it("cuts at the largest piece the layout takes unless asked for a smaller one, and refuses what cannot be stored before reading", async () => {
    const files = new FakeFiles(16n, 128n + BigInt(TRAILER_SIZE) - 1n); // room for a 64-byte piece and its trailer, not a 128-byte one
    expect(await uploadObject(files, await openSource(content(150)), undefined)).toMatchObject({ pieces: 3 });
    const neverRead: Source = { size: 150n, read: async () => { throw new Error("read"); }, grewPastSize: async () => false, close: async () => {} };
    files.calls.length = 0;
    await expect(uploadObject(files, neverRead, 128n)).rejects.toThrow(UsageError);
    const small = new FakeFiles(16n, 64n + BigInt(TRAILER_SIZE)); // a list of three pieces is 156 bytes
    await expect(uploadObject(small, neverRead, undefined)).rejects.toThrow(/156 bytes/);
    expect([files.calls, small.calls]).toEqual([[], []]);
  });

  it("fails naming the piece whose bytes changed since the hashing pass, before uploading it; and one that grew, before the last piece", async () => {
    const data = content(2 * 64 + 20);
    const h = await hashed(data);
    const files = new FakeFiles();
    const src = data.slice();
    files.fail = (c) => { if (c === `upload ${short(h.list.pieces[0]!)}`) src[70] = src[70]! ^ 0xff; return undefined; };
    await expect(uploadObject(files, await openSource(src), 64n)).rejects.toThrow(/piece 1 of 3/);
    expect(files.stored.has(hex(h.list.pieces[1]!))).toBe(false);
    expect(files.calls).not.toContain(`upload ${short(h.list.pieces[2]!)}`);

    let grown = false;
    const growing: Source = { ...(await openSource(data)), grewPastSize: async () => grown };
    const again = new FakeFiles();
    again.fail = (c) => { if (c === `upload ${short(h.list.pieces[1]!)}`) grown = true; return undefined; };
    const err = await uploadObject(again, growing, 64n).catch((e) => e);
    expect(err).toBeInstanceOf(IntegrityError);
    expect(err.message).toMatch(/piece 2 of 3/);
    expect(again.stored.has(hex(h.list.pieces[2]!))).toBe(false);
  });

  it("refuses a source that grew while it was hashed, as Go's hashing pass does, before anything is uploaded", async () => {
    const files = new FakeFiles();
    const grown: Source = { ...(await openSource(new Uint8Array())), grewPastSize: async () => true };
    await expect(uploadObject(files, grown, 64n)).rejects.toThrow(IntegrityError);
    expect(files.calls).toEqual([]);
  });

  it("resumes when run again: the list and the pieces stored dedup, the rest upload, the object the same", async () => {
    const data = content(2 * 64 + 20);
    const h = await hashed(data);
    const files = new FakeFiles();
    files.fail = (c) => (c === `upload ${short(h.list.pieces[1]!)}` ? new Error("stopped") : undefined);
    await expect(uploadObject(files, await openSource(data), 64n)).rejects.toThrow("stopped");
    files.fail = undefined;
    files.calls.length = 0;
    expect(await uploadObject(files, await openSource(data), 64n)).toMatchObject({ objectId: hex(h.id) });
    expect(files.calls).toEqual([`dedup ${short(h.id)}`, `dedup ${short(h.list.pieces[0]!)}`, `upload ${short(h.list.pieces[1]!)}`, `upload ${short(h.list.pieces[2]!)}`]);
  });
});

describe("downloadObject", () => {
  it("writes the whole object, each piece read whole and its trailer dropped", async () => {
    const data = content(2 * 64 + 20);
    const { files, h } = await stored(data);
    const sink = collect();
    await downloadObject(files, h.id, sink);
    expect(sink.bytes()).toEqual(data);
    expect(files.calls).toEqual([`download ${short(h.id)}`, ...h.list.pieces.map((p) => `download ${short(p)}`)]);
  });

  it("hands each piece's download the list's bytes, and the list's own none", async () => {
    const data = content(2 * 64 + 20);
    const { files, h } = await stored(data);
    await downloadObject(files, h.id, collect());
    const list = encodeList(h.list);
    expect(files.lists).toEqual([undefined, list, list, list]);
  });

  it("fails naming the first piece missing, or not readable with this key or grant; the pieces before it may be written", async () => {
    const data = content(2 * 64 + 20);
    const { files, h } = await stored(data);
    files.stored.delete(hex(h.list.pieces[1]!));
    files.stored.delete(hex(h.list.pieces[2]!));
    const err = await downloadObject(files, h.id, collect()).catch((e) => e);
    expect(err).toBeInstanceOf(NoSuchFileError);
    expect(err.message).toMatch(/piece 1 of 3 \([0-9a-f]{64}\) is not stored: .*, or it is not readable with this key or grant$/);
  });

  it("refuses a piece of another size before any of it is written", async () => {
    const data = content(2 * 64 + 20);
    const { files, h } = await stored(data);
    files.stored.set(hex(h.list.pieces[1]!), new Uint8Array([...files.stored.get(hex(h.list.pieces[1]!))!, 0]));
    const sink = collect();
    await expect(downloadObject(files, h.id, sink)).rejects.toThrow(IntegrityError);
    expect(sink.bytes()).toEqual(data.subarray(0, 64));
  });

  it("refuses as not an object a file larger than any list before reading it, and one that is not a list", async () => {
    const files = new FakeFiles();
    const big = new Uint8Array(320_061);
    files.stored.set(hex(hashOf(big, 16n)), big);
    const sink = collect();
    await expect(downloadObject(files, hashOf(big, 16n), sink)).rejects.toThrow(NotAnObjectError);
    expect([sink.bytes().length, files.writes]).toEqual([0, 0]); // refused on its size, before a chunk of it is read
    const text = new TextEncoder().encode("a plain text file, not a list of pieces, whatever its id says");
    files.stored.set(hex(hashOf(text, 16n)), text);
    await expect(downloadObject(files, hashOf(text, 16n), collect())).rejects.toThrow(NotAnObjectError);
    await expect(downloadObject(files, new Uint8Array(32).fill(0xab), collect())).rejects.toThrow(NoSuchFileError);
  });
});

describe("deleteObject", () => {
  it("deletes every piece, then the list, last", async () => {
    const { files, h } = await stored(content(2 * 64 + 20));
    const d = await deleteObject(files, h.id);
    expect(files.calls.filter((c) => c.startsWith("delete"))).toEqual([...h.list.pieces.map((p) => `delete ${short(p)}`), `delete ${short(h.id)}`]);
    expect(d.list?.deletedNow).toBe(true);
    expect(d.pieces.map((p) => p?.deletedNow)).toEqual([true, true, true]);
    expect(files.stored.size).toBe(0);
  });

  it("leaves the list when it fails part way, and finishes when run again; a piece already gone counts as deleted", async () => {
    const { files, h } = await stored(content(2 * 64 + 20));
    files.fail = (c) => (c === `delete ${short(h.list.pieces[1]!)}` ? new Error("the layout is down") : undefined);
    await expect(deleteObject(files, h.id)).rejects.toThrow("the layout is down");
    expect(files.stored.has(hex(h.id))).toBe(true);
    files.fail = undefined;
    files.deleted.delete(hex(h.list.pieces[0]!)); // gone, and its record with it
    const d = await deleteObject(files, h.id);
    expect(d.pieces.map((p) => p?.deletedNow)).toEqual([undefined, true, true]);
    expect(d.list?.deletedNow).toBe(true);
    expect(files.stored.size).toBe(0);
  });

  it("reports the list's earlier delete when run again once done; an object none of whose files is the user's is NoSuchFileError", async () => {
    const { files, h } = await stored(content(2 * 64 + 20));
    await deleteObject(files, h.id);
    files.calls.length = 0;
    const again = await deleteObject(files, h.id);
    expect(again).toEqual({ list: expect.objectContaining({ deletedNow: false }), pieces: [] });
    expect(files.calls.filter((c) => c.startsWith("delete"))).toEqual([`delete ${short(h.id)}`]);
    await expect(deleteObject(files, new Uint8Array(32).fill(0xab))).rejects.toThrow(NoSuchFileError);
    // Another user's object: its list is read alike, but none of its files is this user's.
    const theirs = await stored(content(100));
    theirs.files.delete = async () => undefined;
    await expect(deleteObject(theirs.files, theirs.h.id)).rejects.toThrow(NoSuchFileError);
    const text = new TextEncoder().encode("a plain text file, not a list of pieces, whatever its id says");
    files.stored.set(hex(hashOf(text, 16n)), text);
    files.calls.length = 0;
    await expect(deleteObject(files, hashOf(text, 16n))).rejects.toThrow(NotAnObjectError);
    expect(files.calls.filter((c) => c.startsWith("delete"))).toEqual([]);
  });

  it("deletes nothing for a key that may not read: its list reads as no file, and the listing's limit_read refusal is thrown", async () => {
    const { files, h } = await stored(content(2 * 64 + 20));
    const limitRead = new RefusedError("the key may not read", { code: Code.PermissionDenied, reason: "limit_read" });
    files.fail = (c) => (c === "list" ? limitRead : undefined);
    files.download = async (dataHash) => {
      throw new NoSuchFileError(`no file with data hash ${hex(dataHash)}`); // AuthorizeHotDownload's answer to a key that may not read
    };
    files.calls.length = 0;
    await expect(deleteObject(files, h.id)).rejects.toBe(limitRead);
    expect(files.calls.filter((c) => c.startsWith("delete"))).toEqual([]);
    expect(files.stored.size).toBe(4);
  });
});
