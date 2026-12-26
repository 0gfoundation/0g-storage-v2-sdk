import { once } from "node:events";
import { randomBytes } from "node:crypto";
import { open, rename, rm } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import type { Writable } from "node:stream";
import { StorageError } from "./errors.js";

// DownloadProgress is reported after each chunk is written.
export interface DownloadProgress {
  chunksDone: number;
  chunks: number;
}

export interface DownloadOptions {
  onProgress?: (p: DownloadProgress) => void;
  signal?: AbortSignal;
  // A read grant for another account's file, the grant parameter of a link
  // share made (private-reads-design.md §6.2), sent with every ticket ask.
  grant?: string;
  // The account a public link names (?owner=, §5.2), sent with every
  // ticket ask.
  owner?: string;
  // One file of owner by id, sent with every ticket ask: the one candidate,
  // as an owner's own keys and its log readers read a labelled file
  // (kv-replay design S6).
  fileId?: bigint;
}

// Sink takes a download's bytes in order.
export interface Sink {
  write(b: Uint8Array): Promise<void>;
}

// intoPath runs fill into a temporary file beside path, renamed to path once
// fill succeeds: a failed fill leaves nothing at path, and no partial file.
export async function intoPath(path: string, fill: (sink: Sink) => Promise<void>): Promise<void> {
  const tmp = join(dirname(path), `.${basename(path)}.download-${randomBytes(6).toString("hex")}`);
  const fh = await open(tmp, "wx", 0o600);
  try {
    await fill({ write: (b) => writeAll(fh, b) });
    await fh.close();
    await rename(tmp, path);
  } catch (e) {
    await fh.close().catch(() => {});
    await rm(tmp, { force: true });
    throw e;
  }
}

// writeAll writes all of b to fh. A write may take fewer bytes than given (a
// disk filling up): the rest must follow, or a short last chunk would leave a
// truncated file renamed into place.
export async function writeAll(fh: { write(b: Uint8Array, offset: number, length: number): Promise<{ bytesWritten: number }> }, b: Uint8Array): Promise<void> {
  for (let off = 0; off < b.length;) {
    const { bytesWritten } = await fh.write(b, off, b.length - off);
    if (bytesWritten === 0) throw new StorageError(`the file took no bytes of a ${b.length}-byte chunk`);
    off += bytesWritten;
  }
}

// streamSink is w as a download's sink, each write awaited until w took it.
export function streamSink(w: Writable, signal?: AbortSignal): Sink {
  return { write: (b) => writeStream(w, b, signal) };
}

// writeStream writes b to w and waits until w took it. A stream destroyed or
// ended by someone else emits no error, and would never take it: that fails
// the download, as w's own error and the signal do.
async function writeStream(w: Writable, b: Uint8Array, signal?: AbortSignal): Promise<void> {
  const closed = () => new StorageError("the stream was closed before the download ended");
  if (w.destroyed || w.writableEnded) throw closed();
  const done = new AbortController();
  try {
    await Promise.race([
      new Promise<void>((resolve, reject) => {
        w.write(b, (e) => {
          if (!e) return resolve();
          // w emits its 'error' once its destroy ends, which can come after this
          // callback (fs.WriteStream closes its fd first): hold a listener for it.
          w.once("error", () => {});
          reject(e);
        });
      }),
      once(w, "close", { signal: signal ? AbortSignal.any([signal, done.signal]) : done.signal }).then(() => { throw closed(); }),
    ]);
  } catch (e) {
    signal?.throwIfAborted();
    throw e;
  } finally {
    done.abort();
  }
}
