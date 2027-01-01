import type { Deletion } from "./client.js";
import { HASH_SIZE, toHex } from "./datahash.js";
import type { Sink } from "./sink.js";
import { IntegrityError, NoSuchFileError, UsageError } from "./errors.js";
import {
  HEADER_SIZE, MAX_PIECES, TRAILER_SIZE, checkListSize, checkPiece, decodeList, encodeList, hashObject, pieceSize as largestPiece, pieceSource,
  type PieceList,
} from "./object.js";
import { openSource, type Source } from "./source.js";

// Objects bigger than one file (relayer-design.md §7.4), stored as the Go
// client's transfer.UploadObject stores them: ordinary files, the pieces,
// and one more, the piece list, which names them. The object code is
// written once, over Files, so it runs the same on the direct path and
// through a relayer.

// Files is one user's files, as an object is stored on them.
export interface Files {
  // limits are the chunk size files are cut at and the largest file the
  // layout takes, which an object's piece size follows from.
  limits(signal?: AbortSignal): Promise<{ chunkSize: bigint; maxFileSize: bigint }>;
  // upload uploads src as the user's file, which must hash to dataHash: a
  // source that hashes otherwise is an IntegrityError before anything is
  // submitted, so nothing is billed.
  upload(src: Source, dataHash: Uint8Array, signal?: AbortSignal): Promise<void>;
  // download writes the whole file with dataHash to sink, every chunk
  // checked, once sized has seen its size; a NoSuchFileError when no file
  // with it is available. objectList, for a piece, is the bytes of the
  // object's list, which its ticket asks carry (private-reads-design.md
  // §6.3).
  download(dataHash: Uint8Array, sink: Sink, sized: (size: bigint) => void, signal?: AbortSignal, objectList?: Uint8Array): Promise<void>;
  // delete deletes the user's file with dataHash; undefined when the user
  // has none, nor a recent deletion of one.
  delete(dataHash: Uint8Array, signal?: AbortSignal): Promise<Deletion | undefined>;
  // checkRead lists one of the account's files and drops it: it throws the
  // listing's refusal when the key may not read (limit_read, its read flag
  // off), which is how an object delete tells a list it may not read from
  // one that is gone.
  checkRead(signal?: AbortSignal): Promise<void>;
}

// ObjectResult is an object stored: its id, the data hash of its piece list,
// by which it is downloaded and deleted; its size; and its pieces.
export interface ObjectResult {
  objectId: string;
  size: bigint;
  pieces: number;
  // Set once a public upload published the object: the account that pays for
  // its downloads ("": each reader), and when one does, through a relayer,
  // its public link.
  public?: true;
  paidBy?: string;
  url?: string;
}

// ObjectDeletion is what deleteObject reports: the deletion of the object's
// piece list, and of each piece, in order. A file the user no longer had is
// undefined. pieces is empty when the list was already gone, and the record
// of the pieces with it.
export interface ObjectDeletion {
  list: Deletion | undefined;
  pieces: (Deletion | undefined)[];
}

// changed is a source that changed since the object was hashed, found at
// piece i of n.
const changed = (i: number, n: number, why: string, cause?: unknown) =>
  new IntegrityError(`piece ${i} of ${n}: ${why}`, cause === undefined ? undefined : { cause });

// uploadObject stores src on files as an object, cut into pieces of
// pieceSize bytes, or of the largest the layout takes when undefined. One
// pass hashes every piece and builds the list, so the object id is known
// before any byte is sent; the list is uploaded first, then each piece, one
// at a time, its range of src read again. A piece whose bytes no longer
// hash to the list's data hash fails the object naming it before that piece
// is submitted, as does src holding more than its size by the last piece:
// an IntegrityError. An interrupted upload resumes by running it again: the
// list and the pieces stored dedup, and a pending piece resumes.
export async function uploadObject(files: Files, src: Source, pieceSize: bigint | undefined, signal?: AbortSignal): Promise<ObjectResult> {
  const { chunkSize, maxFileSize } = await files.limits(signal);
  const largest = largestPiece(chunkSize, maxFileSize);
  const p = pieceSize ?? largest;
  if (p > largest) throw new UsageError(`a ${p}-byte piece is larger than the largest the layout takes, ${largest} bytes`);
  // The list is a file too: a layout whose largest file cannot hold it
  // would store the pieces and never their names.
  const count = p > 0n ? (src.size + p - 1n) / p : 0n;
  const listSize = BigInt(HEADER_SIZE) + count * BigInt(HASH_SIZE);
  if (count <= BigInt(MAX_PIECES) && listSize > maxFileSize) {
    throw new UsageError(`its list of ${count} pieces is ${listSize} bytes, more than the largest file the layout takes, ${maxFileSize} bytes`);
  }
  const h = await hashObject(src, chunkSize, p, signal);
  // A source longer than its size by the end of the hashing pass is refused,
  // as Go's pass refuses one.
  if (await src.grewPastSize()) throw new IntegrityError(`the object holds more than the ${src.size} bytes hashed: it changed while it was hashed`);
  const n = h.list.pieces.length;
  await files.upload(await openSource(encodeList(h.list)), h.id, signal);
  for (let i = 0; i < n; i++) {
    // The pieces hold the object's first size bytes, whatever follows: a
    // source that grew is refused here, the last moment before nothing more
    // is billed.
    if (i === n - 1 && (await src.grewPastSize())) throw changed(i, n, `the object holds more than the ${src.size} bytes hashed`);
    try {
      await files.upload(pieceSource(src, h.list, i), h.list.pieces[i]!, signal);
    } catch (e) {
      if (e instanceof IntegrityError) throw changed(i, n, e.message, e);
      throw e;
    }
  }
  return { objectId: toHex(h.id), size: src.size, pieces: n };
}

// readList reads the piece list of the object id from files and checks it:
// a file larger than any list is refused before it is read, one that is not
// a list once it is, a NotAnObjectError either way. It answers the list and
// its bytes.
async function readList(files: Files, id: Uint8Array, signal?: AbortSignal): Promise<{ list: PieceList; bytes: Uint8Array }> {
  const parts: Uint8Array[] = [];
  await files.download(id, { write: async (b) => { parts.push(b.slice()); } }, checkListSize, signal);
  const b = new Uint8Array(parts.reduce((n, x) => n + x.length, 0));
  let off = 0;
  for (const x of parts) {
    b.set(x, off);
    off += x.length;
  }
  return { list: decodeList(b), bytes: b };
}

// upTo passes the first limit() bytes written to it on to sink, and drops
// the rest: a piece's bytes without its trailer.
function upTo(sink: Sink, limit: () => bigint): Sink {
  let written = 0n;
  return {
    write: async (b) => {
      const room = limit() - written;
      if (room <= 0n) return;
      const part = BigInt(b.length) <= room ? b : b.subarray(0, Number(room));
      written += BigInt(part.length);
      await sink.write(part);
    },
  };
}

// downloadObject writes the whole object id to sink, read from files: its
// list read and checked, then each piece, read whole as any file is, handed
// the list's bytes, its
// size checked to be its range and the trailer before any of it is
// written, and the trailer dropped. A piece not stored, or not readable
// with the client's key or grant, fails the download naming it, a
// NoSuchFileError; the pieces before it may be in sink.
export async function downloadObject(files: Files, id: Uint8Array, sink: Sink, signal?: AbortSignal): Promise<void> {
  const { list: l, bytes } = await readList(files, id, signal);
  const n = l.pieces.length;
  for (const [i, piece] of l.pieces.entries()) {
    let keep = 0n;
    const sized = (size: bigint) => {
      checkPiece(l, i, size);
      keep = size - BigInt(TRAILER_SIZE);
    };
    try {
      await files.download(piece, upTo(sink, () => keep), sized, signal, bytes);
    } catch (e) {
      if (!(e instanceof NoSuchFileError)) throw e;
      throw new NoSuchFileError(`object ${toHex(id)}: piece ${i} of ${n} (${toHex(piece)}) is not stored: the object's upload has not finished, it is being deleted, or it is not readable with this key or grant`, { cause: e });
    }
  }
}

// deleteObject deletes the user's object id from files: it reads the list,
// deletes every piece, then the list, each a delete of its own. A piece
// already gone counts as deleted. A failure leaves the list, and running
// deleteObject again finishes it; run again once the list is gone, it
// reports the list's deletion. An object of which the user holds no file is
// a NoSuchFileError; a file that is not a list a NotAnObjectError, and
// nothing is deleted. A key with its read flag off reads no list, its hot
// read answering as for no file; checkRead tells that from a list that is
// gone, and its refusal (limit_read) is thrown with nothing deleted
// (private-reads-design.md §12.1).
export async function deleteObject(files: Files, id: Uint8Array, signal?: AbortSignal): Promise<ObjectDeletion> {
  let l: PieceList;
  try {
    l = (await readList(files, id, signal)).list;
  } catch (e) {
    if (!(e instanceof NoSuchFileError)) throw e;
    // A key that may not read hears no file for a list that is there:
    // deleting it would orphan every piece, stored and billed.
    await files.checkRead(signal);
    // The list is gone: deleted, after every piece, by an earlier run; or
    // never completed, and no piece followed it. Its delete says which.
    const list = await files.delete(id, signal);
    if (!list) throw new NoSuchFileError(`no object ${toHex(id)} of the user's`, { cause: e });
    return { list, pieces: [] };
  }
  const pieces: (Deletion | undefined)[] = [];
  for (const piece of l.pieces) pieces.push(await files.delete(piece, signal));
  const list = await files.delete(id, signal);
  if (!list && pieces.every((d) => d === undefined)) throw new NoSuchFileError(`no object ${toHex(id)} of the user's`);
  return { list, pieces };
}
