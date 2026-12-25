import { dataHashOf, equal, leaf, numChunks, pack, root, toHex } from "./datahash.js";
import { IntegrityError, NotAvailableError, RelayerError, StorageError, UsageError, isRelayerTransient, type ChunkRange, type ProbeFailure } from "./errors.js";
import { labelOf } from "./layout.js";
import { within, type Begun, type Content, type RelayerClient, type Written } from "./relayer.js";
import { sleep } from "./retry.js";
import type { Source } from "./source.js";
import type { Tuning } from "./tuning.js";
import { checkHashed, type UploadOptions, type UploadResult } from "./upload.js";

// uploadRelayed uploads src through the relayer (relayer-design.md §5): it
// learns the chunk size, hashes the file, begins, sends the chunks not yet
// stored in parts, several at once, and completes. Each byte leaves the
// client once: the relayer writes it to every replica. Running a failed
// upload again resumes it, as a direct upload does. The file is for
// opts.owner under opts.label, named in the begin and signed with every
// call. With want, src must hash to it, as uploadFile's must.
export async function uploadRelayed(r: RelayerClient, src: Source, t: Tuning, opts: UploadOptions = {}, want?: Uint8Array): Promise<UploadResult> {
  const { signal } = opts;
  const label = labelOf(opts.label);
  const info = await r.info(signal);
  await r.checkDomain(signal); // before the file is hashed, from the domain info named
  if (src.size > info.maxFileSize) {
    throw new UsageError(`${src.size} bytes is more than the largest file the layout takes, ${info.maxFileSize} bytes`);
  }
  const n = numChunks(src.size, info.chunkSize);
  const leaves: Uint8Array[] = [];
  for (let i = 0; i < n; i++) {
    signal?.throwIfAborted();
    leaves.push(leaf(await src.read(BigInt(i) * info.chunkSize, chunkLength(src.size, info.chunkSize, i))));
  }
  const content: Content = { dataHash: dataHashOf(info.chunkSize, src.size, root(leaves)), fileSize: src.size, ...(opts.owner && { owner: opts.owner }), label };
  checkHashed(content.dataHash, want);
  // A part is whole chunks, at most the relayer's largest part.
  const partChunks = Math.max(1, Math.floor(Math.min(t.relayerPartBytes, info.maxPartBytes) / Number(info.chunkSize)));
  return new RelayedUpload(r, src, t, content, leaves, info.chunkSize, partChunks, opts).run();
}

// RELAYED_HASH_MISMATCH is the failure a relayer's HASH_MISMATCH stands for:
// a replica holds other bytes than the file's at one of its positions. The
// relayer names neither position nor replica.
const RELAYED_HASH_MISMATCH: ProbeFailure = { position: -1n, endpoint: "", state: "DATA", unreachable: false, epochBehind: false, hashMismatch: true };

const chunkLength = (size: bigint, chunkSize: bigint, i: number): number =>
  Number(size - BigInt(i) * chunkSize < chunkSize ? size - BigInt(i) * chunkSize : chunkSize);

// Part is chunks [from, to) to send, and the times sending them failed in a
// way that may pass.
interface Part {
  from: number;
  to: number;
  tries: number;
}

// RelayedUpload is one upload through the relayer: its file and permission
// from the last begin, the chunks known stored, and the moved map, where the
// chunks that could not take their reservation position landed. No RPC says
// which chunk a re-tokened position holds, so the client keeps the map and
// sends it with complete and on every begin after the first (§5.4).
class RelayedUpload {
  private begun!: Begun;
  private begunAt = 0;
  private readonly moved = new Map<number, bigint>();
  private stored: boolean[] = [];
  // Whether a part stored a chunk since the last begin; and when a part
  // first failed since one last stored a chunk, which the wait for parts to
  // store again runs from.
  private progressed = false;
  private failingSince: number | undefined;

  constructor(
    private readonly r: RelayerClient,
    private readonly src: Source,
    private readonly t: Tuning,
    private readonly content: Content,
    private readonly leaves: Uint8Array[],
    private readonly chunkSize: bigint,
    private readonly partChunks: number,
    private readonly opts: UploadOptions,
  ) {}

  async run(): Promise<UploadResult> {
    let missing = (await this.begin(false)).missing;
    // A dedup is content stored before this upload: the first begin's, unless
    // its probe completed the upload. A dedup a later begin answers is this
    // upload completed, by a completion whose answer was lost or a racing
    // call.
    const dedup = this.begun.dedup && !this.begun.completed;
    let completions = 0;
    let stale = 0;
    for (;;) {
      if (this.begun.dedup) return this.result(dedup);
      if (await this.send(missing) === "begin again") {
        // Begins whose permission the relayer refuses before a part stores
        // anything, again and again, are a relayer misconfigured, not its
        // key rotating: give up rather than begin forever.
        stale = this.progressed ? 0 : stale + 1;
        if (stale >= this.t.relayerBeginAttempts) {
          throw new StorageError(`upload of file ${this.begun.fileId}: the relayer refused the write permission of ${stale} begins in a row`);
        }
        missing = (await this.begin(true)).missing;
        continue;
      }
      if (await this.src.grewPastSize()) throw new IntegrityError(`the file grew during the upload: it holds more than the ${this.content.fileSize} bytes hashed`);
      try {
        completions++;
        await this.r.complete(this.content, this.begun.fileId, this.moved, this.opts.signal);
        return this.result(false);
      } catch (e) {
        if (!(e instanceof RelayerError)) throw e;
        switch (e.answer.reason) {
          case "INCOMPLETE": // a replica lacks those chunks: send them, and complete again
            if (completions >= this.t.completeAttempts) throw new NotAvailableError(this.begun.fileId, completions, [], e);
            missing = within(e.answer.missing ?? [], this.leaves.length);
            for (const [from, to] of missing) this.stored.fill(false, from, to);
            continue;
          case "PROBE_UNREACHABLE": // replicas still unreachable or behind after the relayer's wait
            throw new NotAvailableError(this.begun.fileId, completions, [], e);
          case "HASH_MISMATCH": // a replica holds other bytes: final, as a direct completion's
            throw new NotAvailableError(this.begun.fileId, completions, [RELAYED_HASH_MISMATCH], e);
          case "NOT_PENDING": // completed meanwhile: begin answers a dedup, this upload's completion
          case "MOVED_INVALID":
            missing = (await this.begin(true)).missing;
            continue;
        }
        throw e;
      }
    }
  }

  // begin begins the upload, or again to resume it with the moved map:
  // after a stale permission, after relayerRebeginMs, which keeps the
  // pending file alive at the layout (§5.6), and when the relayer could not
  // complete it. A moved map the relayer refuses names positions not issued
  // to the file, a pending file GC reclaimed say: the begin is made again
  // without it, and the chunks it named are written again (§5.4).
  private async begin(resume: boolean): Promise<Begun> {
    const { signal } = this.opts;
    let b: Begun;
    try {
      b = await this.r.begin(this.content, pack(this.leaves), resume, this.moved, signal);
    } catch (e) {
      if (!(e instanceof RelayerError && e.answer.reason === "MOVED_INVALID" && this.moved.size > 0)) throw e;
      this.moved.clear();
      b = await this.r.begin(this.content, pack(this.leaves), true, this.moved, signal);
    }
    if (b.chunkSize !== this.chunkSize) throw new StorageError(`the relayer cut at ${b.chunkSize} bytes after /v1/info reported ${this.chunkSize}`);
    this.begun = b;
    this.begunAt = Date.now();
    this.progressed = false;
    this.stored = new Array<boolean>(this.leaves.length).fill(true);
    for (const [from, to] of b.missing) this.stored.fill(false, from, to);
    if (!b.dedup && this.stored.some(Boolean)) this.progress();
    return b;
  }

  // send sends the chunks of missing in parts, relayerPartsInFlight at once.
  // A part that ended early is sent again for the chunks it did not store,
  // after a pause, while that may pass, for up to controlPlaneWaitMs from the
  // first failure since a part last stored a chunk. It answers "begin again"
  // once a part was refused for a stale permission or a completed upload, or
  // the upload has run relayerRebeginMs since it began: the parts in flight
  // finish, and no more start. A refusal for good ends the parts in flight,
  // and is thrown.
  private async send(missing: ChunkRange[]): Promise<"sent" | "begin again"> {
    const queue: Part[] = [];
    for (const [from, to] of missing) {
      for (let i = from; i < to; i += this.partChunks) queue.push({ from: i, to: Math.min(to, i + this.partChunks), tries: 0 });
    }
    const failed = new AbortController();
    const signal = this.opts.signal ? AbortSignal.any([this.opts.signal, failed.signal]) : failed.signal;
    let again = false;
    let failure: unknown;
    this.failingSince = undefined;
    const worker = async () => {
      for (let p = queue.shift(); p && !again && !signal.aborted; p = queue.shift()) {
        if (Date.now() - this.begunAt >= this.t.relayerRebeginMs) {
          again = true;
          return;
        }
        try {
          const left = await this.part(p, signal);
          if (left === "begin again") again = true;
          else queue.unshift(...left);
        } catch (e) {
          failure ??= e;
          failed.abort(e);
        }
      }
    };
    await Promise.all(Array.from({ length: this.t.relayerPartsInFlight }, worker));
    if (failure !== undefined) throw failure;
    return again ? "begin again" : "sent";
  }

  // part sends part p, its chunks each checked against its leaf first, and
  // answers the parts left to send of it: none once every chunk is stored,
  // or after a failure that may pass, the chunks it did not store.
  private async part(p: Part, signal: AbortSignal): Promise<Part[] | "begin again"> {
    const offset = BigInt(p.from) * this.chunkSize;
    const end = BigInt(p.to) * this.chunkSize < this.content.fileSize ? BigInt(p.to) * this.chunkSize : this.content.fileSize;
    const bytes = await this.src.read(offset, Number(end - offset));
    for (let i = p.from; i < p.to; i++) {
      const at = Number(BigInt(i) * this.chunkSize - offset);
      // Positions are written once: bytes other than those hashed could
      // never complete the file.
      if (!equal(leaf(bytes.subarray(at, at + chunkLength(this.content.fileSize, this.chunkSize, i))), this.leaves[i]!)) {
        throw new IntegrityError(`chunk ${i} changed since it was hashed: the file was modified during the upload`);
      }
    }
    try {
      this.record(await this.r.part(this.content, this.begun.fileId, p.from, this.begun.capability, bytes, signal));
      return [];
    } catch (e) {
      if (!(e instanceof RelayerError)) throw e;
      this.record({ stored: e.answer.stored ?? [], moved: e.answer.moved ?? new Map() });
      if (e.answer.reason === "CAPABILITY_STALE" || e.answer.reason === "NOT_PENDING") return "begin again";
      const pause = Math.max(e.retryAfterMs, Math.min(this.t.controlPlaneBackoffMs * 2 ** p.tries, this.t.controlPlaneMaxBackoffMs));
      // The wait runs from the failure, not the last store: a part may have
      // been sending for longer than the wait before its connection dropped.
      this.failingSince ??= Date.now();
      if (!isRelayerTransient(e) || Date.now() + pause - this.failingSince > this.t.controlPlaneWaitMs) throw e;
      await sleep(pause, signal);
      const left: Part[] = [];
      for (let i = p.from; i < p.to; i++) {
        if (this.stored[i]) continue;
        const last = left[left.length - 1];
        if (last && last.to === i) last.to++;
        else left.push({ from: i, to: i + 1, tries: p.tries + 1 });
      }
      return left;
    }
  }

  // record takes what a part committed: each chunk stored, and where it is,
  // moved or at its reservation position again.
  private record(w: Written): void {
    let more = false;
    for (const [from, to] of within(w.stored, this.leaves.length)) {
      for (let i = from; i < to; i++) {
        more ||= !this.stored[i];
        this.stored[i] = true;
        const pos = w.moved.get(i);
        if (pos === undefined) this.moved.delete(i);
        else this.moved.set(i, pos);
      }
    }
    if (more) {
      this.progressed = true;
      this.failingSince = undefined;
      this.progress();
    }
  }

  private progress(): void {
    this.opts.onProgress?.({ fileId: this.begun.fileId, chunksDone: this.stored.filter(Boolean).length, chunks: this.leaves.length });
  }

  private result(dedup: boolean): UploadResult {
    return { fileId: this.begun.fileId, dataHash: toHex(this.content.dataHash), dedup };
  }
}
