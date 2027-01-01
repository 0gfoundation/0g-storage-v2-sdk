import { MAX_CHUNK_SIZE } from "./layout.js";
import { getAddress, isAddress } from "ethers";
import { Agent, fetch, type Response } from "undici";
import type { Deletion, ListedUpload, Listing, LogReaderGrant, UploadGrant, UploadListing } from "./client.js";
import { loopbackHost } from "./address.js";
import { toHex, unpack } from "./datahash.js";
import { RelayerError, StorageError, UsageError, isRelayerTransient, type ChunkRange, type RelayerAnswer } from "./errors.js";
import { NAME, VERSION, agree, sign, type Domain, type Payer, type Statement } from "./relayauth.js";
import { sleep } from "./retry.js";
import { checkStanding, type Prices, type Standing } from "./standing.js";
import type { Tuning } from "./tuning.js";

// relayerURL reads the relayer option: an https:// URL, or http:// for a
// loopback host alone (a local cluster), since whoever sees a signed request
// in the clear could replay it within its window (relayer-design.md §7.3).
// The API is served under the URL's path.
export function relayerURL(s: string): URL {
  let u: URL;
  try {
    u = new URL(s);
  } catch {
    throw new UsageError(`relayer ${JSON.stringify(s)} is not a URL`);
  }
  if (!confidential(u)) throw new UsageError(`relayer ${JSON.stringify(s)}: want an https:// URL, or http:// for a loopback host`);
  if (!u.pathname.endsWith("/")) u.pathname += "/";
  return u;
}

// confidential is whether what is sent to u stays between this machine and
// u's host: https://, or http:// for a loopback host.
function confidential(u: URL): boolean {
  const loopback = loopbackHost(u.hostname);
  return u.protocol === "https:" || (u.protocol === "http:" && loopback);
}

// RelayerInfo is what an upload needs of GET /v1/info: the chunk size, which
// the data hash commits to, and the largest file and part; and the signing
// domain the relayer names. The SDK signs under its own configuration alone,
// and compares the two (checkDomain).
export interface RelayerInfo {
  chunkSize: bigint;
  maxFileSize: bigint;
  maxPartBytes: number;
  domain: RelayerDomain;
}

// RelayerDomain is a signing domain as /v1/info names it (§3.1).
export interface RelayerDomain {
  name: string;
  version: string;
  chainId: bigint;
  verifyingContract: string;
}

// Content is what an upload's statements are signed over: the file's data
// hash and size, the account it is for (absent or "" for the signer's own)
// and its label (absent or empty for none).
export interface Content {
  dataHash: Uint8Array;
  fileSize: bigint;
  owner?: string;
  label?: Uint8Array;
}

// Begun is what POST /v1/uploads answers: the upload's file, its
// reservation's first position, the chunks it is cut into, whether the
// content is stored and whether this begin's probe completed the upload, the
// write permission its parts carry (none on a dedup), and the chunks not yet
// stored, as half-open ranges.
export interface Begun {
  fileId: bigint;
  startPos: bigint;
  chunkSize: bigint;
  chunks: number;
  dedup: boolean;
  completed: boolean;
  capability: Uint8Array;
  missing: ChunkRange[];
}

// Written is what a part answers: its chunks now committed, as half-open
// ranges, and where each committed chunk that could not take its
// reservation position landed, by chunk index.
export interface Written {
  stored: ChunkRange[];
  moved: Map<number, bigint>;
}

// HotTicket is what POST /v1/hot/{dataHash} answers (hot-storage-design.md
// §3.2): the hot node's URL to GET, the ticket in it, which the SDK treats
// as opaque and never shows; the node's provider id, which a later request
// avoids when the node fails; the file's size; the bytes the ticket allows
// read, its cap, over every download on it; the chunk size; and when the
// ticket expires.
export interface HotTicket {
  url: string;
  providerId: bigint;
  fileSize: bigint;
  maxBytes: bigint;
  chunkSize: bigint;
  expiresAt: Date;
}

// HotAsk is what a hot ticket request's body carries (private-reads-design.md
// §8.1): the providers whose nodes failed the download, which the layout
// skips for a ticket the reader's own account pays for or an owner's log
// reader's (kv-replay design S6); a read grant, its
// 152-character encoding (§6.1); an object's piece list, for a piece read
// under the object's grant or publish (§6.3); the account to read from
// (§4.3); and one file of that account by id, the one candidate, as an
// owner's own keys and its log readers read a labelled file (kv-replay
// design S6). Each is left out when empty.
export interface HotAsk {
  avoid: bigint[];
  grant?: string | undefined;
  objectList?: Uint8Array | undefined;
  owner?: string | undefined;
  fileId?: bigint | undefined;
}

// Visibility is a file's visibility after a change (private-reads-design.md
// §5.2): its id, whether anyone may download it, and as an object's list;
// the account it belongs to, which a public link names as the owner; and the
// account that pays for its downloads, "" for each reader's own and for a
// private file (paid-by-design.md §3).
export interface Visibility {
  fileId: bigint;
  public: boolean;
  object: boolean;
  accountId: string;
  paidBy: string;
}

// GrantsEnded is a file's grant cutoff after EndReadGrants
// (private-reads-design.md §6.4): every grant signed at or before it reads
// nothing more of the file. answeredAt is the answer's Date, the relayer's
// clock, when it carried one.
export interface GrantsEnded {
  fileId: bigint;
  grantsCutoff: Date;
  answeredAt?: Date;
}

// FileStatement is a request's statement on one file (hash, its hex), on
// the file's clock: at, the signedAt it takes once and re-sends on every
// retry, prev the file's last before it, and resignedAt when it was signed
// once more past a refusal's changedAt.
interface FileStatement {
  hash: string;
  at: bigint;
  prev: bigint;
  resignedAt?: number;
}

// VisibilityStatement is a statement on one file's visibility, or on who
// pays for it, without the signedAt its request gives it.
type VisibilityStatement =
  | { kind: "Publish" | "PublishObject"; dataHash: Uint8Array; paidBy: string }
  | { kind: "Unpublish" | "EndReadGrants"; dataHash: Uint8Array }
  | { kind: "StopPaying"; owner: string; dataHash: Uint8Array };

// Request is one request to the relayer: statement, when given, is what the
// request is signed with for a signedAt; lagging marks a delete, which the
// layout refuses as signed before its file when the signing clock lags;
// file a statement on one file, signed on its clock.
interface Request {
  method: string;
  path: string;
  body?: string | Uint8Array;
  headers?: Record<string, string>;
  statement?: (signedAt: bigint) => Statement;
  lagging?: boolean;
  file?: FileStatement;
  // onDate is told a success's Date, unix ms, undefined without one.
  onDate?: (date: number | undefined) => void;
  signal?: AbortSignal | undefined;
}

// RelayerClient speaks the relayer's HTTP API (relayer-design.md §6) for the
// user whose key it signs with, over its own undici dispatcher: a part
// answers only once written, after more than the 300 s Node's fetch waits
// for response headers. Requests that change state carry a signature over
// their statement, made at the signing clock: the local clock, corrected
// from the relayer's Date after it refuses a stale statement, as AWS SDKs
// correct theirs after a skew refusal (§6.1). The hot nodes its tickets
// name are asked through a second dispatcher, which waits
// hotHeaderTimeoutMs for their headers.
export class RelayerClient {
  private readonly agent: Agent;
  private readonly hotAgent: Agent;
  private skewMs = 0;
  // Each file's last signedAt, by its hash's hex: a file's statements are
  // signed strictly increasing (private-reads-design.md §5.3).
  private readonly lastSigned = new Map<string, bigint>();
  // The domain /v1/info last named, and whether it was found the client's.
  private seenDomain: RelayerDomain | undefined;
  private domainChecked = false;

  constructor(
    private readonly base: URL,
    private readonly domain: Domain,
    private readonly key: Uint8Array | undefined,
    private readonly tuning: Tuning,
    private readonly now: () => number = Date.now,
  ) {
    this.agent = new Agent({ headersTimeout: tuning.relayerTimeoutMs, bodyTimeout: tuning.relayerTimeoutMs });
    this.hotAgent = new Agent({ headersTimeout: tuning.hotHeaderTimeoutMs, bodyTimeout: tuning.relayerBodyIdleMs });
  }

  // signingDomain is the domain the client signs under, its own
  // configuration's, which a share's grant is signed under too.
  get signingDomain(): Domain {
    return this.domain;
  }

  // info is GET /v1/info. The domain it names is kept for checkDomain. A
  // relayer always serves it, so a 404, the relayer's or not, is a URL that
  // is not a relayer's: a UsageError, never any file's NotFound.
  async info(signal?: AbortSignal): Promise<RelayerInfo> {
    const a = record(await this.retrying(() => this.request({ method: "GET", path: "v1/info", signal }), signal).catch((e: unknown) => {
      if (e instanceof RelayerError && e.status === 404) throw new UsageError(`relayer ${this.base.href} has no v1/info (${e.message}): set relayer to a relayer's URL`, { cause: e });
      throw e;
    }));
    const d = record(a.domain);
    if (typeof d.name !== "string" || typeof d.version !== "string" || typeof d.verifyingContract !== "string") throw malformed("want a signing domain");
    const domain = { name: d.name, version: d.version, chainId: BigInt(int(d.chainId)), verifyingContract: d.verifyingContract };
    // A chunk size the protocol never uses would size a buffer by it.
    const chunkSize = BigInt(int(a.chunkSize));
    if (chunkSize <= 0n || chunkSize > BigInt(MAX_CHUNK_SIZE)) throw malformed(`a ${chunkSize}-byte chunk`);
    this.seenDomain = domain;
    return { chunkSize, maxFileSize: BigInt(int(a.maxFileSize)), maxPartBytes: int(a.maxPartBytes), domain };
  }

  // checkDomain refuses, before the client's first begin or delete, a
  // relayer whose /v1/info names another signing domain than the client's
  // own, with a UsageError naming both: each statement the client signs would
  // recover to another address there, a key no account holds, and be
  // refused as one. The client signs under its own domain alone, whatever
  // the relayer names. The domain is asked for once, unless info has just
  // named it, and a match is remembered.
  async checkDomain(signal?: AbortSignal): Promise<void> {
    if (this.domainChecked) return;
    const d = this.seenDomain ?? (await this.info(signal)).domain;
    const mine = this.domain;
    if (!(d.name === NAME && d.version === VERSION && d.chainId === mine.chainId && isAddress(d.verifyingContract) &&
      getAddress(d.verifyingContract) === getAddress(mine.verifyingContract))) {
      const named = `chain ${d.chainId}, StoragePayouts ${d.verifyingContract}` + (d.name === NAME && d.version === VERSION ? "" : ` (${JSON.stringify(d.name)} version ${JSON.stringify(d.version)})`);
      throw new UsageError(`the relayer names the signing domain ${named}, this client signs under chain ${mine.chainId}, StoragePayouts ${getAddress(mine.verifyingContract)}: ` +
        "set chainId and storagePayouts to the deployment the relayer serves");
    }
    this.domainChecked = true;
  }

  // signing is what a begin, a delete, a signed hot ticket or a standing
  // needs before it is sent: the user's key, and a relayer of the client's
  // own domain.
  private async signing(signal?: AbortSignal): Promise<void> {
    if (!this.key) throw new UsageError("a relayed upload, delete, standing, listing, visibility change or share needs userKey");
    await this.checkDomain(signal);
  }

  // begin is POST /v1/uploads (relayer-design.md §5.1): it reserves the
  // file, resumes it (resume, or a non-empty moved map, has the relayer probe
  // which chunks are stored, the moved ones where they moved), or answers a
  // dedup. The body names c's owner and label, each left out when empty.
  // chunkHashes are the file's leaves, packed. An answer cutting the
  // file into other chunks than its leaves, or naming missing chunks outside
  // them, is malformed.
  async begin(c: Content, chunkHashes: Uint8Array, resume: boolean, moved: Map<number, bigint>, signal?: AbortSignal): Promise<Begun> {
    await this.signing(signal);
    const body = JSON.stringify({
      fileSize: Number(c.fileSize), dataHash: toHex(c.dataHash), chunkHashes: Buffer.from(chunkHashes).toString("base64"),
      ...(resume && { resume: true }), ...(moved.size > 0 && { moved: movedJSON(moved) }),
      ...(c.owner && { owner: c.owner }), ...(c.label?.length && { label: toHex(c.label) }),
    });
    const a = record(await this.retrying(() => this.request({ method: "POST", path: "v1/uploads", body, headers: JSON_BODY, signal, statement: uploadOf(c) }), signal));
    const leaves = chunkHashes.length / 32;
    if (int(a.chunks) !== leaves) throw malformed(`${a.chunks} chunks, for a file of ${leaves}`);
    return {
      fileId: decimal(a.fileId), startPos: decimal(a.startPos), chunkSize: BigInt(int(a.chunkSize)), chunks: leaves, dedup: a.dedup === true, completed: a.completed === true,
      capability: typeof a.capability === "string" ? new Uint8Array(Buffer.from(a.capability, "base64")) : new Uint8Array(),
      missing: within(ranges(a.missing), leaves),
    };
  }

  // part is PUT /v1/uploads/{fileId}/chunks/{from} (§5.3): the bytes of
  // consecutive chunks from chunk from, carrying the write permission. It is
  // made once: a part that ends early throws its RelayerError with what it
  // stored and moved, for the caller to send the rest.
  async part(c: Content, fileId: bigint, from: number, capability: Uint8Array, bytes: Uint8Array, signal?: AbortSignal): Promise<Written> {
    const a = record(await this.request({
      method: "PUT", path: `v1/uploads/${fileId}/chunks/${from}`, body: bytes, signal, statement: uploadOf(c),
      headers: { "content-type": "application/octet-stream", "x-0g-capability": Buffer.from(capability).toString("base64") },
    }));
    return { stored: ranges(a.stored), moved: movedOf(a.moved) };
  }

  // complete is POST /v1/uploads/{fileId}/complete (§5.5), with where the
  // chunks that moved landed.
  async complete(c: Content, fileId: bigint, moved: Map<number, bigint>, signal?: AbortSignal): Promise<void> {
    const body = JSON.stringify({ moved: movedJSON(moved) });
    await this.retrying(() => this.request({ method: "POST", path: `v1/uploads/${fileId}/complete`, body, headers: JSON_BODY, signal, statement: uploadOf(c) }), signal);
  }

  // listFiles is GET /v1/files (storage-accounts-design.md §6, §7;
  // relayer-design.md §6.7): a page of the available files of the user's
  // key's account, newest first, at most limit of them, below before, signed
  // as a List statement.
  async listFiles(limit?: number, before?: bigint, signal?: AbortSignal): Promise<Listing> {
    await this.signing(signal);
    const q = new URLSearchParams();
    if (limit !== undefined) q.set("limit", String(limit));
    if (before !== undefined) q.set("before", before.toString());
    const path = `v1/files${q.size > 0 ? `?${q}` : ""}`;
    const a = record(await this.retrying(() => this.request({
      method: "GET", path, signal, statement: (signedAt) => ({ kind: "List", signedAt }),
    }), signal));
    if (!Array.isArray(a.files)) throw malformed("want files");
    return {
      files: a.files.map((v) => {
        const f = record(v);
        if (typeof f.dataHash !== "string" || !/^[0-9a-f]{64}$/.test(f.dataHash)) throw malformed(`${JSON.stringify(f.dataHash)} is not a data hash`);
        if (typeof f.public !== "boolean" || typeof f.object !== "boolean" || typeof f.paidBy !== "string") {
          throw malformed("want public and object, booleans, and paidBy, a string");
        }
        return { fileId: decimal(f.fileId), dataHash: f.dataHash, size: BigInt(int(f.fileSize)), availableAt: new Date(int(f.availableAt) * 1000), public: f.public, object: f.object, paidBy: f.paidBy };
      }),
      ...(a.next !== undefined && { next: decimal(a.next) }),
    };
  }

  // delete is DELETE /v1/files/{dataHash}?label=&expectedFileId=: the
  // signer's file with dataHash under label (none when absent or empty),
  // signed as a Delete over both; a non-zero expectedFileId narrows it to
  // that file, unsigned.
  async delete(dataHash: Uint8Array, which: { label?: Uint8Array; expectedFileId?: bigint } = {}, signal?: AbortSignal): Promise<Deletion> {
    await this.signing(signal);
    const { label, expectedFileId } = which;
    const q = new URLSearchParams();
    if (label?.length) q.set("label", toHex(label));
    if (expectedFileId) q.set("expectedFileId", expectedFileId.toString());
    const a = record(await this.retrying(() => this.request({
      method: "DELETE", path: `v1/files/${toHex(dataHash)}${q.size > 0 ? `?${q}` : ""}`, signal, lagging: true,
      statement: (signedAt) => ({ kind: "Delete", ...(label && { label }), dataHash, signedAt }),
    }), signal));
    return { fileId: decimal(a.fileId), deletedAt: new Date(int(a.deletedAt) * 1000), deletedNow: a.deletedNow === true, erasing: BigInt(int(a.erasing)) };
  }

  // grantUpload is PUT /v1/grants/{grantee}?label= with body
  // {"dailyByteCap":"<decimal>"}, signed as a GrantUpload over all three:
  // the signer's account grants grantee uploads under label (empty for
  // none), at most dailyByteCap bytes a UTC day (0 uncapped).
  async grantUpload(grantee: string, label: Uint8Array, dailyByteCap: bigint, signal?: AbortSignal): Promise<UploadGrant> {
    await this.signing(signal);
    const a = await this.retrying(() => this.request({
      method: "PUT", path: grantPath(grantee, label), body: JSON.stringify({ dailyByteCap: dailyByteCap.toString() }), headers: JSON_BODY, signal,
      statement: (signedAt) => ({ kind: "GrantUpload", grantee, label, dailyByteCap, signedAt }),
    }), signal);
    return grantOf(a);
  }

  // revokeUpload is DELETE /v1/grants/{grantee}?label=, signed as a
  // RevokeUpload: whether the signer's account had that grant to revoke.
  async revokeUpload(grantee: string, label: Uint8Array, signal?: AbortSignal): Promise<boolean> {
    await this.signing(signal);
    const a = record(await this.retrying(() => this.request({
      method: "DELETE", path: grantPath(grantee, label), signal,
      statement: (signedAt) => ({ kind: "RevokeUpload", grantee, label, signedAt }),
    }), signal));
    if (typeof a.revoked !== "boolean") throw malformed("want revoked, a boolean");
    return a.revoked;
  }

  // uploadGrants is GET /v1/grants?afterGrantee=&afterLabel=, signed as a
  // ListUploadGrants: a page of the signer's account's grants in (grantee,
  // label) order after the given grant's, or from the first, and whether
  // more follow.
  async uploadGrants(after: UploadGrant | undefined, signal?: AbortSignal): Promise<{ grants: UploadGrant[]; more: boolean }> {
    await this.signing(signal);
    const q = new URLSearchParams(after && { afterGrantee: after.grantee, afterLabel: toHex(after.label) });
    const a = record(await this.retrying(() => this.request({
      method: "GET", path: `v1/grants${q.size > 0 ? `?${q}` : ""}`, signal, statement: (signedAt) => ({ kind: "ListUploadGrants", signedAt }),
    }), signal));
    if (!Array.isArray(a.grants)) throw malformed("want grants");
    return { grants: a.grants.map(grantOf), more: a.more === true };
  }

  // grantLogReader is PUT /v1/log-readers/{reader}?label=, signed as a
  // GrantLogReader over both: the signer's account makes reader its log
  // reader of label (kv-replay design S6).
  async grantLogReader(reader: string, label: Uint8Array, signal?: AbortSignal): Promise<LogReaderGrant> {
    await this.signing(signal);
    const a = await this.retrying(() => this.request({
      method: "PUT", path: logReaderPath(reader, label), signal, statement: (signedAt) => ({ kind: "GrantLogReader", reader, label, signedAt }),
    }), signal);
    return logReaderOf(a);
  }

  // revokeLogReader is DELETE /v1/log-readers/{reader}?label=, signed as a
  // RevokeLogReader: whether the signer's account had that grant to revoke.
  async revokeLogReader(reader: string, label: Uint8Array, signal?: AbortSignal): Promise<boolean> {
    await this.signing(signal);
    const a = record(await this.retrying(() => this.request({
      method: "DELETE", path: logReaderPath(reader, label), signal, statement: (signedAt) => ({ kind: "RevokeLogReader", reader, label, signedAt }),
    }), signal));
    if (typeof a.revoked !== "boolean") throw malformed("want revoked, a boolean");
    return a.revoked;
  }

  // logReaders is GET /v1/log-readers?afterReader=&afterLabel=, signed as a
  // ListLogReaders: a page of the signer's account's log readers in
  // (reader, label) order after the given one's, or from the first, and
  // whether more follow.
  async logReaders(after: LogReaderGrant | undefined, signal?: AbortSignal): Promise<{ readers: LogReaderGrant[]; more: boolean }> {
    await this.signing(signal);
    const q = new URLSearchParams(after && { afterReader: after.reader, afterLabel: toHex(after.label) });
    const a = record(await this.retrying(() => this.request({
      method: "GET", path: `v1/log-readers${q.size > 0 ? `?${q}` : ""}`, signal, statement: (signedAt) => ({ kind: "ListLogReaders", signedAt }),
    }), signal));
    if (!Array.isArray(a.readers)) throw malformed("want readers");
    return { readers: a.readers.map(logReaderOf), more: a.more === true };
  }

  // uploads is GET /v1/uploads?label=&from=&limit= (kv-replay-design.md §4
  // S4), signed as a ListUploads over the label: a page of the signer's
  // account's uploads under label from position from, at most limit of them
  // (0: the layout's page). Where the page starts and its size are
  // unsigned, as they only choose a page. An answer the client cannot read
  // whole is malformed.
  async uploads(label: Uint8Array, from: bigint, limit: number, signal?: AbortSignal): Promise<UploadListing> {
    await this.signing(signal);
    const q = new URLSearchParams({ label: toHex(label) });
    if (from > 0n) q.set("from", from.toString());
    if (limit > 0) q.set("limit", String(limit));
    const a = record(await this.retrying(() => this.request({
      method: "GET", path: `v1/uploads?${q}`, signal, statement: (signedAt) => ({ kind: "ListUploads", label, signedAt }),
    }), signal));
    if (!Array.isArray(a.uploads)) throw malformed("want uploads");
    if (a.state !== "active" && a.state !== "closing" && a.state !== "erasing") throw malformed(`${JSON.stringify(a.state)} is not an owner state`);
    if (typeof a.registryId !== "string" || !/^[0-9a-f]{32}$/.test(a.registryId)) throw malformed(`${JSON.stringify(a.registryId)} is not a registry id`);
    return { uploads: a.uploads.map(listedUploadOf), completeThrough: decimal(a.completeThrough), state: a.state, erasedThrough: decimal(a.erasedThrough), registryId: a.registryId };
  }

  // publish is PUT /v1/files/{dataHash}/public, signed as a Publish, or with
  // object as a PublishObject, which opens the pieces the list names too
  // (private-reads-design.md §5.2, §6.3, §8.4): the signer's file with
  // dataHash becomes downloadable by anyone, its downloads paid for by payer
  // (paid-by-design.md §3), which the body carries, another account's with
  // its agreement, and whose account the signature covers.
  async publish(dataHash: Uint8Array, object: boolean, payer: Payer, signal?: AbortSignal): Promise<Visibility> {
    const { account: paidBy, signedAt, signature } = payer;
    const s = { kind: object ? "PublishObject" : "Publish", dataHash, paidBy } as const;
    const body = { paidBy, ...(signature.length > 0 && { payerSignedAt: Number(signedAt), payerSignature: "0x" + toHex(signature) }) };
    return this.visibility("PUT", s, object ? "?object=true" : "", signal, paidBy ? JSON.stringify(body) : undefined);
  }

  // payForDownloads agrees that the key's account pays for the downloads of
  // the file with dataHash of owner, an account id, or with object of the
  // object with that id, its list and its pieces (paid-by-design.md §4). It
  // is signed here and changes nothing; the relayer is asked only which
  // account the key is of. It is signed at the relayer's clock, as that
  // answer's Date gives it: only this account can sign one again, so one
  // dated early would be refused with nothing to correct it, and one dated
  // late would outlast a stop.
  async payForDownloads(owner: string, dataHash: Uint8Array, object: boolean, signal?: AbortSignal): Promise<Payer> {
    let date: number | undefined;
    const { accountId } = await this.standing(signal, (d) => { date = d; });
    const now = date === undefined ? this.signedAt() : BigInt(Math.floor(date / 1000));
    const [signedAt] = this.fileSignedAt(toHex(dataHash), 0n, now);
    return agree(this.domain, accountId, { kind: "PayForDownloads", owner, dataHash, object, signedAt }, this.key!);
  }

  // stopPaying is DELETE /v1/files/{dataHash}/payer, signed as a StopPaying:
  // the key's account pays for the downloads of owner's file with dataHash no
  // more, and each reader pays from then on (§4). It answers whether the
  // account was paying; false changed nothing.
  async stopPaying(owner: string, dataHash: Uint8Array, signal?: AbortSignal): Promise<boolean> {
    await this.signing(signal);
    const r = this.fileRequest("DELETE", `v1/files/${toHex(dataHash)}/payer?owner=${owner}`, { kind: "StopPaying", owner, dataHash }, signal);
    const a = record(await this.retrying(() => this.request(r), signal));
    if (typeof a.stopped !== "boolean") throw malformed("want stopped, a boolean");
    return a.stopped;
  }

  // unpublish is DELETE /v1/files/{dataHash}/public, signed as an
  // Unpublish: the file is private again.
  async unpublish(dataHash: Uint8Array, signal?: AbortSignal): Promise<Visibility> {
    return this.visibility("DELETE", { kind: "Unpublish", dataHash }, "", signal);
  }

  // visibility sends s, a statement on its file, as method, query after the
  // path, with a JSON body when there is one, and reads the visibility it
  // answers.
  private async visibility(method: string, s: VisibilityStatement, query: string, signal?: AbortSignal, body?: string): Promise<Visibility> {
    await this.signing(signal);
    const r: Request = {
      ...this.fileRequest(method, `v1/files/${toHex(s.dataHash)}/public${query}`, s, signal), ...(body !== undefined && { body, headers: JSON_BODY }),
    };
    const a = record(await this.retrying(() => this.request(r), signal));
    if (typeof a.public !== "boolean" || typeof a.object !== "boolean" || typeof a.accountId !== "string" || typeof a.paidBy !== "string") {
      throw malformed("want public and object, booleans, and accountId and paidBy, strings");
    }
    return { fileId: decimal(a.fileId), public: a.public, object: a.object, accountId: a.accountId, paidBy: a.paidBy };
  }

  // endGrants is DELETE /v1/files/{dataHash}/grants, signed as an
  // EndReadGrants (private-reads-design.md §6.4, §8.4): every grant signed
  // for the signer's file with dataHash so far reads nothing more. The
  // cutoff is the statement's signedAt, capped at the layout's clock.
  async endGrants(dataHash: Uint8Array, signal?: AbortSignal): Promise<GrantsEnded> {
    await this.signing(signal);
    let date: number | undefined;
    const r = { ...this.fileRequest("DELETE", `v1/files/${toHex(dataHash)}/grants`, { kind: "EndReadGrants", dataHash }, signal), onDate: (d: number | undefined) => { date = d; } };
    const a = record(await this.retrying(() => this.request(r), signal));
    return { fileId: decimal(a.fileId), grantsCutoff: new Date(int(a.grantsCutoff) * 1000), ...(date !== undefined && { answeredAt: new Date(date) }) };
  }

  // fileRequest is a request signing s, a statement on its file, on the
  // file's clock. It is made once and retried as it is, so every retry
  // re-sends the signedAt it took.
  private fileRequest(method: string, path: string, s: VisibilityStatement, signal?: AbortSignal): Request {
    return {
      method, path, signal, lagging: true, file: { hash: toHex(s.dataHash), at: 0n, prev: 0n },
      statement: (signedAt) => ({ ...s, signedAt }),
    };
  }

  // link is the relayer's link route for hash (private-reads-design.md
  // §8.2), the hash in lower-case hex without 0x, with query's parameters,
  // escaped.
  link(hash: Uint8Array, query: Record<string, string>): string {
    const u = new URL(`v1/files/${toHex(hash)}`, this.base);
    u.search = new URLSearchParams(query).toString();
    return u.toString();
  }

  // hotTicket is POST /v1/hot/{dataHash} (hot-storage-design.md §3.2),
  // signed as the user's HotDownload when the client has a key, anonymous
  // otherwise, with no x-0g-* header (private-reads-design.md §8.1): a
  // ticket to read the file with dataHash from the hot node of a provider
  // not in ask.avoid, the body carrying ask. NO_HOT_NODE is thrown at once,
  // though it says retry, for the download to judge (§12.1). A ticket naming a chunk size the protocol never uses, one
  // capped below its file's bytes, which no read of the whole file could
  // finish, or a URL that is not https:// nor http:// for a loopback host,
  // is malformed: whoever sees the ticket in it can bill the user.
  async hotTicket(dataHash: Uint8Array, ask: HotAsk, signal?: AbortSignal): Promise<HotTicket> {
    if (this.key) await this.signing(signal);
    const { avoid, grant, objectList, owner, fileId } = ask;
    const body = JSON.stringify({
      ...(avoid.length > 0 && { avoid: avoid.map(String) }), ...(grant && { grant }),
      ...(objectList && objectList.length > 0 && { objectList: Buffer.from(objectList).toString("base64") }), ...(owner && { owner }),
      ...(fileId && { fileId: fileId.toString() }),
    });
    const passes = (e: unknown) => isRelayerTransient(e) && (e as RelayerError).answer.reason !== "NO_HOT_NODE";
    const a = record(await this.retrying(() => this.request({
      method: "POST", path: `v1/hot/${toHex(dataHash)}`, body, headers: JSON_BODY, signal,
      ...(this.key && { statement: (signedAt: bigint): Statement => ({ kind: "HotDownload", dataHash, signedAt }) }),
    }), signal, passes));
    const chunkSize = BigInt(int(a.chunkSize));
    if (chunkSize <= 0n || chunkSize > BigInt(MAX_CHUNK_SIZE)) throw malformed(`a ticket for ${chunkSize}-byte chunks`);
    const fileSize = BigInt(int(a.fileSize));
    const maxBytes = BigInt(int(a.maxBytes));
    if (maxBytes < fileSize) throw malformed(`a ticket capped at ${maxBytes} bytes for a ${fileSize}-byte file`);
    if (typeof a.url !== "string" || !URL.canParse(a.url) || !confidential(new URL(a.url))) {
      throw malformed("a ticket's URL is not https://, nor http:// for a loopback host");
    }
    return { url: a.url, providerId: decimal(a.providerId), fileSize, maxBytes, chunkSize, expiresAt: new Date(int(a.expiresAt) * 1000) };
  }

  // standing is GET /v1/standing (storage-accounts-design.md §6, §13): the
  // standing of the user's key, signed as a Standing statement, checked as
  // the layout's is (checkStanding); its payer's figures, for an owner, each
  // a bigint from a safe integer, but the runway (runway). onDate is told the
  // answer's Date.
  async standing(signal?: AbortSignal, onDate?: (date: number | undefined) => void): Promise<Standing> {
    await this.signing(signal);
    const a = record(await this.retrying(() => this.request({
      method: "GET", path: "v1/standing", signal, statement: (signedAt) => ({ kind: "Standing", signedAt }), ...(onDate && { onDate }),
    }), signal));
    for (const k of ["accountId", "principalId", "keyId", "verdict", "reason"] as const) {
      if (typeof a[k] !== "string") throw malformed(`want ${k}, a string`);
    }
    if (typeof a.emailBound !== "boolean") throw malformed("want emailBound, a boolean");
    const [resetsAt, unpaidSince, reclaimAt] = [integer(a.resetsAt), integer(a.unpaidSince), integer(a.reclaimAt)];
    const s: Standing = {
      accountId: a.accountId as string, principalId: a.principalId as string, keyId: a.keyId as string, verdict: a.verdict as Standing["verdict"], emailBound: a.emailBound,
    };
    if (a.reason !== "") s.reason = a.reason as string;
    if (resetsAt !== 0) s.resetsAt = new Date(resetsAt * 1000);
    if (unpaidSince !== 0) {
      s.unpaidSince = new Date(unpaidSince * 1000);
      s.reclaimAt = new Date(reclaimAt * 1000);
    }
    if (a.allowanceMicros !== undefined) s.allowanceMicros = BigInt(integer(a.allowanceMicros));
    if (a.payer !== undefined) {
      const p = record(a.payer);
      if (typeof p.payerId !== "string") throw malformed("want payer.payerId, a string");
      if (typeof p.lasts !== "boolean") throw malformed("want payer.lasts, a boolean");
      s.payer = {
        payerId: p.payerId, liveMicros: BigInt(integer(p.liveMicros)), recurringMicros: BigInt(integer(p.recurringMicros)),
        runwaySecs: runway(p.runwaySecs), lasts: p.lasts,
      };
    }
    return checkStanding(s);
  }

  // prices is GET /v1/prices (storage-accounts-design.md §9, §13): the
  // prices in effect and the copies each byte is held in, as the layout's
  // GetPrices answers them; an open read, retried as the others, riding out
  // the relayer's 503 while no price is recorded.
  async prices(signal?: AbortSignal): Promise<Prices> {
    const a = record(await this.retrying(() => this.request({ method: "GET", path: "v1/prices", signal }), signal));
    return { storageMicrosPerTiBHour: BigInt(int(a.storageMicrosPerTibHour)), hotMicrosPerGiB: BigInt(int(a.hotMicrosPerGib)), replicas: int(a.replicas) };
  }

  // hotStream is a GET of a hot ticket's URL (hot-storage-design.md §3.3):
  // the response streaming the file, unread, from byte from, a Range unless
  // from is 0, against etag, an If-Match, when given. It is made once,
  // through the dispatcher that waits hotHeaderTimeoutMs for its headers: a
  // hot node that fails is left for another (§3.5). Its failures name the
  // node by its host, never the URL, whose ticket bills the user to whoever
  // sees it.
  async hotStream(url: string, from: bigint, etag: string | undefined, signal?: AbortSignal): Promise<Response> {
    const headers: Record<string, string> = {};
    if (from > 0n) headers.range = `bytes=${from}-`;
    if (etag !== undefined) headers["if-match"] = etag;
    return this.answer("GET", url, headers, undefined, signal, { agent: this.hotAgent, who: `hot node ${new URL(url).host}` });
  }

  // close closes the client's connections.
  async close(): Promise<void> {
    await Promise.all([this.agent.close(), this.hotAgent.close()]);
  }

  // retrying makes call until it succeeds, riding out what may pass when
  // made again (passes, by default isRelayerTransient): after each such
  // failure it waits the answer's Retry-After or the SDK's backoff, the
  // longer, for as long as controlPlaneWaitMs allows, as a layout call
  // rides out a restart. The last failure is thrown as it came.
  private async retrying<T>(call: () => Promise<T>, signal?: AbortSignal, passes: (e: unknown) => boolean = isRelayerTransient): Promise<T> {
    const t = this.tuning;
    const deadline = Date.now() + t.controlPlaneWaitMs;
    let backoff = t.controlPlaneBackoffMs;
    for (;;) {
      try {
        return await call();
      } catch (e) {
        const pause = passes(e) ? Math.max(backoff, (e as RelayerError).retryAfterMs) : Infinity;
        if (Date.now() + pause > deadline) throw e;
        await sleep(pause, signal);
        backoff = Math.min(2 * backoff, t.controlPlaneMaxBackoffMs);
      }
    }
  }

  // request makes one request and answers its JSON. A statement refused as
  // stale corrects the signing clock from the answer's Date and, when that
  // changes signedAt, is signed and sent once more; so is a delete's refused
  // as signed before its file, when the correction moves signedAt later. A
  // file's statement takes its signedAt on the file's clock once; a
  // corrected one replaces it there. Refused AUTHORIZATION_MISMATCH with the
  // file's changedAt, it is signed once more, at once, past it, and that
  // re-sign, refused AUTHORIZATION_EXPIRED as ahead of the window, is sent
  // again unchanged, backing off, until accepted or controlPlaneWaitMs ends
  // (private-reads-design.md §5.3, §12.1).
  private async request(r: Request): Promise<unknown> {
    let backoff = this.tuning.controlPlaneBackoffMs;
    for (let again = false; ; again = true) {
      const headers: Record<string, string> = { ...r.headers };
      let signedAt: bigint | undefined;
      const fs = r.file;
      if (r.statement) {
        if (!this.key) throw new UsageError("a relayed upload or delete needs userKey");
        signedAt = this.signedAt();
        if (fs) {
          if (fs.at === 0n) [fs.at, fs.prev] = this.fileSignedAt(fs.hash, 0n);
          signedAt = fs.at;
        }
        headers["x-0g-signature"] = "0x" + toHex(sign(this.domain, r.statement(signedAt), this.key));
        headers["x-0g-signed-at"] = signedAt.toString();
      }
      try {
        return await this.send(r.method, r.path, headers, r.body, r.signal, r.onDate);
      } catch (e) {
        if (signedAt === undefined || !(e instanceof RelayerError)) throw e;
        const reason = e.answer.reason;
        if (fs && reason === "AUTHORIZATION_MISMATCH" && e.answer.changedAt !== undefined && fs.resignedAt === undefined) {
          // Signed once more, at once, past the file's changedAt (§5.3).
          this.correct(e.date);
          [fs.at, fs.prev] = this.fileSignedAt(fs.hash, BigInt(e.answer.changedAt) + 1n);
          fs.resignedAt = Date.now();
          continue;
        }
        if (fs?.resignedAt !== undefined) {
          // That re-sign, refused as ahead of the window, is sent again
          // unchanged, backing off, until the window reaches it.
          if (reason !== "AUTHORIZATION_EXPIRED" || Date.now() - fs.resignedAt + backoff > this.tuning.controlPlaneWaitMs) throw e;
          await sleep(backoff, r.signal);
          backoff = Math.min(2 * backoff, this.tuning.controlPlaneMaxBackoffMs);
          continue;
        }
        if (again || e.date === undefined) throw e;
        if (reason !== "AUTHORIZATION_EXPIRED" && !(reason === "AUTHORIZATION_MISMATCH" && r.lagging)) throw e;
        this.correct(e.date);
        const resigned = this.signedAt();
        if (reason === "AUTHORIZATION_EXPIRED" ? resigned === signedAt : resigned <= signedAt) throw e;
        if (fs) {
          // The refused signedAt was never applied: the corrected clock,
          // which may be behind it, replaces it on the file's clock.
          const s = resigned > fs.prev + 1n ? resigned : fs.prev + 1n;
          this.fileReSign(fs.hash, fs.at, s);
          fs.at = s;
        }
      }
    }
  }

  // correct sets the signing clock to the relayer's, by an answer's Date.
  private correct(date: number | undefined): void {
    if (date !== undefined) this.skewMs = date - this.now();
  }

  // fileSignedAt takes a signedAt for a statement on file: the signing
  // clock, or now in its place, past the file's last and at least floor. It
  // answers it and the file's last before it, and records it as the last.
  private fileSignedAt(file: string, floor: bigint, now = this.signedAt()): [bigint, bigint] {
    const prev = this.lastSigned.get(file) ?? 0n;
    const s = [now, prev + 1n, floor].reduce((a, b) => (a > b ? a : b));
    this.lastSigned.set(file, s);
    return [s, prev];
  }

  // fileReSign replaces old, a signedAt on file refused and never applied,
  // with s: the file's last becomes s while it is still old, else the later
  // of the two, as another call has signed since.
  private fileReSign(file: string, old: bigint, s: bigint): void {
    const last = this.lastSigned.get(file) ?? 0n;
    this.lastSigned.set(file, last === old || s > last ? s : last);
  }

  // signedAt is the signing clock's unix seconds.
  private signedAt(): bigint {
    return BigInt(Math.floor(this.clock() / 1000));
  }

  // clock is the signing clock, in ms: the relayer's, as best known, the
  // local clock corrected by the last stale refusal's Date.
  clock(): number {
    return this.now() + this.skewMs;
  }

  // send sends one request and answers its JSON, or throws as answer does;
  // a success whose body could not be read, or is not JSON, as status 0. A
  // success's Date goes to onDate.
  private async send(method: string, path: string, headers: Record<string, string>, body: string | Uint8Array | undefined, signal?: AbortSignal,
    onDate?: (date: number | undefined) => void): Promise<unknown> {
    const res = await this.answer(method, path, headers, body, signal);
    onDate?.(dateOf(res));
    let text: string;
    try {
      text = await res.text();
    } catch (e) {
      signal?.throwIfAborted();
      throw RelayerError.unreachable(e);
    }
    try {
      return JSON.parse(text);
    } catch (e) {
      throw RelayerError.unreachable(e);
    }
  }

  // answer sends one request and answers its response, unread, once it is a
  // success; anything else it throws as a RelayerError: a refusal, or status
  // 0 when no answer came back or it could not be read. A redirect is
  // refused, never followed: following it would send the request's
  // signature and permission, or a hot ticket, wherever it points, maybe in
  // the clear. via is the dispatcher it goes through, and who its errors
  // name ("": the relayer); path is resolved against the relayer's URL, so
  // an absolute URL, a hot node's, is sent as it is.
  private async answer(method: string, path: string, headers: Record<string, string>, body: string | Uint8Array | undefined, signal?: AbortSignal,
    via: { agent: Agent; who: string } = { agent: this.agent, who: "" }): Promise<Response> {
    let res: Response;
    let text: string;
    try {
      res = await fetch(new URL(path, this.base), {
        method, headers, dispatcher: via.agent, redirect: "manual", ...(body !== undefined && { body }), ...(signal && { signal }),
      });
      if (res.status >= 200 && res.status < 300) return res;
      text = await res.text();
    } catch (e) {
      signal?.throwIfAborted();
      throw via.who ? RelayerError.unreachable(e, `the ${via.who}`) : RelayerError.unreachable(e);
    }
    const when = dateOf(res);
    const named = (message: string) => (via.who ? `${via.who}: ${message}` : message);
    if (res.status >= 300 && res.status < 400) {
      const message = named(`redirected to ${JSON.stringify(res.headers.get("location"))}: not followed, as the request's signature would go with it`);
      throw new RelayerError(res.status, { code: "Unknown", reason: "", message, retry: false }, 0, when);
    }
    const a = answerOf(res.status, text);
    throw new RelayerError(res.status, { ...a, message: named(a.message) }, retryAfterMs(res.headers.get("retry-after")), when);
  }
}

const JSON_BODY = { "content-type": "application/json" };

// uploadOf is the Upload statement over c, for a signedAt.
const uploadOf = (c: Content) => (signedAt: bigint): Statement =>
  ({ kind: "Upload", ...(c.owner && { owner: c.owner }), ...(c.label && { label: c.label }), dataHash: c.dataHash, fileSize: c.fileSize, signedAt });

// grantPath is the grant route's path for grantee and label.
const grantPath = (grantee: string, label: Uint8Array) =>
  `v1/grants/${encodeURIComponent(grantee)}${label.length > 0 ? `?label=${toHex(label)}` : ""}`;

// grantOf reads a grant as the relayer answers one.
function grantOf(v: unknown): UploadGrant {
  const g = record(v);
  if (typeof g.grantee !== "string") throw malformed("want grantee, a string");
  if (typeof g.label !== "string" || !/^([0-9a-f]{2})*$/.test(g.label)) throw malformed(`${JSON.stringify(g.label)} is not a label`);
  return { grantee: g.grantee, label: new Uint8Array(Buffer.from(g.label, "hex")), dailyByteCap: decimal(g.dailyByteCap), createdAt: new Date(int(g.createdAt) * 1000), usedToday: decimal(g.usedToday) };
}

// logReaderPath is the log-reader route's path for reader and label.
const logReaderPath = (reader: string, label: Uint8Array) => `v1/log-readers/${encodeURIComponent(reader)}?label=${toHex(label)}`;

// logReaderOf reads a log reader as the relayer answers one.
function logReaderOf(v: unknown): LogReaderGrant {
  const g = record(v);
  if (typeof g.reader !== "string") throw malformed("want reader, a string");
  if (typeof g.label !== "string" || !/^([0-9a-f]{2})+$/.test(g.label)) throw malformed(`${JSON.stringify(g.label)} is not a log reader's label`);
  return { reader: g.reader, label: new Uint8Array(Buffer.from(g.label, "hex")), createdAt: new Date(int(g.createdAt) * 1000) };
}

// listedUploadOf reads an upload a listing names.
function listedUploadOf(v: unknown): ListedUpload {
  const u = record(v);
  if (u.status !== "pending" && u.status !== "available") throw malformed(`${JSON.stringify(u.status)} is not an upload's status`);
  if (typeof u.uploaderAccount !== "string" || typeof u.uploaderKey !== "string" || !isAddress(u.uploaderKey)) throw malformed("want uploaderAccount, a string, and uploaderKey, an address");
  if (typeof u.dataHash !== "string" || !/^[0-9a-f]{64}$/.test(u.dataHash)) throw malformed(`${JSON.stringify(u.dataHash)} is not a data hash`);
  if (typeof u.chunkHashes !== "string") throw malformed("want chunkHashes, base64");
  const leaves = Buffer.from(u.chunkHashes, "base64");
  if (leaves.length % 32 !== 0) throw malformed(`chunk hashes of ${leaves.length} bytes`);
  return {
    fileId: decimal(u.fileId), startPos: decimal(u.startPos), available: u.status === "available", uploaderAccount: u.uploaderAccount, uploaderKey: getAddress(u.uploaderKey),
    size: BigInt(int(u.fileSize)), dataHash: u.dataHash, chunkHashes: unpack(new Uint8Array(leaves)), submittedAt: new Date(int(u.submittedAt) * 1000),
  };
}

// movedJSON is a moved map on the wire, in chunk order.
const movedJSON = (m: Map<number, bigint>) => [...m].sort((a, b) => a[0] - b[0]).map(([i, pos]) => [i, pos.toString()]);

// answerOf reads a refusal's body (relayer-design.md §6.5). One that is not
// the API's JSON came from something in front of the relayer, a proxy's 502
// say: a 502, 503 or 504 then may pass when made again.
function answerOf(status: number, text: string): RelayerAnswer {
  let a: Record<string, unknown>;
  try {
    a = record(JSON.parse(text));
    if (typeof a.code !== "string" || typeof a.reason !== "string" || typeof a.message !== "string" || typeof a.retry !== "boolean") throw new Error();
  } catch {
    const passes = status === 502 || status === 503 || status === 504;
    return { code: passes ? "Unavailable" : "Unknown", reason: "", message: `HTTP ${status}: ${text.slice(0, 200)}`, retry: passes };
  }
  return {
    code: a.code, reason: a.reason, message: a.message, retry: a.retry,
    ...(typeof a.accountReason === "string" && { accountReason: a.accountReason }),
    ...(a.resetsAt !== undefined && { resetsAt: int(a.resetsAt) }),
    ...(typeof a.consoleUrl === "string" && { consoleUrl: a.consoleUrl }),
    ...(a.stored !== undefined && { stored: ranges(a.stored) }),
    ...(a.moved !== undefined && { moved: movedOf(a.moved) }),
    ...(a.missing !== undefined && { missing: ranges(a.missing) }),
    ...(a.changedAt !== undefined && { changedAt: int(a.changedAt) }),
  };
}

// dateOf is res's Date, unix ms; undefined without one.
function dateOf(res: Response): number | undefined {
  const date = Date.parse(res.headers.get("date") ?? "");
  return Number.isNaN(date) ? undefined : date;
}

// retryAfterMs reads a Retry-After of whole seconds; 0 when absent.
function retryAfterMs(v: string | null): number {
  const s = Number(v ?? "");
  return Number.isInteger(s) && s > 0 ? s * 1000 : 0;
}

// The API's JSON (relayer-design.md §6): file ids and positions are decimal
// strings, sizes and counts numbers, chunk ranges [[from, to], …] and moved
// chunks [[chunk, "position"], …]. An answer of another shape is the
// relayer's fault, a StorageError.

function malformed(what: string): StorageError {
  return new StorageError(`the relayer's answer is malformed: ${what}`);
}

function record(v: unknown): Record<string, unknown> {
  if (typeof v !== "object" || v === null || Array.isArray(v)) throw malformed("want an object");
  return v as Record<string, unknown>;
}

function int(v: unknown): number {
  if (!Number.isSafeInteger(v) || (v as number) < 0) throw malformed(`${JSON.stringify(v)} is not a count`);
  return v as number;
}

// integer is v, a safe integer of either sign: what it may be is checked
// where it is used.
function integer(v: unknown): number {
  if (!Number.isSafeInteger(v)) throw malformed(`${JSON.stringify(v)} is not an integer`);
  return v as number;
}

// runway is v, a payer's runway in seconds: any non-negative integral
// number, since the layout saturates it at MaxInt64 by design, past what a
// double holds exactly.
function runway(v: unknown): bigint {
  if (!Number.isInteger(v) || (v as number) < 0) throw malformed(`${JSON.stringify(v)} is not a runway`);
  return BigInt(v as number);
}

function decimal(v: unknown): bigint {
  if (typeof v !== "string" || !/^[0-9]+$/.test(v)) throw malformed(`${JSON.stringify(v)} is not a decimal string`);
  return BigInt(v);
}

// within refuses chunk ranges a relayer named outside a file of chunks
// chunks, each 0 <= from < to <= chunks: an upload indexes its leaves by
// them.
export function within(rs: ChunkRange[], chunks: number): ChunkRange[] {
  for (const [from, to] of rs) {
    if (!(from < to && to <= chunks)) throw malformed(`chunks [${from}, ${to}) are not a range of a file of ${chunks}`);
  }
  return rs;
}

function ranges(v: unknown): ChunkRange[] {
  if (!Array.isArray(v)) throw malformed("want chunk ranges");
  return v.map((r) => {
    if (!Array.isArray(r) || r.length !== 2) throw malformed("want a chunk range [from, to]");
    return [int(r[0]), int(r[1])];
  });
}

function movedOf(v: unknown): Map<number, bigint> {
  if (!Array.isArray(v)) throw malformed("want moved chunks");
  return new Map(v.map((p) => {
    if (!Array.isArray(p) || p.length !== 2) throw malformed("want a moved chunk [chunk, position]");
    return [int(p[0]), decimal(p[1])];
  }));
}
