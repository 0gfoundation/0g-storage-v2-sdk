import { readFile } from "node:fs/promises";
import type { Writable } from "node:stream";
import { ZeroAddress, getAddress, isAddress } from "ethers";
import { parseLayoutAddress } from "./address.js";
import { USER_CERT_CONTEXT, LAYOUT_PROVIDER_ID, addressOf, mintIdentity, parseUserKey } from "./auth/binding.js";
import { WriteCooldown } from "./cooldown.js";
import { fromHex, numChunks, toHex, unpack } from "./datahash.js";
import { intoPath, streamSink, type DownloadOptions, type Sink } from "./sink.js";
import type { Env } from "./env.js";
import { Code, NoSuchFileError, StorageError, UsageError, codeOf, isRelayerNotFound, isTransient, publicError } from "./errors.js";
import { FileStatus, OwnerState, type ListUploadsResponse } from "./gen/layout/v1/layout_pb.js";
import { MAX_LIST_LIMIT, Placement, labelOf, nodesOf, type Label } from "./layout.js";
import { deleteObject, downloadObject, uploadObject, type Files, type ObjectDeletion, type ObjectResult } from "./objects.js";
import { uploadRelayed } from "./relayed.js";
import { downloadHot, type Access } from "./hot.js";
import { MAX_GRANT_LIFE_SECS, READERS_PAY, encodeGrant, isAccountId, parsePayer, payerText, signGrant, type Payer } from "./relayauth.js";
import { RelayerClient, relayerURL, type Visibility } from "./relayer.js";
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

// DEFAULT_SHARE_EXPIRES_IN_SECS is how long a share's grant lasts unless
// told otherwise: a day (private-reads-design.md §12.1).
export const DEFAULT_SHARE_EXPIRES_IN_SECS = 86_400;

export interface ConnectOptions {
  // The user's secp256k1 private key: hex, or the path of a file holding it.
  // upload, delete, listFiles and balance() need it; without it a download
  // is anonymous, reading public files and links alone
  // (private-reads-design.md §12.1).
  userKey?: string;
  // The layout's address (host, host:port, https://host or https://host:port)
  // and its on-chain identity, which its certificate must be bound to.
  layout?: string;
  serviceAddress?: string;
  // The chain's id and StoragePayouts, the deployment's anchor, make the
  // domain a relayed request is signed under.
  chainId?: number;
  storagePayouts?: string;
  // The relayer (https://, or http:// for a loopback host): every download
  // reads hot nodes through it; uploads and deletes then go through it too,
  // an upload's bytes sent once, and listFiles asks it; fileStatus stays
  // direct. Empty: the direct path, which uploads, deletes and looks files
  // up, but downloads nothing.
  // The default is the testnet's while layout is unset; with another
  // layout, none.
  relayer?: string;
  // Plaintext HTTP/2 to the layout and nodes, no identity checked: local
  // development only. userKey is then ignored for transport, with a warning.
  insecureTransport?: boolean;
  // A node call is given rpcTimeoutMs plus its payload at minTransferRate
  // bytes per second; a node a direct upload gave up on is skipped for
  // unreachableCooldownMs, once by each chunk whose chain holds it. 0 turns
  // it off.
  rpcTimeoutMs?: number;
  minTransferRate?: number;
  unreachableCooldownMs?: number;
  // How long a share's grant lasts when share is not told: whole seconds,
  // from 1 to 604800 (7 days, MAX_GRANT_LIFE_SECS, the most any deployment
  // admits); DEFAULT_SHARE_EXPIRES_IN_SECS when absent.
  shareExpiresInSecs?: number;
  // The 0G account console, which balance() names as where to top up an
  // account stopped for funds. The default is the testnet's while layout is
  // unset; with another layout, none.
  console?: string;
}

export interface FileInfo {
  status: "PENDING" | "AVAILABLE";
  size: bigint;
  chunks: number;
  // The account's own file holding the content, by hash or by id.
  fileIds: bigint[];
  dataHash: string;
  // A lookup by id only, to the second on the layout's clock: when the
  // upload began, and when the layout found every copy stored (absent while
  // PENDING).
  submittedAt?: Date;
  availableAt?: Date;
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
// account service's ids it resolves to, its verdict, what its budgets alone
// leave, from when an unpaid account's data may be erased, and whether an
// email is bound. prices are the prices in effect, from the relayer or the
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
  // Whether anyone may download it, and whether as an object's list, which
  // opens its pieces too (private-reads-design.md §5.1).
  public: boolean;
  object: boolean;
  // The account that pays for a public file's downloads, "" when each
  // reader pays for its own (paid-by-design.md §2), and for a private file.
  paidBy: string;
}

// PublishOptions says who pays for a public file's downloads
// (paid-by-design.md §1): "owner", the file's account, for them all; another
// account, for them all, by its agreement, as its payForDownloads answered
// it; left out, each reader for its own, so each must be signed, and an
// unsigned one, a plain link's among them, is refused READER_PAYS.
export interface PublishOptions {
  paidBy?: string;
}

// Published is a file's visibility after setPublic or publishObject
// (private-reads-design.md §5.2), and, while it is public, an account pays
// for its downloads and the client has a relayer, its public link: the
// relayer's link route naming the file's account as the owner, so its
// readers read that account's copy (§8.2). A file whose readers pay has no
// link, since a plain one is refused; the direct path answers none, since a
// link names a relayer.
export interface Published extends Visibility {
  url?: string;
}

// LinksEnded is a file's grant cutoff after endLinks
// (private-reads-design.md §6.4): every grant signed at or before it, to the
// second, reads nothing more of the file.
export interface LinksEnded {
  fileId: bigint;
  grantsCutoff: Date;
}

// Link is a read grant and the link that carries it
// (private-reads-design.md §6.1, §8.2): whoever holds either downloads the
// file, or the object, until expiresAt, billed to the signer's account. grant
// is its 152-character encoding; url the relayer's link route for the file,
// carrying it, which a browser element's src may take.
export interface Link {
  grant: string;
  url: string;
  expiresAt: Date;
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
  // public publishes the object once it is stored (publishObject), its
  // downloads paid for by paidBy (PublishOptions).
  public?: boolean;
  paidBy?: "owner";
}

export interface ListOptions {
  // At most limit files, 1 to 1000; 100 when absent.
  limit?: number;
  // Only the files below this id: the previous page's next.
  before?: bigint;
  signal?: AbortSignal;
}

// UploadGrant is an upload grant the key's account made: the keys of the
// grantee account, by its id, may upload files under label (empty for
// none) that the account owns and pays for, admitted on its gates, at most
// dailyByteCap bytes a UTC day (0n: uncapped). createdAt is when it was
// first made, to the second; usedToday the bytes admitted under it on
// today's UTC day, which only listUploadGrants reports.
export interface UploadGrant {
  grantee: string;
  label: Uint8Array;
  dailyByteCap: bigint;
  createdAt: Date;
  usedToday: bigint;
}

// LogReaderGrant is a log reader an account made (kv-replay design S6):
// the keys of the reader account, each with storage.read, may list, settle
// and read through hot nodes the account's uploads under label, the reads
// billed to the account. createdAt is when it was first made, to the
// second.
export interface LogReaderGrant {
  reader: string;
  label: Uint8Array;
  createdAt: Date;
}

// ListUploadsOptions names a page of listUploads: an account's uploads
// under label, 1 to 32 bytes, from position from (0n when absent), at most
// limit of them (absent or 0: the layout's page). owner is the account,
// absent for the key's own: a key names an owner that made the key's
// account its log reader of label (kv-replay design S6), only on the direct
// path, as a relayed listing's statement names none. Another owner is a
// RefusedError, NOT_A_LOG_READER.
export interface ListUploadsOptions {
  owner?: string;
  label: Label;
  from?: bigint;
  limit?: number;
  signal?: AbortSignal;
}

// UploadListing is one page of an account's uploads of one label, in
// first-position order (kv-replay-design.md §4 S4). Every upload of the
// account below completeThrough has committed: a reader advances only to
// it, and a position below it with no row is a hole. state is the
// account's, read after the rows: a closing or erasing account lists none.
// erasedThrough is the sequencer's next position when the account's latest
// erasure finished, 0n for none; registryId, 32 lowercase hex digits, names
// the database the page came from, which a restore's runbook and a
// sequencer skip change.
export interface UploadListing {
  uploads: ListedUpload[];
  completeThrough: bigint;
  state: "active" | "closing" | "erasing";
  erasedThrough: bigint;
  registryId: string;
}

// ListedUpload is one upload a listing names, unfinished or available: its
// file id (startPos + 1n) and first reserved position, the account and key
// that uploaded it, its size, data hash and leaves in chunk order, when the
// layout admitted it, to the second. A reader downloads it by its file id
// through a hot node. Available is final: only the owner's delete removes
// such an upload, and an unfinished one ends available or released by the
// layout alone.
export interface ListedUpload {
  fileId: bigint;
  startPos: bigint;
  available: boolean;
  uploaderAccount: string;
  uploaderKey: string;
  size: bigint;
  dataHash: string;
  chunkHashes: Uint8Array[];
  submittedAt: Date;
}

// Parts are what a client is made of; tests make one over fakes. relayer,
// when set, carries uploads, deletes and listings; console is where
// balance() sends an account stopped for funds; shareExpiresInSecs how long
// a share lasts unless told (DEFAULT_SHARE_EXPIRES_IN_SECS when absent).
export interface Parts {
  env: Env;
  key: Uint8Array | undefined;
  relayer?: RelayerClient;
  console?: string;
  shareExpiresInSecs?: number;
  close: () => Promise<void>;
}

// StorageClient uploads, downloads and deletes files and reads the standing
// of the key's account, as the Go client does. It keeps its node connections from one
// file to the next; make one per process and close it at the end.
export class StorageClient {
  private readonly closing = new AbortController();
  private readonly user: string | undefined;

  // The parts, which hold the key, are #private: no log, inspect or JSON of
  // the client reaches them.
  readonly #parts: Parts;
  // Each file's grant cutoff from its last endLinks, by its hash's hex: a
  // share signs past it (private-reads-design.md §6.4).
  readonly #cutoffs = new Map<string, bigint>();

  private constructor(parts: Parts) {
    this.#parts = parts;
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
    if (options.shareExpiresInSecs !== undefined) shareLife(options.shareExpiresInSecs);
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
    const writeCooldown = new WriteCooldown(tuning.unreachableCooldownMs);
    const placement = new Placement(layout.client, (l) => {
      const nodes = nodesOf(l);
      transport.prune(l.epoch, nodes);
      writeCooldown.prune(nodes);
    });
    const topUpAt = options.console ?? (options.layout === undefined ? TESTNET.console : undefined);
    return new StorageClient({
      env: { layout: layout.client, placement, transport, writeCooldown, tuning },
      key,
      ...(relayer && { relayer }),
      ...(topUpAt && { console: topUpAt }),
      ...(options.shareExpiresInSecs !== undefined && { shareExpiresInSecs: options.shareExpiresInSecs }),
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
  // is sent once, and the relayer writes it to every replica. With
  // opts.public the file is published once stored (setPublic), its downloads
  // paid for by opts.paidBy; a publish that fails throws its error, leaving
  // the file stored and private, and the same upload run again dedups and
  // publishes. With opts.owner the file is that account's, billed to it,
  // which needs its grant; under opts.label it is another file than the same
  // content under another label or none. A publish goes with an unlabelled
  // upload of the key's own account alone.
  async upload(src: UploadSource, opts: UploadOptions = {}): Promise<UploadResult> {
    return this.run("upload", opts.signal, async (signal) => {
      const user = this.requireUser("upload");
      const label = labelOf(opts.label); // refused before a stream is spooled
      if (opts.public && (opts.owner || label.length > 0)) {
        throw new UsageError("public goes with an unlabelled upload of the key's own account: a publish names no owner or label");
      }
      const payer = uploadPayer(opts.paidBy, opts.public);
      const source = await openSource(src, signal);
      let r: UploadResult;
      try {
        const { relayer, env } = this.#parts;
        r = relayer
          ? await uploadRelayed(relayer, source, env.tuning, { ...opts, signal })
          : await uploadFile(env, user, source, { ...opts, signal });
      } finally {
        await source.close();
      }
      return opts.public ? { ...r, ...published(await this.visibility("upload", r.dataHash, true, false, payer, signal)) } : r;
    });
  }

  // download fetches the file with dataHash from hot nodes through the
  // relayer (downloadHot): one of the key's account's own, on tickets the
  // key signs, billed per byte to the key's account; or another's public
  // file, or one opts.grant opens, billed to its owner, on tickets the key
  // signs or, without userKey, anonymous (private-reads-design.md §12.1). A
  // public file whose readers pay is billed to the key's account, and needs
  // userKey (paid-by-design.md §2).
  // opts.owner is the account a public link names; opts.fileId one of its
  // files by id, which an owner's own keys and its log readers read a
  // labelled file by (kv-replay design S6). The whole is checked
  // against dataHash as it arrives. It needs a relayer.
  // To a path, it writes a temporary file beside it and renames it once
  // complete; to a stream, it writes in order and leaves it open, and a
  // failed download may have written bytes the caller must discard.
  async download(dataHash: string | Uint8Array, dest: string | Writable, opts: DownloadOptions = {}): Promise<void> {
    return this.run("download", opts.signal, (signal) => {
      const h = typeof dataHash === "string" ? fromHex(dataHash) : dataHash;
      const r = this.hotRelayer("a download");
      const { grant, owner, fileId, ...rest } = opts;
      const fill = (sink: Sink) => downloadHot(r, h, sink, this.#parts.env.tuning, { ...rest, signal }, undefined, { grant, owner, fileId });
      return typeof dest === "string" ? intoPath(dest, fill) : fill(streamSink(dest, signal));
    });
  }

  // fileStatus looks one of the account's own files up, by its data hash (an
  // AVAILABLE copy under opts.label, or unlabelled without one) or by its id
  // (also a PENDING upload, and when the upload began and finished); it
  // needs userKey. Another account's file is answered as no file is.
  async fileStatus(target: string | Uint8Array | { fileId: bigint }, opts: { label?: Label } = {}): Promise<FileInfo> {
    return this.run("file status", undefined, async (signal) => {
      this.requireUser("fileStatus");
      const label = labelOf(opts.label);
      const { layout, tuning } = this.#parts.env;
      const call = { signal };
      if (typeof target === "object" && "fileId" in target) {
        if (label.length > 0) throw new UsageError("a label goes with a data hash: a file id names one file already");
        const f = await retryControlPlane(tuning, isTransient, () => layout.getFile({ fileId: target.fileId }, call), signal);
        return {
          status: f.status === FileStatus.AVAILABLE ? "AVAILABLE" : "PENDING",
          size: f.fileSize,
          chunks: f.chunkHashes.length / 32,
          fileIds: [target.fileId],
          dataHash: toHex(f.dataHash),
          submittedAt: new Date(Number(f.submittedAt) * 1000),
          ...(f.availableAt === 0n ? {} : { availableAt: new Date(Number(f.availableAt) * 1000) }),
        };
      }
      const h = typeof target === "string" ? fromHex(target) : target;
      const f = await retryControlPlane(tuning, isTransient, () => layout.getFileByHash({ dataHash: h, label }, call), signal);
      return { status: "AVAILABLE", size: f.fileSize, chunks: numChunks(f.fileSize, f.chunkSize), fileIds: f.copies.map((c) => c.fileId), dataHash: toHex(h) };
    });
  }

  // delete deletes the user's own file with dataHash under opts.label
  // (unlabelled without one): from then on it is not found and not billed,
  // and its copies are erased from the nodes over the next GC cycles.
  // Another user's file with the same content, or the user's under another
  // label, is untouched. With opts.expectedFileId it deletes that file
  // alone: another file of that content and label is no file. Called again
  // it reports how far the erasure has got.
  async delete(dataHash: string | Uint8Array, opts: { label?: Label; expectedFileId?: bigint } = {}): Promise<Deletion> {
    return this.run("delete", undefined, (signal) => {
      const user = this.requireUser("delete");
      const which = { label: labelOf(opts.label), expectedFileId: opts.expectedFileId ?? 0n };
      return this.deleteOwn(user, typeof dataHash === "string" ? fromHex(dataHash) : dataHash, signal, which);
    });
  }

  // uploadObject stores src for the user as an object (relayer-design.md
  // §7.4): ordinary files, its pieces, and one more, its piece list, which
  // names them, whose data hash is the object id. It is how anything bigger
  // than one file is stored, up to 40 TiB. Each piece is uploaded as upload
  // uploads a file, through the relayer when there is one; a source that
  // changed since it was hashed fails naming the piece, before that piece is
  // sent. Running a failed upload again resumes it: the files stored dedup.
  // With opts.public the object is published once stored (publishObject),
  // as upload publishes a file.
  async uploadObject(src: UploadSource, opts: UploadObjectOptions = {}): Promise<ObjectResult> {
    return this.run("upload object", opts.signal, async (signal) => {
      const user = this.requireUser("uploadObject");
      const payer = uploadPayer(opts.paidBy, opts.public);
      const source = await openSource(src, signal);
      let r: ObjectResult;
      try {
        r = await uploadObject(this.files(user, undefined), source, opts.pieceSize, signal);
      } finally {
        await source.close();
      }
      return opts.public ? { ...r, ...published(await this.visibility("uploadObject", r.objectId, true, true, payer, signal)) } : r;
    });
  }

  // downloadObject fetches the object objectId, its list and each piece read
  // and checked as download reads a file, each on a ticket of its own, and
  // writes it to dest as download writes a file, with or without userKey,
  // each ticket ask carrying opts.grant and opts.owner. A piece not stored,
  // or not readable, fails naming it.
  async downloadObject(objectId: string | Uint8Array, dest: string | Writable, opts: { signal?: AbortSignal; grant?: string; owner?: string } = {}): Promise<void> {
    return this.run("download object", opts.signal, (signal) => {
      const id = typeof objectId === "string" ? fromHex(objectId) : objectId;
      const files = this.files(this.user, this.hotRelayer("a download"), { grant: opts.grant, owner: opts.owner });
      return typeof dest === "string"
        ? intoPath(dest, (sink) => downloadObject(files, id, sink, signal))
        : downloadObject(files, id, streamSink(dest, signal), signal);
    });
  }

  // deleteObject deletes the user's object objectId: every piece, then its
  // list, each as delete deletes a file. The list is read hot, as download
  // reads a file, so it needs a relayer. A failure leaves the list, and
  // running it again finishes it; run again once done, it reports the list's
  // earlier delete.
  async deleteObject(objectId: string | Uint8Array): Promise<ObjectDeletion> {
    return this.run("delete object", undefined, (signal) => {
      const user = this.requireUser("deleteObject");
      return deleteObject(this.files(user, this.hotRelayer("an object delete")), typeof objectId === "string" ? fromHex(objectId) : objectId, signal);
    });
  }

  // setPublic makes the account's file with dataHash public, downloadable
  // by anyone, each reader paying for its own downloads, or with opts.paidBy
  // the account, or another by its agreement, paying for them all
  // (PublishOptions); or private again, which takes no paidBy
  // (private-reads-design.md §5): through the relayer when there is one, each
  // file's statements signed strictly increasing, else direct to the layout.
  // Publishing again changes who pays. No such file of the account's is a
  // NoSuchFileError; an agreement that does not hold, for this file or any
  // more, a RefusedError whose reason is PAYER_SIGNATURE_INVALID.
  async setPublic(dataHash: string | Uint8Array, isPublic: boolean, opts: PublishOptions = {}): Promise<Published> {
    return this.run("set public", undefined, (signal) => this.visibility("setPublic", dataHash, isPublic, false, payerOf(opts.paidBy, isPublic), signal));
  }

  // publishObject makes the object objectId public: its piece list, which
  // opens the pieces it names too (§6.3), all paid for by opts.paidBy. Its
  // errors are setPublic's.
  async publishObject(objectId: string | Uint8Array, opts: PublishOptions = {}): Promise<Published> {
    return this.run("publish object", undefined, (signal) => this.visibility("publishObject", objectId, true, true, payerOf(opts.paidBy, true), signal));
  }

  // payForDownloads agrees that the key's account pays for the downloads of
  // another account's public file: opts.owner's, the id of the account that
  // holds it, with opts.dataHash; or with opts.object, of that object, its
  // list and every piece it names (paid-by-design.md §4). It answers the
  // agreement, text its owner passes to setPublic, or publishObject, as
  // paidBy within 15 minutes; until then nothing changes. It is signed here,
  // and the relayer asked which account the key is of, so it needs one. The
  // account pays for every download, with no limit, until stopPaying, or
  // until the owner publishes the file again or makes it private.
  async payForDownloads(opts: { owner: string; dataHash: string | Uint8Array; object?: boolean }): Promise<string> {
    return this.run("pay for downloads", undefined, async (signal) => {
      this.requireUser("payForDownloads");
      const h = fileOf(opts);
      const { relayer } = this.#parts;
      if (!relayer) throw new UsageError("a relayer says which account the key is of: set relayer");
      return payerText(await relayer.payForDownloads(opts.owner, h, opts.object ?? false, signal));
    });
  }

  // stopPaying ends that: the key's account pays for the downloads of
  // opts.owner's file, or object, with opts.dataHash no more, and each reader
  // pays from then on, through the relayer when there is one, else direct. It
  // answers whether the account was paying; false changed nothing.
  async stopPaying(opts: { owner: string; dataHash: string | Uint8Array }): Promise<boolean> {
    return this.run("stop paying", undefined, async (signal) => {
      const user = this.requireUser("stopPaying");
      const h = fileOf(opts);
      const { env, relayer } = this.#parts;
      if (relayer) return relayer.stopPaying(opts.owner, h, signal);
      return (await retryControlPlane(env.tuning, isTransient, () => env.layout.stopPaying({ user, owner: opts.owner, dataHash: h }, { signal }), signal)).stopped;
    });
  }

  // endLinks ends the links of the account's file with dataHash: every read
  // grant signed for it so far, by any of the account's keys, reads nothing
  // more (§6.4), through the relayer when there is one, else direct; this
  // client's later shares of the file are signed past the cutoff. This
  // client's clock behind the deployment's is warned of
  // (process.emitWarning): grants signed in that gap still open the file.
  // Its errors are setPublic's.
  async endLinks(dataHash: string | Uint8Array): Promise<LinksEnded> {
    return this.run("end links", undefined, async (signal) => {
      const user = this.requireUser("endLinks");
      const h = typeof dataHash === "string" ? fromHex(dataHash) : dataHash;
      const { env, relayer } = this.#parts;
      // behind is how far, in seconds, this clock is behind the
      // deployment's: through the relayer by the answer's Date against the
      // signing clock, since the cutoff there is this client's own
      // signedAt; direct by the cutoff, the layout's clock.
      const { e, behind } = await this.ownFile("endLinks", user, h, async () => {
        if (relayer) {
          const g = await relayer.endGrants(h, signal);
          const at = g.answeredAt ? Math.floor(g.answeredAt.getTime() / 1000) : 0;
          return { e: { fileId: g.fileId, grantsCutoff: g.grantsCutoff }, behind: at - Math.floor(relayer.clock() / 1000) };
        }
        const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.endReadGrants({ user, dataHash: h }, { signal }), signal);
        return { e: { fileId: r.fileId, grantsCutoff: new Date(Number(r.grantsCutoff) * 1000) }, behind: Number(r.grantsCutoff) - Math.floor(Date.now() / 1000) };
      });
      const cutoff = BigInt(Math.floor(e.grantsCutoff.getTime() / 1000));
      const key = toHex(h);
      if (cutoff > (this.#cutoffs.get(key) ?? 0n)) this.#cutoffs.set(key, cutoff);
      if (behind > 0) process.emitWarning(`endLinks of ${toHex(h)}: this clock is behind the deployment's by ${behind}s: grants signed in that gap still open the file`);
      return e;
    });
  }

  // share signs a Read grant for the account's file with dataHash with the
  // client's key, locally (private-reads-design.md §6.1), lasting
  // opts.expiresInSecs, by default the client's shareExpiresInSecs, and
  // answers it with its link, which names the relayer: a share needs one. A
  // life that is not whole seconds from 1 to 604800 (MAX_GRANT_LIFE_SECS) is
  // a UsageError, before anything is signed; a deployment whose [read]
  // grant_max_secs is lower refuses the grant at use. The grant is signed
  // under the client's own domain, once the relayer is found to serve it,
  // and past the file's cutoff from this client's last endLinks, so it opens
  // the file at once (§6.4).
  async share(dataHash: string | Uint8Array, opts: { expiresInSecs?: number } = {}): Promise<Link> {
    return this.run("share", undefined, (signal) => this.grant("share", false, dataHash, opts.expiresInSecs, signal));
  }

  // shareObject signs a ReadObject grant for the object objectId, which
  // reads its piece list and the pieces it names (§6.3). Its errors are
  // share's.
  async shareObject(objectId: string | Uint8Array, opts: { expiresInSecs?: number } = {}): Promise<Link> {
    return this.run("share object", undefined, (signal) => this.grant("shareObject", true, objectId, opts.expiresInSecs, signal));
  }

  // grant signs a grant for hash, a ReadObject one when object is set, for
  // op: the key checked first, then the relayer, the life and the
  // relayer's domain.
  private async grant(op: string, object: boolean, hash: string | Uint8Array, expiresInSecs: number | undefined, signal: AbortSignal): Promise<Link> {
    this.requireUser(op);
    const { key, relayer } = this.#parts;
    if (!relayer) throw new UsageError("a share's link names a relayer: set relayer");
    const h = typeof hash === "string" ? fromHex(hash) : hash;
    const life = shareLife(expiresInSecs ?? this.#parts.shareExpiresInSecs ?? DEFAULT_SHARE_EXPIRES_IN_SECS);
    await relayer.checkDomain(signal);
    const now = BigInt(Math.floor(relayer.clock() / 1000));
    const after = (this.#cutoffs.get(toHex(h)) ?? -1n) + 1n;
    const signedAt = now > after ? now : after;
    const g = signGrant(relayer.signingDomain, { object, hash: h, signedAt, expiresAt: signedAt + life }, key!);
    const grant = encodeGrant(g);
    return { grant, url: relayer.link(h, { grant }), expiresAt: new Date(Number(g.expiresAt) * 1000) };
  }

  // visibility sets the visibility of user's file with hash, paid for by
  // payer while public, for op.
  private async visibility(op: string, hash: string | Uint8Array, isPublic: boolean, object: boolean, payer: Payer, signal: AbortSignal): Promise<Published> {
    const user = this.requireUser(op);
    const h = typeof hash === "string" ? fromHex(hash) : hash;
    const { env, relayer } = this.#parts;
    const v = await this.ownFile(op, user, h, async () => {
      if (relayer) return isPublic ? relayer.publish(h, object, payer, signal) : relayer.unpublish(h, signal);
      const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.setFileVisibility({
        user, dataHash: h, public: isPublic, object, paidBy: payer.account, payerSignedAt: payer.signedAt, payerSignature: payer.signature,
      }, { signal }), signal);
      return { fileId: r.fileId, public: r.public, object: r.object, accountId: r.accountId, paidBy: r.paidBy };
    });
    return relayer && v.public && v.paidBy ? { ...v, url: relayer.link(h, { owner: v.accountId }) } : v;
  }

  // ownFile is call's answer on user's file with h, for op: a
  // NoSuchFileError when the user has none, as the layout's NotFound or the
  // relayer's own NotFound answer says. A 404 that is not the relayer's
  // refusal, a plain-text one from a wrong URL say, says nothing of the file.
  private async ownFile<T>(op: string, user: string, h: Uint8Array, call: () => Promise<T>): Promise<T> {
    try {
      return await call();
    } catch (e) {
      if (codeOf(e) === Code.NotFound || isRelayerNotFound(e)) {
        throw new NoSuchFileError(`${op}: no file of ${user} with data hash ${toHex(h)}`, { cause: e, code: Code.NotFound });
      }
      throw e;
    }
  }

  // listFiles lists the available files of the user's key's account,
  // whichever of its keys uploaded them, newest first, a page at a time
  // (storage-accounts-design.md §7). The listing shows an account, so it
  // needs the key, which signs the relayer's request or binds the layout
  // connection. Pending uploads and deleted files are left out.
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
      if (this.#parts.relayer) return this.#parts.relayer.listFiles(limit, before, signal);
      const { layout, tuning } = this.#parts.env;
      const r = await retryControlPlane(tuning, isTransient, () => layout.listFiles({ user, limit: limit ?? 0, beforeFileId: before ?? 0n }, { signal }), signal);
      return {
        files: r.files.map((f) => ({
          fileId: f.fileId, dataHash: toHex(f.dataHash), size: f.fileSize, availableAt: new Date(Number(f.availableAt) * 1000), public: f.public, object: f.object, paidBy: f.paidBy,
        })),
        ...(r.nextBeforeFileId > 0n && { next: r.nextBeforeFileId }),
      };
    });
  }

  // listUploads reads one page of an account's uploads under opts.label, in
  // first-position order from opts.from, unfinished ones included
  // (kv-replay-design.md §4 S4): through the relayer when there is one, the
  // key's own account's alone, else direct. The next page starts at the
  // page's completeThrough. A page the client cannot read whole is an
  // error.
  async listUploads(opts: ListUploadsOptions): Promise<UploadListing> {
    return this.run("list uploads", opts.signal, async (signal) => {
      const user = this.requireUser("listUploads");
      const label = labelOf(opts.label);
      if (label.length === 0) throw new UsageError("listUploads names a label: a listing is of one label's uploads");
      const { owner = "", from = 0n, limit = 0 } = opts;
      if (!(typeof from === "bigint" && from >= 0n && from < 1n << 64n)) throw new UsageError(`from must be a position, a bigint from 0 to 2^64 - 1, got ${from}`);
      if (!(Number.isInteger(limit) && limit >= 0 && limit < 2 ** 32)) throw new UsageError(`limit must be a whole number from 0 to 2^32 - 1, got ${limit}`);
      const { env, relayer } = this.#parts;
      if (relayer) {
        if (owner) throw new UsageError("a relayed listing is of the key's own account: owner goes direct");
        return relayer.uploads(label, from, limit, signal);
      }
      const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.listUploads({ user, owner, label, fromPosition: from, limit }, { signal }), signal);
      return uploadListingOf(r);
    });
  }

  // grantUpload grants the grantee account uploads under opts.label
  // (unlabelled without one) for the key's account: files the account owns
  // and pays for, admitted on its gates, at most opts.dailyByteCap bytes a
  // UTC day (absent or 0n: uncapped). A repeat grant replaces the cap and
  // keeps when it was made. Only a key of the account's owner or an admin
  // manages its grants. Through the relayer when there is one, else direct.
  async grantUpload(grantee: string, opts: { label?: Label; dailyByteCap?: bigint } = {}): Promise<UploadGrant> {
    return this.run("grant upload", undefined, async (signal) => {
      const user = this.requireUser("grantUpload");
      const label = labelOf(opts.label);
      const cap = opts.dailyByteCap ?? 0n;
      if (!(typeof cap === "bigint" && cap >= 0n && cap < 1n << 64n)) throw new UsageError(`dailyByteCap must be a bigint from 0 to 2^64 - 1, got ${cap}`);
      const { env, relayer } = this.#parts;
      if (relayer) return relayer.grantUpload(grantee, label, cap, signal);
      const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.grantUpload({ user, grantee, label, dailyByteCap: cap }, { signal }), signal);
      return { grantee, label, dailyByteCap: cap, createdAt: new Date(Number(r.createdAt) * 1000), usedToday: 0n };
    });
  }

  // revokeUpload revokes the key's account's grant to grantee under
  // opts.label, as grantUpload grants it, and answers whether there was
  // one. The uploads it admitted stay the account's: it stops new ones.
  async revokeUpload(grantee: string, opts: { label?: Label } = {}): Promise<boolean> {
    return this.run("revoke upload", undefined, async (signal) => {
      const user = this.requireUser("revokeUpload");
      const label = labelOf(opts.label);
      const { env, relayer } = this.#parts;
      if (relayer) return relayer.revokeUpload(grantee, label, signal);
      const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.revokeUpload({ user, grantee, label }, { signal }), signal);
      return r.revoked;
    });
  }

  // listUploadGrants lists every upload grant the key's account made, in
  // (grantee, label) order, page after page.
  async listUploadGrants(): Promise<UploadGrant[]> {
    return this.run("list upload grants", undefined, async (signal) => {
      const user = this.requireUser("listUploadGrants");
      const grants: UploadGrant[] = [];
      for (let after: UploadGrant | undefined; ;) {
        const page = await this.uploadGrants(user, after, signal);
        grants.push(...page.grants);
        if (!page.more) return grants;
        if (page.grants.length === 0) throw new StorageError("an empty page of upload grants said more follow");
        after = page.grants[page.grants.length - 1];
      }
    });
  }

  // uploadGrants is a page of user's account's grants after the grant
  // after, or from the first, and whether more follow: through the relayer
  // when there is one, else direct.
  private async uploadGrants(user: string, after: UploadGrant | undefined, signal: AbortSignal): Promise<{ grants: UploadGrant[]; more: boolean }> {
    const { env, relayer } = this.#parts;
    if (relayer) return relayer.uploadGrants(after, signal);
    const req = { user, afterGrantee: after?.grantee ?? "", afterLabel: after?.label ?? new Uint8Array() };
    const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.listUploadGrants(req, { signal }), signal);
    return {
      grants: r.grants.map((g) => ({ grantee: g.grantee, label: g.label, dailyByteCap: g.dailyByteCap, createdAt: new Date(Number(g.createdAt) * 1000), usedToday: g.usedToday })),
      more: r.more,
    };
  }

  // grantLogReader makes the reader account the key's account's log reader
  // of opts.label, 1 to 32 bytes (kv-replay design S6): the reader's keys,
  // each with storage.read, may list and settle the account's uploads under
  // the label and read them through hot nodes, the reads billed to the
  // account. A repeat grant keeps when it was made. Only a key of the
  // account's owner or an admin manages its log readers. Through the relayer
  // when there is one, else direct.
  async grantLogReader(reader: string, opts: { label: Label }): Promise<LogReaderGrant> {
    return this.run("grant log reader", undefined, async (signal) => {
      const user = this.requireUser("grantLogReader");
      const label = logReaderLabel(opts.label);
      const { env, relayer } = this.#parts;
      if (relayer) return relayer.grantLogReader(reader, label, signal);
      const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.grantLogReader({ user, reader, label }, { signal }), signal);
      return { reader, label, createdAt: new Date(Number(r.createdAt) * 1000) };
    });
  }

  // revokeLogReader revokes the key's account's log-reader grant to reader
  // under opts.label, as grantLogReader grants it, and answers whether there
  // was one. Once it commits, the reader's keys list, settle and read none
  // of the account's uploads under the label.
  async revokeLogReader(reader: string, opts: { label: Label }): Promise<boolean> {
    return this.run("revoke log reader", undefined, async (signal) => {
      const user = this.requireUser("revokeLogReader");
      const label = logReaderLabel(opts.label);
      const { env, relayer } = this.#parts;
      if (relayer) return relayer.revokeLogReader(reader, label, signal);
      const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.revokeLogReader({ user, reader, label }, { signal }), signal);
      return r.revoked;
    });
  }

  // listLogReaders lists every log reader the key's account made, in
  // (reader, label) order, page after page.
  async listLogReaders(): Promise<LogReaderGrant[]> {
    return this.run("list log readers", undefined, async (signal) => {
      const user = this.requireUser("listLogReaders");
      const readers: LogReaderGrant[] = [];
      for (let after: LogReaderGrant | undefined; ;) {
        const page = await this.logReaders(user, after, signal);
        readers.push(...page.readers);
        if (!page.more) return readers;
        if (page.readers.length === 0) throw new StorageError("an empty page of log readers said more follow");
        after = page.readers[page.readers.length - 1];
      }
    });
  }

  // logReaders is a page of user's account's log readers after the one
  // after, or from the first, and whether more follow: through the relayer
  // when there is one, else direct.
  private async logReaders(user: string, after: LogReaderGrant | undefined, signal: AbortSignal): Promise<{ readers: LogReaderGrant[]; more: boolean }> {
    const { env, relayer } = this.#parts;
    if (relayer) return relayer.logReaders(after, signal);
    const req = { user, afterReader: after?.reader ?? "", afterLabel: after?.label ?? new Uint8Array() };
    const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.listLogReaders(req, { signal }), signal);
    return { readers: r.readers.map((g) => ({ reader: g.reader, label: g.label, createdAt: new Date(Number(g.createdAt) * 1000) })), more: r.more };
  }

  // balance is the standing of the user's key's account: through the
  // relayer when there is one, signed with the key; else the layout's, over
  // the connection the key binds; with the prices in effect from the same,
  // the two asked together. Stopped for funds, it names the console to top
  // up at.
  async balance(opts: { signal?: AbortSignal } = {}): Promise<Balance> {
    return this.run("balance", opts.signal, async (signal) => {
      const user = this.requireUser("balance");
      const b = this.#parts.relayer ? await this.relayerBalance(this.#parts.relayer, signal) : await this.layoutBalance(user, signal);
      if (b.verdict === "stop" && b.reason === "no_funds" && this.#parts.console) b.topUp = this.#parts.console;
      return b;
    });
  }

  // close closes the client's connections and fails its operations still
  // running; a later call fails at once.
  async close(): Promise<void> {
    if (this.closing.signal.aborted) return;
    this.closing.abort(new StorageError("the client is closed"));
    await this.#parts.close();
  }

  // layoutBalance is user's standing and the prices, from the layout, read
  // together.
  private async layoutBalance(user: string, signal: AbortSignal): Promise<Balance> {
    const { layout, tuning } = this.#parts.env;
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

  // deleteOwn deletes user's file with dataHash under which's label (none
  // by default), the one which expects when it names an id, through the
  // relayer when there is one: a NoSuchFileError when the user has none,
  // nor a recent deletion of one.
  private async deleteOwn(user: string, h: Uint8Array, signal: AbortSignal | undefined, which: Which = NO_LABEL): Promise<Deletion> {
    const { env, relayer } = this.#parts;
    return this.ownFile("delete", user, h, async () => {
      if (relayer) return relayer.delete(h, which, signal);
      const r = await retryControlPlane(env.tuning, isTransient, () => env.layout.deleteFile({ user, dataHash: h, ...which }, signal ? { signal } : {}), signal);
      return { fileId: r.fileId, deletedAt: new Date(Number(r.deletedAt) * 1000), deletedNow: r.deletedNow, erasing: r.erasing };
    });
  }

  // files are user's files, as an object is stored on them: uploaded and
  // deleted through the relayer when there is one, directly otherwise, and
  // read from hot nodes through hot, which an upload never reads, every
  // ticket ask carrying access beside a piece's list. Through a relayer, the
  // limits come from its /v1/info, its signing domain checked before the
  // object is hashed.
  private files(user: string | undefined, hot: RelayerClient | undefined, access: Access = {}): Files {
    const { env, relayer } = this.#parts;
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
      download: async (dataHash, sink, sized, signal, objectList) => {
        if (!hot) throw new StorageError("an object upload reads no file");
        return downloadHot(hot, dataHash, sink, env.tuning, signal ? { signal } : {}, sized, { ...access, objectList });
      },
      delete: async (dataHash, signal) => {
        try {
          return await this.deleteOwn(user!, dataHash, signal);
        } catch (e) {
          if (e instanceof NoSuchFileError) return undefined;
          throw e;
        }
      },
      checkRead: async (signal) => {
        if (relayer) await relayer.listFiles(1, undefined, signal);
        else await retryControlPlane(env.tuning, isTransient, () => env.layout.listFiles({ user: user!, limit: 1, beforeFileId: 0n }, signal ? { signal } : {}), signal);
      },
    };
  }

  // hotRelayer is the relayer a download goes through, its tickets signed
  // with userKey or, without one, anonymous.
  private hotRelayer(op: string): RelayerClient {
    if (!this.#parts.relayer) throw new UsageError(`${op} goes through a relayer: set relayer`);
    return this.#parts.relayer;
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

// Which narrows a delete: the file's label (empty for none) and the id it
// expects (0 for any).
interface Which {
  label: Uint8Array;
  expectedFileId: bigint;
}

const NO_LABEL: Which = { label: new Uint8Array(), expectedFileId: 0n };

// published is what an upload reports of the publish after it.
function published(p: Published): { public: true; paidBy: string; url?: string } {
  return { public: true, paidBy: p.paidBy, ...(p.url !== undefined && { url: p.url }) };
}

// payerOf is paidBy as a publish takes it, left out for each reader: a
// UsageError for text that is no payer, and for a payer without a publish.
function payerOf(paidBy: string | undefined, isPublic: boolean | undefined): Payer {
  if (paidBy === undefined) return READERS_PAY;
  if (paidBy === "") throw new UsageError("paidBy is empty: leave it out for each reader to pay");
  const payer = parsePayer(paidBy);
  if (!isPublic) throw new UsageError("paidBy goes with a public file: publish it, or leave paidBy out");
  return payer;
}

// uploadPayer is payerOf for a public upload, which takes no agreement:
// another account agrees to pay for a file that is stored.
function uploadPayer(paidBy: string | undefined, isPublic: boolean | undefined): Payer {
  const payer = payerOf(paidBy, isPublic);
  if (payer.signature.length > 0) throw new UsageError("an upload's paidBy is \"owner\" or left out: another account agrees once the file is stored, for setPublic or publishObject");
  return payer;
}

// fileOf is f's data hash, of a file another account holds: f.owner must be
// that account's id as a statement spells it, a lowercase UUID.
function fileOf(f: { owner: string; dataHash: string | Uint8Array }): Uint8Array {
  if (!isAccountId(f.owner)) throw new UsageError(`owner is the id of the account that holds the file, not ${JSON.stringify(f.owner)}`);
  return typeof f.dataHash === "string" ? fromHex(f.dataHash) : f.dataHash;
}

// logReaderLabel is a log reader's label's bytes: 1 to 32 of them, a
// UsageError otherwise.
function logReaderLabel(label: Label): Uint8Array {
  const b = labelOf(label);
  if (b.length === 0) throw new UsageError("a log reader reads one label: name it");
  return b;
}

// OWNER_STATES names the owner states a listing reports.
const OWNER_STATES = new Map<OwnerState, UploadListing["state"]>([[OwnerState.ACTIVE, "active"], [OwnerState.CLOSING, "closing"], [OwnerState.ERASING, "erasing"]]);

// uploadListingOf is the layout's page as the client names it; one the
// client cannot read whole is the layout's fault, an error.
function uploadListingOf(r: ListUploadsResponse): UploadListing {
  const bad = (what: string) => new StorageError(`the layout's listing is malformed: ${what}`);
  const state = OWNER_STATES.get(r.state);
  if (!state) throw bad(`owner state ${r.state}`);
  if (r.registryId.length !== 16) throw bad(`a registry id of ${r.registryId.length} bytes`);
  return {
    uploads: r.uploads.map((u) => {
      if (u.status !== FileStatus.PENDING && u.status !== FileStatus.AVAILABLE) throw bad(`file ${u.fileId} has status ${u.status}`);
      if (u.dataHash.length !== 32 || u.chunkHashes.length % 32 !== 0 || !isAddress(u.uploaderKey)) {
        throw bad(`file ${u.fileId}: a data hash of ${u.dataHash.length} bytes, ${u.chunkHashes.length} bytes of chunk hashes, uploader key ${JSON.stringify(u.uploaderKey)}`);
      }
      return {
        fileId: u.fileId, startPos: u.startPos, available: u.status === FileStatus.AVAILABLE, uploaderAccount: u.uploaderAccount, uploaderKey: getAddress(u.uploaderKey),
        size: u.fileSize, dataHash: toHex(u.dataHash), chunkHashes: unpack(u.chunkHashes), submittedAt: new Date(Number(u.submittedAt) * 1000),
      };
    }),
    completeThrough: r.completeThrough, state, erasedThrough: r.erasedThrough, registryId: toHex(r.registryId),
  };
}

// shareLife is secs, a share's life, in seconds: a whole number from 1 to
// MAX_GRANT_LIFE_SECS, else a UsageError.
function shareLife(secs: number): bigint {
  if (!(Number.isInteger(secs) && secs >= 1 && secs <= Number(MAX_GRANT_LIFE_SECS))) {
    throw new UsageError(`a share lasts a whole number of seconds from 1 to ${MAX_GRANT_LIFE_SECS} (7 days), got ${secs}`);
  }
  return BigInt(secs);
}

// readUserKey reads userKey: hex itself, or the path of a file holding it.
// Its errors never quote userKey, which may be a key with a typo.
async function readUserKey(userKey: string): Promise<Uint8Array> {
  if (/^(0x)?[0-9a-fA-F]{64}$/.test(userKey.trim())) return parseUserKey(userKey);
  let text: string;
  try {
    text = await readFile(userKey, "utf8");
  } catch (e) {
    const code = (e as NodeJS.ErrnoException).code ?? "unreadable";
    throw new UsageError(`userKey is neither a hex secp256k1 private key nor a file that could be read (${code})`);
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
