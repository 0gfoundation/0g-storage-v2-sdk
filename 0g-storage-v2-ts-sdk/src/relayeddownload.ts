import { Code } from "@connectrpc/connect";
import type { Response } from "undici";
import { Leaves, equal, numChunks, toHex } from "./datahash.js";
import type { DownloadOptions, Sink } from "./download.js";
import { IntegrityError, NoSuchFileError, RelayerError, StorageError } from "./errors.js";
import type { RelayerClient } from "./relayer.js";
import { sleep } from "./retry.js";
import type { Tuning } from "./tuning.js";

// downloadRelayed writes the file with dataHash to sink as the relayer
// streams it (GET /v1/files/{dataHash}, relayer-design.md §6.3), each chunk
// checked by the relayer against its leaf, and checks what it wrote against
// dataHash as it goes: a file of other bytes, or of another length, is an
// IntegrityError once its last byte is written. sized, when given, sees the
// file's size before any byte is asked for, and may refuse it by throwing. A
// stream cut short, or silent for relayerBodyIdleMs, is resumed where it was
// cut, with Range and If-Match naming the first answer's ETag, so that the
// rest is of the same content; a resume finding other content fails.
// Resumes go on while they bring bytes, until none came for
// controlPlaneWaitMs. Bytes reach sink before the whole file is checked: to
// a path, the caller writes beside it and renames once this succeeds.
export async function downloadRelayed(r: RelayerClient, dataHash: Uint8Array, sink: Sink, t: Tuning, opts: DownloadOptions = {}, sized?: (size: bigint) => void): Promise<void> {
  let info: { fileSize: bigint; chunkSize: bigint };
  try {
    info = await r.fileInfo(dataHash, opts.signal);
  } catch (e) {
    throw noSuchFile(e, dataHash);
  }
  sized?.(info.fileSize);
  const streams = { open: (from: bigint, etag: string | undefined, signal: AbortSignal) => r.stream(dataHash, from, etag, signal) };
  await new RelayedDownload(streams, "the relayer", dataHash, sink, t, opts, info.fileSize, info.chunkSize).run();
}

// noSuchFile is a relayer's 404 for the file with dataHash as the
// NoSuchFileError the direct path throws, and any other failure as it came.
export function noSuchFile(e: unknown, dataHash: Uint8Array): unknown {
  return e instanceof RelayerError && e.status === 404 ? new NoSuchFileError(`no file with data hash ${toHex(dataHash)}`, { cause: e, code: Code.NotFound }) : e;
}

// Streams are where a download's streams come from: the relayer's, or hot
// nodes' on tickets (hot.ts).
export interface Streams {
  // open asks for the file from byte from, against etag, an If-Match, when
  // given.
  open(from: bigint, etag: string | undefined, signal: AbortSignal): Promise<Response>;
  // failed, when given, decides what follows a failed stream
  // (hot-storage-design.md §3.5): err is why it failed; cut, whether it
  // was cut after its answer came rather than refused or unanswered; got,
  // the bytes it brought. Resolving, the rest is asked for again of
  // whatever open asks now; throwing fails the download. Without it, a cut
  // stream resumes as relayer-design.md §6.3 says, and any other failure
  // is final.
  failed?(err: unknown, cut: boolean, got: bigint, signal?: AbortSignal): Promise<void>;
}

// RelayedDownload is one download, from via's streams: the bytes written so
// far, the ETag the first answer named, the leaves of what was written, and
// the chunks last reported done.
export class RelayedDownload {
  private n = 0n;
  private etag: string | undefined;
  private reported = 0;
  private readonly leaves: Leaves;
  private readonly chunks: number;

  constructor(
    private readonly streams: Streams,
    private readonly via: string,
    private readonly dataHash: Uint8Array,
    private readonly sink: Sink,
    private readonly t: Tuning,
    private readonly opts: DownloadOptions,
    private readonly size: bigint,
    chunkSize: bigint,
  ) {
    this.leaves = new Leaves(chunkSize);
    this.chunks = numChunks(size, chunkSize);
  }

  async run(): Promise<void> {
    const { signal } = this.opts;
    let byteAt = Date.now(); // when the last byte, or the first request, came
    for (let cuts = 0; ; cuts++) {
      const before = this.n;
      let cut: unknown;
      let refused: unknown;
      try {
        cut = await this.fetch();
      } catch (e) {
        if (!this.streams.failed) throw e;
        refused = e;
      }
      const got = this.n - before;
      if (got > 0n) {
        byteAt = Date.now();
        cuts = 0;
      }
      if (cut === undefined && refused === undefined) break;
      const cutOff = () => new StorageError(`download of ${toHex(this.dataHash)} through ${this.via}, at byte ${this.n} of ${this.size}: cut`, { cause: cut });
      // Without an ETag a resume could not ask for the same content.
      if (refused === undefined && this.etag === undefined) throw cutOff();
      if (this.streams.failed) {
        await this.streams.failed(refused ?? cut, refused === undefined, got, signal);
        continue;
      }
      const pause = Math.min(this.t.controlPlaneBackoffMs * 2 ** cuts, this.t.controlPlaneMaxBackoffMs);
      if (Date.now() - byteAt + pause > this.t.controlPlaneWaitMs) throw cutOff();
      await sleep(pause, signal);
    }
    const got = this.leaves.sum(this.size);
    if (this.n !== this.size || !equal(got, this.dataHash)) {
      throw new IntegrityError(`${this.via} sent ${this.n} bytes hashing to ${toHex(got)} for the ${this.size}-byte file ${toHex(this.dataHash)}`);
    }
    this.progress(this.chunks);
  }

  // progress reports done chunks of the file's, once each count, as the
  // direct path reports them.
  private progress(done: number): void {
    if (done <= this.reported) return;
    this.reported = done;
    this.opts.onProgress?.({ chunksDone: done, chunks: this.chunks });
  }

  // fetch asks for the rest of the file and writes what comes, answering
  // undefined once the rest came, or why the stream was cut, which a resume
  // may mend. It throws for good on an answer for other content than asked,
  // or declaring or running past the rest of the file, whose extra bytes it
  // never writes, and on a failure of the sink itself.
  private async fetch(): Promise<unknown> {
    const { signal } = this.opts;
    const idle = new AbortController();
    const res = await this.streams.open(this.n, this.etag, signal ? AbortSignal.any([signal, idle.signal]) : idle.signal).catch((e: unknown) => {
      if (this.etag !== undefined && e instanceof RelayerError && e.status === 412) throw new IntegrityError(`resumed against other content than ${this.etag}`, { cause: e });
      throw noSuchFile(e, this.dataHash);
    });
    const reader = res.body!.getReader();
    try {
      const want = this.size - this.n;
      const tag = res.headers.get("etag") || undefined;
      if (res.status !== (this.n === 0n ? 200 : 206)) throw new StorageError(`asked for bytes ${this.n} to ${this.size} of the file, answered HTTP ${res.status}`);
      if (this.etag === undefined) this.etag = tag;
      else if (tag !== this.etag) throw new IntegrityError(`resumed against other content: ETag ${tag}, not ${this.etag}`);
      const declared = res.headers.get("content-length");
      if (declared !== null && BigInt(declared) !== want) throw new StorageError(`the answer declares ${declared} bytes, for the ${want} asked from byte ${this.n}`);
      for (;;) {
        // Only the wait for bytes counts, not the sink's writing between.
        const timer = setTimeout(() => idle.abort(), this.t.relayerBodyIdleMs);
        let step: Awaited<ReturnType<typeof reader.read>>;
        try {
          step = await reader.read();
        } catch (e) {
          signal?.throwIfAborted();
          // Cut after its last byte, the file is whole: nothing is left to ask for.
          if (this.n === this.size) return undefined;
          return idle.signal.aborted ? new StorageError(`silent for ${this.t.relayerBodyIdleMs} ms`) : e;
        } finally {
          clearTimeout(timer);
        }
        if (step.done) return this.n === this.size ? undefined : new StorageError("the stream ended early");
        const b = step.value;
        if (BigInt(b.length) > this.size - this.n) throw new StorageError(`the stream ran past the file's ${this.size} bytes`);
        await this.sink.write(b);
        this.leaves.add(b);
        this.n += BigInt(b.length);
        // The last chunk, maybe short, is reported once the file is checked.
        this.progress(Math.min(this.leaves.done(), this.chunks - 1));
      }
    } finally {
      await reader.cancel().catch(() => {});
    }
  }
}
