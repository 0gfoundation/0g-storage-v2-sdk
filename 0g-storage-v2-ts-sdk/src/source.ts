import { createWriteStream } from "node:fs";
import { mkdtemp, open, rm, type FileHandle } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Readable } from "node:stream";
import { pipeline } from "node:stream/promises";
import { IntegrityError } from "./errors.js";

// UploadSource is what an upload reads: a file path, bytes, an open file, or
// a stream.
export type UploadSource = string | Uint8Array | FileHandle | Readable;

// Source is an upload's bytes, read by offset: an upload reads them twice,
// once to hash and again to write.
export interface Source {
  size: bigint;
  read(offset: bigint, length: number): Promise<Uint8Array>;
  // grewPastSize is whether the source holds a byte past size now: a file
  // appended to since it was opened, which Go refuses as more data than
  // declared.
  grewPastSize(): Promise<boolean>;
  close(): Promise<void>;
}

const isFileHandle = (s: unknown): s is FileHandle =>
  typeof s === "object" && s !== null && typeof (s as FileHandle).fd === "number" && typeof (s as FileHandle).stat === "function";

// openSource opens src for an upload. A stream cannot be read twice, so it is
// first spooled to a file in a private temporary directory, removed on
// close; signal stops a spool before the stream ends, and destroys the
// stream. A file the caller opened stays open.
export async function openSource(src: UploadSource, signal?: AbortSignal): Promise<Source> {
  if (src instanceof Uint8Array) {
    return {
      size: BigInt(src.length),
      read: async (offset, length) => src.subarray(Number(offset), Number(offset) + length),
      grewPastSize: async () => false,
      close: async () => {},
    };
  }
  if (typeof src === "string") {
    const fh = await open(src, "r");
    return fileSource(fh, () => fh.close());
  }
  if (isFileHandle(src)) return fileSource(src, async () => {});
  if (src instanceof Readable) {
    const dir = await mkdtemp(join(tmpdir(), "0g-upload-"));
    const cleanup = () => rm(dir, { recursive: true, force: true });
    try {
      const path = join(dir, "spool");
      await pipeline(src, createWriteStream(path, { mode: 0o600 }), signal ? { signal } : {});
      const fh = await open(path, "r");
      return fileSource(fh, async () => {
        await fh.close();
        await cleanup();
      });
    } catch (e) {
      await cleanup();
      signal?.throwIfAborted();
      throw e;
    }
  }
  throw new TypeError("upload source must be a path, a Uint8Array, a FileHandle or a Readable");
}

async function fileSource(fh: FileHandle, close: () => Promise<void>): Promise<Source> {
  const { size } = await fh.stat({ bigint: true });
  return {
    size,
    async read(offset, length) {
      const buf = new Uint8Array(length);
      for (let got = 0; got < length;) {
        const { bytesRead } = await fh.read(buf, got, length - got, offset + BigInt(got));
        if (bytesRead === 0) throw new IntegrityError(`the file ended at byte ${offset + BigInt(got)}, before its size ${size}: it was modified during the upload`);
        got += bytesRead;
      }
      return buf;
    },
    grewPastSize: async () => (await fh.read(new Uint8Array(1), 0, 1, size)).bytesRead > 0,
    close,
  };
}
