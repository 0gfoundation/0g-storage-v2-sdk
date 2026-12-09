import { readFile } from "node:fs/promises";
import type { Writable } from "node:stream";
import { ZeroAddress, getAddress, isAddress } from "ethers";
import { parseLayoutAddress } from "./address.js";
import { USER_CERT_CONTEXT, LAYOUT_PROVIDER_ID, addressOf, mintIdentity, parseUserKey } from "./auth/binding.js";
import { Cooldown } from "./cooldown.js";
import { fromHex, numChunks, toHex } from "./datahash.js";
import { downloadByHash, downloadToPath, downloadToStream, intoPath, streamSink, type DownloadOptions, type Sink } from "./download.js";
import type { Env } from "./env.js";
import { Code, NoSuchFileError, RelayerError, StorageError, UsageError, codeOf, isTransient, publicError } from "./errors.js";
import { FileStatus } from "./gen/layout/v1/layout_pb.js";
import { MAX_LIST_LIMIT, Placement, nodesOf } from "./layout.js";
import { deleteObject, downloadObject, uploadObject, type Files, type ObjectDeletion, type ObjectResult } from "./objects.js";
import { uploadRelayed } from "./relayed.js";
import { downloadHot } from "./hot.js";
import { downloadRelayed } from "./relayeddownload.js";
import { RelayerClient, relayerURL } from "./relayer.js";
import { pricesOf, standingOf, type Prices, type Standing } from "./standing.js";
import { retryControlPlane } from "./retry.js";
import { openSource, type UploadSource } from "./source.js";
import { GrpcNodeTransport, dialLayout, type TransportSecurity } from "./transport.js";
import { DEFAULT_TUNING, type Tuning } from "./tuning.js";
import { uploadFile, type UploadOptions, type UploadResult } from "./upload.js";

// The testnet the SDK reaches unless told otherwise, as the Go client's
// defaults name it: through its relayer while the layout is left at its own
// (relayerOf).
export const TESTNET = Object.freeze({
  layout: "galileo-storage-v2-layout.0g.ai",
  serviceAddress: "0x829827341a449f9B23356fC5627747C756C20616",
  chainId: 16602,
  storagePayouts: "0xcc1C3838D7E0DD987780fff7f28EAC7c70C5489b",
  relayer: "https://galileo-storage-v2-relayer.0g.ai",
  // The account service registerKey registers with, and the console where
  // accounts and keys are managed.
  accountService: "https://galileo-account-server.0g.ai",
  console: "https://galileo-account.0g.ai",
});

// relayerOf is the relayer a client connects through: options.relayer as
// given, or else the testnet's while the layout is left at the testnet's
// too, so that a client pointed at another deployment never sends its
// requests to the testnet's relayer; empty, the direct path.
export function relayerOf(options: ConnectOptions): string {
  return options.relayer ?? (options.layout === undefined ? TESTNET.relayer : "");
}

export interface ConnectOptions {
  // The user's secp256k1 private key: hex, or the path of a file holding it.
  // upload, delete and balance() need it.
  userKey?: string;
  // The layout's address (host, host:port, https://host or https://host:port)
  // and its on-chain identity, which its certificate must be bound to.
  layout?: string;
  serviceAddress?: string;
  // The chain's id and StoragePayouts, the deployment's anchor, make the
  // domain a relayed request is signed under.
  chainId?: number;
  storagePayouts?: string;
  // The relayer (https://, or http:// for a loopback host): uploads,
  // downloads and deletes then go through it, an upload's bytes sent once,
  // and listFiles asks it; fileStatus stays direct. Empty: the direct path.
  // The default is the testnet's while layout is unset; with another
  // layout, none.
  relayer?: string;
  // Plaintext HTTP/2 to the layout and nodes, no identity checked: local
  // development only. userKey is then ignored for transport, with a warning.
  insecureTransport?: boolean;
  // A node call is given rpcTimeoutMs plus its payload at minTransferRate
  // bytes per second; a node a read could not reach is asked last for
  // unreachableCooldownMs.
  rpcTimeoutMs?: number;
  minTransferRate?: number;
  unreachableCooldownMs?: number;
  // The 0G account console, which balance() names as where to top up an
  // account stopped for funds. The default is the testnet's while layout is
  // unset; with another layout, none.
  console?: string;
}

export interface FileInfo {
  status: "PENDING" | "AVAILABLE";
  size: bigint;
  chunks: number;
  // The files holding the content: a lookup by hash lists up to four, a
  // lookup by id the one.
  fileIds: bigint[];
  dataHash: string;
}

export interface Deletion {
  fileId: bigint;
  deletedAt: Date;
  // false: an earlier delete, reported again.
  deletedNow: boolean;
  // Positions not yet erased from every node; 0 once erased from all.
  erasing: bigint;
}

// Balance is the key's standing (storage-accounts-design.md §13): the
// account service's ids it resolves to, its verdict and what its budgets
// alone leave. prices are the prices in effect, from the relayer or the
// layout, whichever answered the standing. topUp is the console where the
// account is topped up, when it is stopped for funds and the client knows
// the console.
export interface Balance extends Standing {
  prices: Prices;
  topUp?: string;
}

export interface ListedFile {
  fileId: bigint;
  dataHash: string;
  size: bigint;
  // When the layout found every copy stored, to the second.
  availableAt: Date;
}

// Listing is a page of a user's files, newest first. next, present while
// more may follow, is the next page's before.
export interface Listing {
  files: ListedFile[];
  next?: bigint;
}

// UploadObjectOptions tunes uploadObject.
export interface UploadObjectOptions {
  // The piece size: absent, the largest the layout takes (4 GiB at 1 MiB
  // chunks); a smaller one, the chunk size times a power of two, for tests.
  pieceSize?: bigint;
  signal?: AbortSignal;
}

export interface ListOptions {
  // At most limit files, 1 to 1000; 100 when absent.
  limit?: number;
  // Only the files below this id: the previous page's next.
  before?: bigint;
  signal?: AbortSignal;
}

// Parts are what a client is made of; tests make one over fakes. relayer,
// when set, carries uploads, deletes and listings; console is where
// balance() sends an account stopped for funds.
export interface Parts {
  env: Env;
  key: Uint8Array | undefined;
  relayer?: RelayerClient;
  console?: string;
  close: () => Promise<void>;
}

// StorageClient uploads, downloads and deletes files and reads the standing
// of the key's account, as the Go client does. It keeps its node connections from one
// file to the next; make one per process and close it at the end.
export class StorageClient {
  private readonly closing = new AbortController();
  private readonly user: string | undefined;

  private constructor(private readonly parts: Parts) {
    this.user = parts.key && addressOf(parts.key);
  }

  static async connect(options: ConnectOptions = {}): Promise<StorageClient> {
    const tuning: Tuning = {
      ...DEFAULT_TUNING,
      ...(options.rpcTimeoutMs !== undefined && { rpcTimeoutMs: options.rpcTimeoutMs }),
      ...(options.minTransferRate !== undefined && { minTransferRate: options.minTransferRate }),
      ...(options.unreachableCooldownMs !== undefined && { unreachableCooldownMs: options.unreachableCooldownMs }),
    };
    if (!(tuning.rpcTimeoutMs > 0 && tuning.minTransferRate > 0 && tuning.unreachableCooldownMs >= 0)) {
      throw new UsageError("rpcTimeoutMs and minTransferRate must be positive, unreachableCooldownMs not negative");
    }
    const key = options.userKey === undefined ? undefined : await readUserKey(options.userKey);
    let security: TransportSecurity;
    if (options.insecureTransport) {
      if (key) process.emitWarning("userKey is ignored with insecureTransport: there is no TLS to carry the binding, so the caller is anonymous");
      security = { insecure: true };
    } else {
      security = { insecure: false, identity: key && mintIdentity(USER_CERT_CONTEXT, LAYOUT_PROVIDER_ID, key) };
    }
    const relayerOption = relayerOf(options);
    let relayer: RelayerClient | undefined;
    if (relayerOption !== "") {
      const chainId = options.chainId ?? TESTNET.chainId;
      if (!(Number.isSafeInteger(chainId) && chainId > 0)) throw new UsageError(`chainId must be a positive whole number, got ${chainId}`);
      const storagePayouts = options.storagePayouts ?? TESTNET.storagePayouts;
      if (!isAddress(storagePayouts)) throw new UsageError(`storagePayouts ${JSON.stringify(storagePayouts)} is not an address`);
      if (getAddress(storagePayouts) === ZeroAddress) throw new UsageError("no StoragePayouts address: pass storagePayouts");
      relayer = new RelayerClient(relayerURL(relayerOption), { chainId: BigInt(chainId), verifyingContract: storagePayouts }, key, tuning);
    }
    const layout = dialLayout(parseLayoutAddress(options.layout ?? TESTNET.layout), security, options.serviceAddress ?? TESTNET.serviceAddress, tuning);
    const transport = new GrpcNodeTransport(security, tuning);
    const cooldown = new Cooldown(tuning.unreachableCooldownMs);
    const placement = new Placement(layout.client, (l) => {
      const nodes = nodesOf(l);
      transport.prune(l.epoch, nodes);
      cooldown.prune(nodes);
    });
    const topUpAt = options.console ?? (options.layout === undefined ? TESTNET.console : undefined);
    return new StorageClient({
      env: { layout: layout.client, placement, transport, cooldown, tuning },
      key,
      ...(relayer && { relayer }),
      ...(topUpAt && { console: topUpAt }),
      close: async () => {
        await transport.close();
        layout.close();
        await relayer?.close();
      },
    });
  }

  // fromParts makes a client over parts already made; for tests.
  static fromParts(parts: Parts): StorageClient {
    return new StorageClient(parts);
  }

  // upload stores src for the user: a path, bytes, an open file or a stream
  // (spooled to a temporary file first, since an upload reads its source
  // twice). Uploading the same content again is a dedup: nothing is written.
  // Running a failed upload again resumes it. Through a relayer, each byte
  // is sent once, and the relayer writes it to every replica.
  async upload(src: UploadSource, opts: UploadOptions = {}): Promise<UploadResult> {
    return this.run("upload", opts.signal, async (signal) => {
      const user = this.requireUser("upload");
      const source = await openSource(src, signal);
      try {
        const { relayer, env } = this.parts;
        return relayer
          ? await uploadRelayed(relayer, source, env.tuning, { ...opts, signal })
          : await uploadFile(env, user, source, { ...opts, signal });
      } finally {
        await source.close();
      }
    });
  }

  // download fetches the file with dataHash from any copy, every chunk
  // checked; through a relayer, as it streams the file, the whole checked
  // against dataHash once it has arrived; with hot, from hot nodes through
  // the relayer, billed per byte to the key's account (downloadHot). To a path, it
  // writes a temporary file beside it and renames it once complete; to a
  // stream, it writes in order and leaves it open, and a failed download
  // may have written bytes the caller must discard.
  async download(dataHash: string | Uint8Array, dest: string | Writable, opts: DownloadOptions = {}): Promise<void> {
    return this.run("download", opts.signal, (signal) => {
      const h = typeof dataHash === "string" ? fromHex(dataHash) : dataHash;
      const { env, relayer } = this.parts;
      if (opts.hot) {
        const r = this.hotRelayer("a hot download");
        const fill = (sink: Sink) => downloadHot(r, h, sink, env.tuning, { ...opts, signal });
        return typeof dest === "string" ? intoPath(dest, fill) : fill(streamSink(dest, signal));
      }
      if (relayer) {
        const fill = (sink: Sink) => downloadRelayed(relayer, h, sink, env.tuning, { ...opts, signal });
        return typeof dest === "string" ? intoPath(dest, fill) : fill(streamSink(dest, signal));
      }
      return typeof dest === "string"
        ? downloadToPath(env, h, dest, { ...opts, signal })
        : downloadToStream(env, h, dest, { ...opts, signal });
    });
  }

  // fileStatus looks a file up by its data hash (only AVAILABLE copies are
  // listed) or by its id (which also shows a PENDING upload).
  async fileStatus(target: string | Uint8Array | { fileId: bigint }): Promise<FileInfo> {
    return this.run("file status", undefined, async (signal) => {
      const { layout, tuning } = this.parts.env;
      const opts = { signal };
      if (typeof target === "object" && "fileId" in target) {
        const f = await retryControlPlane(tuning, isTransient, () => layout.getFile({ fileId: target.fileId }, opts), signal);
        return {
          status: f.status === FileStatus.AVAILABLE ? "AVAILABLE" : "PENDING",
          size: f.fileSize,
          chunks: f.chunkHashes.length / 32,
          fileIds: [target.fileId],
          dataHash: toHex(f.dataHash),
        };
      }
      const h = typeof target === "string" ? fromHex(target) : target;
      const f = await retryControlPlane(tuning, isTransient, () => layout.getFileByHash({ dataHash: h }, opts), signal);
      return { status: "AVAILABLE", size: f.fileSize, chunks: numChunks(f.fileSize, f.chunkSize), fileIds: f.copies.map((c) => c.fileId), dataHash: toHex(h) };
    });
  }

  // delete deletes the user's own file with dataHash: from then on it is not
  // found and not billed, and its copies are erased from the nodes over the
  // next GC cycles. Another user's file with the same content is untouched.
  // Called again it reports how far the erasure has got.
  async delete(dataHash: string | Uint8Array): Promise<Deletion> {
    return this.run("delete", undefined, (signal) => {
      const user = this.requireUser("delete");
      return this.deleteOwn(user, typeof dataHash === "string" ? fromHex(dataHash) : dataHash, signal);
    });
  }

  // uploadObject stores src for the user as an object (relayer-design.md
  // §7.4): ordinary files, its pieces, and one more, its piece list, which
  // names them, whose data hash is the object id. It is how anything bigger
  // than one file is stored, up to 40 TiB. Each piece is uploaded as upload
  // uploads a file, through the relayer when there is one; a source that
  // changed since it was hashed fails naming the piece, before that piece is
  // sent. Running a failed upload again resumes it: the files stored dedup.
  async uploadObject(src: UploadSource, opts: UploadObjectOptions = {}): Promise<ObjectResult> {
    return this.run("upload object", opts.signal, async (signal) => {
      const user = this.requireUser("uploadObject");
      const source = await openSource(src, signal);
      try {
        return await uploadObject(this.files(user), source, opts.pieceSize, signal);
      } finally {
        await source.close();
      }
    });
  }

  // downloadObject fetches the object objectId, its list and each piece read
  // and checked as download reads a file, with hot each from hot nodes on a
  // ticket of its own, and writes it to dest as download writes a file. A
  // piece not stored fails naming it.
  async downloadObject(objectId: string | Uint8Array, dest: string | Writable, opts: { signal?: AbortSignal; hot?: boolean } = {}): Promise<void> {
    return this.run("download object", opts.signal, (signal) => {
      const id = typeof objectId === "string" ? fromHex(objectId) : objectId;
      const files = this.files(this.user, opts.hot ? this.hotRelayer("a hot download") : undefined);
      return typeof dest === "string"
        ? intoPath(dest, (sink) => downloadObject(files, id, sink, signal))
        : downloadObject(files, id, streamSink(dest, signal), signal);
    });
  }

  // deleteObject deletes the user's object objectId: every piece, then its
  // list, each as delete deletes a file. A failure leaves the list, and
  // running it again finishes it; run again once done, it reports the list's
  // earlier delete.
  async deleteObject(objectId: string | Uint8Array): Promise<ObjectDeletion> {
    return this.run("delete object", undefined, (signal) => {
      const user = this.requireUser("deleteObject");
      return deleteObject(this.files(user), typeof objectId === "string" ? fromHex(objectId) : objectId, signal);
    });
  }

  // listFiles lists the available files of the user's key's account,
  // whichever of its keys uploaded them, newest first, a page at a time
  // (storage-accounts-design.md §7). The listing shows an account, so it
  // needs the key, which signs the relayer's request or binds the layout
  // connection. Pending uploads, KV records and deleted files are left out.
  // A file's id grows with its submission, so the first file of the first
  // page is the latest stored.
  async listFiles(opts: ListOptions = {}): Promise<Listing> {
    return this.run("list files", opts.signal, async (signal) => {
      const user = this.requireUser("listFiles");
      const { limit, before } = opts;
      if (limit !== undefined && !(Number.isInteger(limit) && limit >= 1 && limit <= MAX_LIST_LIMIT)) {
        throw new UsageError(`limit must be a whole number from 1 to ${MAX_LIST_LIMIT}, got ${limit}`);
      }
      if (before !== undefined && before <= 0n) throw new UsageError(`before must be a file id, the previous page's next; got ${before}`);
      if (this.parts.relayer) return this.parts.relayer.listFiles(limit, before, signal);
      const { layout, tuning } = this.parts.env;
      const r = await retryControlPlane(tuning, isTransient, () => layout.listFiles({ user, limit: limit ?? 0, beforeFileId: before ?? 0n }, { signal }), signal);
      return {
        files: r.files.map((f) => ({ fileId: f.fileId, dataHash: toHex(f.dataHash), size: f.fileSize, availableAt: new Date(Number(f.availableAt) * 1000) })),
        ...(r.nextBeforeFileId > 0n && { next: r.nextBeforeFileId }),
      };
    });
  }

  // balance is the standing of the user's key's account: through the
  // relayer when there is one, signed with the key; else the layout's, over
  // the connection the key binds; with the prices in effect from the same,
  // the two asked together. Stopped for funds, it names the console to top
  // up at.
  async balance(opts: { signal?: AbortSignal } = {}): Promise<Balance> {
    return this.run("balance", opts.signal, async (signal) => {
      const user = this.requireUser("balance");
      const b = this.parts.relayer ? await this.relayerBalance(this.parts.relayer, signal) : await this.layoutBalance(user, signal);
      if (b.verdict === "stop" && b.reason === "no_funds" && this.parts.console) b.topUp = this.parts.console;
      return b;
    });
  }

  // close closes the client's connections and fails its operations still
  // running; a later call fails at once.
  async close(): Promise<void> {
    if (this.closing.signal.aborted) return;
    this.closing.abort(new StorageError("the client is closed"));
    await this.parts.close();
  }

  // layoutBalance is user's standing and the prices, from the layout, read
  // together.
  private async layoutBalance(user: string, signal: AbortSignal): Promise<Balance> {
    const { layout, tuning } = this.parts.env;
    const [s, p] = await together(signal,
      (sig) => retryControlPlane(tuning, isTransient, () => layout.getStanding({ user }, { signal: sig }), sig),
      (sig) => retryControlPlane(tuning, isTransient, () => layout.getPrices({}, { signal: sig }), sig));
    return { ...standingOf(s), prices: pricesOf(p) };
  }

  // relayerBalance is the key's signed standing and the prices, from
  // relayer, read together.
  private async relayerBalance(relayer: RelayerClient, signal: AbortSignal): Promise<Balance> {
    const [s, prices] = await together(signal, (sig) => relayer.standing(sig), (sig) => relayer.prices(sig));
    return { ...s, prices };
  }

  // deleteOwn deletes user's file with dataHash, through the relayer when
  // there is one: a NoSuchFileError when the user has none, nor a recent
  // deletion of one.
  private async deleteOwn(user: string, h: Uint8Array, signal: AbortSignal | undefined): Promise<Deletion> {
    const { env, relayer } = this.parts;
    try {
      if (relayer) return await relayer.delete(h, signal);
      const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.deleteFile({ user, dataHash: h }, signal ? { signal } : {}), signal);
      return { fileId: r.fileId, deletedAt: new Date(Number(r.deletedAt) * 1000), deletedNow: r.deletedNow, erasing: r.erasing };
    } catch (e) {
      if (codeOf(e) === Code.NotFound || (e instanceof RelayerError && e.status === 404)) {
        throw new NoSuchFileError(`delete: no file of ${user} with data hash ${toHex(h)}`, { cause: e, code: Code.NotFound });
      }
      throw e;
    }
  }

  // files are user's files, as an object is stored on them: uploaded, read
  // and deleted through the relayer when there is one, directly otherwise,
  // and read from hot nodes through hot when given. Through a relayer, the
  // limits come from its /v1/info, its signing domain checked before the
  // object is hashed.
  private files(user: string | undefined, hot?: RelayerClient): Files {
    const { env, relayer } = this.parts;
    return {
      limits: async (signal) => {
        if (relayer) {
          const info = await relayer.info(signal);
          await relayer.checkDomain(signal);
          return { chunkSize: info.chunkSize, maxFileSize: info.maxFileSize };
        }
        const l = await retryControlPlane(env.tuning, isTransient, () => env.placement.refresh(signal), signal);
        return { chunkSize: l.chunkSize, maxFileSize: l.maxFileSize };
      },
      upload: async (src, dataHash, signal) => {
        const opts = signal ? { signal } : {};
        if (relayer) await uploadRelayed(relayer, src, env.tuning, opts, dataHash);
        else await uploadFile(env, user!, src, opts, dataHash);
      },
      download: async (dataHash, sink, sized, signal) => {
        if (hot) return downloadHot(hot, dataHash, sink, env.tuning, signal ? { signal } : {}, sized);
        if (relayer) return downloadRelayed(relayer, dataHash, sink, env.tuning, signal ? { signal } : {}, sized);
        try {
          await downloadByHash(env, dataHash, sink, signal ? { signal } : {}, sized);
        } catch (e) {
          if (codeOf(e) === Code.NotFound) throw new NoSuchFileError(`no file with data hash ${toHex(dataHash)}`, { cause: e, code: Code.NotFound });
          throw e;
        }
      },
      delete: async (dataHash, signal) => {
        try {
          return await this.deleteOwn(user!, dataHash, signal);
        } catch (e) {
          if (e instanceof NoSuchFileError) return undefined;
          throw e;
        }
      },
    };
  }

  // hotRelayer is the relayer a hot download goes through, which needs
  // userKey to sign its tickets.
  private hotRelayer(op: string): RelayerClient {
    this.requireUser(op);
    if (!this.parts.relayer) throw new UsageError(`${op} goes through a relayer, which signs its tickets: set relayer`);
    return this.parts.relayer;
  }

  private requireUser(op: string): string {
    if (!this.user) throw new UsageError(`${op} needs userKey`);
    return this.user;
  }

  // run runs op under the caller's signal and the client's own, and throws
  // what it fails with as the SDK's errors.
  private async run<T>(op: string, signal: AbortSignal | undefined, f: (signal: AbortSignal) => Promise<T>): Promise<T> {
    this.closing.signal.throwIfAborted();
    const sig = signal ? AbortSignal.any([signal, this.closing.signal]) : this.closing.signal;
    try {
      return await f(sig);
    } catch (e) {
      throw publicError(e, op);
    }
  }
}

// readUserKey reads userKey: hex itself, or the path of a file holding it.
async function readUserKey(userKey: string): Promise<Uint8Array> {
  if (/^(0x)?[0-9a-fA-F]{64}$/.test(userKey.trim())) return parseUserKey(userKey);
  let text: string;
  try {
    text = await readFile(userKey, "utf8");
  } catch (e) {
    throw new UsageError(`userKey: ${(e as Error).message}`, { cause: e });
  }
  return parseUserKey(text);
}

// together makes the reads a and b at once and answers both. The first to
// fail ends the other, which would otherwise retry, for up to
// controlPlaneWaitMs, for an answer nothing awaits.
async function together<A, B>(signal: AbortSignal, a: (sig: AbortSignal) => Promise<A>, b: (sig: AbortSignal) => Promise<B>): Promise<[A, B]> {
  const failed = new AbortController();
  const sig = AbortSignal.any([signal, failed.signal]);
  const ending = <T>(p: Promise<T>) => p.catch((e: unknown) => {
    failed.abort(e);
    throw e;
  });
  return Promise.all([ending(a(sig)), ending(b(sig))]);
}
