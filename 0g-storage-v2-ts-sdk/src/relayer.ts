import { MAX_CHUNK_SIZE } from "./layout.js";
import { getAddress, isAddress } from "ethers";
import { Agent, fetch, type Response } from "undici";
import type { Deletion, Listing } from "./client.js";
import { toHex } from "./datahash.js";
import { RelayerError, StorageError, UsageError, isRelayerTransient, type ChunkRange, type RelayerAnswer } from "./errors.js";
import { NAME, VERSION, sign, type Domain, type Statement } from "./relayauth.js";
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
  const loopback = u.hostname === "localhost" || u.hostname === "[::1]" || /^127\.\d+\.\d+\.\d+$/.test(u.hostname);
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
// hash and size.
export interface Content {
  dataHash: Uint8Array;
  fileSize: bigint;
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
// read, its cap, over every stream on it; the chunk size; and when the
// ticket expires.
export interface HotTicket {
  url: string;
  providerId: bigint;
  fileSize: bigint;
  maxBytes: bigint;
  chunkSize: bigint;
  expiresAt: Date;
}

// Request is one request to the relayer: statement, when given, is what the
// request is signed with for a signedAt; lagging marks a delete, which the
// layout refuses as signed before its file when the signing clock lags.
interface Request {
  method: string;
  path: string;
  body?: string | Uint8Array;
  headers?: Record<string, string>;
  statement?: (signedAt: bigint) => Statement;
  lagging?: boolean;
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

  // info is GET /v1/info. The domain it names is kept for checkDomain.
  async info(signal?: AbortSignal): Promise<RelayerInfo> {
    const a = record(await this.retrying(() => this.request({ method: "GET", path: "v1/info", signal }), signal));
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

  // signing is what a begin, a delete, a hot ticket or a standing needs
  // before it is sent: the user's key, and a relayer of the client's own
  // domain.
  private async signing(signal?: AbortSignal): Promise<void> {
    if (!this.key) throw new UsageError("a relayed upload, delete, hot download, standing or listing needs userKey");
    await this.checkDomain(signal);
  }

  // begin is POST /v1/uploads (relayer-design.md §5.1): it reserves the
  // file, resumes it (resume, or a non-empty moved map, has the relayer probe
  // which chunks are stored, the moved ones where they moved), or answers a
  // dedup. chunkHashes are the file's leaves, packed. An answer cutting the
  // file into other chunks than its leaves, or naming missing chunks outside
  // them, is malformed.
  async begin(c: Content, chunkHashes: Uint8Array, resume: boolean, moved: Map<number, bigint>, signal?: AbortSignal): Promise<Begun> {
    await this.signing(signal);
    const body = JSON.stringify({
      fileSize: Number(c.fileSize), dataHash: toHex(c.dataHash), chunkHashes: Buffer.from(chunkHashes).toString("base64"),
      ...(resume && { resume: true }), ...(moved.size > 0 && { moved: movedJSON(moved) }),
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
        return { fileId: decimal(f.fileId), dataHash: f.dataHash, size: BigInt(int(f.fileSize)), availableAt: new Date(int(f.availableAt) * 1000) };
      }),
      ...(a.next !== undefined && { next: decimal(a.next) }),
    };
  }

  // delete is DELETE /v1/files/{dataHash}: the signer's file with dataHash,
  // signed as a Delete.
  async delete(dataHash: Uint8Array, signal?: AbortSignal): Promise<Deletion> {
    await this.signing(signal);
    const a = record(await this.retrying(() => this.request({
      method: "DELETE", path: `v1/files/${toHex(dataHash)}`, signal, lagging: true,
      statement: (signedAt) => ({ kind: "Delete", dataHash, signedAt }),
    }), signal));
    return { fileId: decimal(a.fileId), deletedAt: new Date(int(a.deletedAt) * 1000), deletedNow: a.deletedNow === true, erasing: BigInt(int(a.erasing)) };
  }

  // fileInfo is GET /v1/files/{dataHash}/info: the size of the available
  // file with dataHash, and the chunks it is cut into, by which a download
  // checks it against its data hash (relayer-design.md §6.3). An answer
  // naming a chunk size the protocol never uses is malformed: the check
  // buffers a chunk.
  async fileInfo(dataHash: Uint8Array, signal?: AbortSignal): Promise<{ fileSize: bigint; chunkSize: bigint }> {
    const a = record(await this.retrying(() => this.request({ method: "GET", path: `v1/files/${toHex(dataHash)}/info`, signal }), signal));
    const chunkSize = BigInt(int(a.chunkSize));
    if (chunkSize <= 0n || chunkSize > BigInt(MAX_CHUNK_SIZE)) throw malformed(`a ${chunkSize}-byte chunk`);
    return { fileSize: BigInt(int(a.fileSize)), chunkSize };
  }

  // stream is GET /v1/files/{dataHash}: the response streaming the file,
  // unread, from byte from, a Range unless from is 0, against etag, an
  // If-Match, when given. The request is made again while its answer may
  // pass, as every request is.
  async stream(dataHash: Uint8Array, from: bigint, etag: string | undefined, signal?: AbortSignal): Promise<Response> {
    const headers: Record<string, string> = {};
    if (from > 0n) headers.range = `bytes=${from}-`;
    if (etag !== undefined) headers["if-match"] = etag;
    return this.retrying(() => this.answer("GET", `v1/files/${toHex(dataHash)}`, headers, undefined, signal), signal);
  }

  // hotTicket is POST /v1/hot/{dataHash}, signed as the user's HotDownload
  // (hot-storage-design.md §3.2): a ticket to read the file with dataHash
  // from the hot node of a provider not in avoid. NO_HOT_NODE is thrown at
  // once, though it says retry: the relayer has no node left to offer
  // (§11.1). A ticket naming a chunk size the protocol never uses, one
  // capped below its file's bytes, which no read of the whole file could
  // finish, or a URL that is not https:// nor http:// for a loopback host,
  // is malformed: whoever sees the ticket in it can bill the user.
  async hotTicket(dataHash: Uint8Array, avoid: bigint[], signal?: AbortSignal): Promise<HotTicket> {
    await this.signing(signal);
    const body = JSON.stringify(avoid.length > 0 ? { avoid: avoid.map(String) } : {});
    const passes = (e: unknown) => isRelayerTransient(e) && (e as RelayerError).answer.reason !== "NO_HOT_NODE";
    const a = record(await this.retrying(() => this.request({
      method: "POST", path: `v1/hot/${toHex(dataHash)}`, body, headers: JSON_BODY, signal,
      statement: (signedAt) => ({ kind: "HotDownload", dataHash, signedAt }),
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
  // a bigint from a safe integer, but the runway (runway).
  async standing(signal?: AbortSignal): Promise<Standing> {
    await this.signing(signal);
    const a = record(await this.retrying(() => this.request({
      method: "GET", path: "v1/standing", signal, statement: (signedAt) => ({ kind: "Standing", signedAt }),
    }), signal));
    for (const k of ["accountId", "principalId", "keyId", "verdict", "reason"] as const) {
      if (typeof a[k] !== "string") throw malformed(`want ${k}, a string`);
    }
    const resetsAt = integer(a.resetsAt);
    const s: Standing = { accountId: a.accountId as string, principalId: a.principalId as string, keyId: a.keyId as string, verdict: a.verdict as Standing["verdict"] };
    if (a.reason !== "") s.reason = a.reason as string;
    if (resetsAt !== 0) s.resetsAt = new Date(resetsAt * 1000);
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
  // as signed before its file, when the correction moves signedAt later.
  private async request(r: Request): Promise<unknown> {
    for (let again = false; ; again = true) {
      const headers: Record<string, string> = { ...r.headers };
      let signedAt: bigint | undefined;
      if (r.statement) {
        if (!this.key) throw new UsageError("a relayed upload or delete needs userKey");
        signedAt = this.signedAt();
        headers["x-0g-signature"] = "0x" + toHex(sign(this.domain, r.statement(signedAt), this.key));
        headers["x-0g-signed-at"] = signedAt.toString();
      }
      try {
        return await this.send(r.method, r.path, headers, r.body, r.signal);
      } catch (e) {
        if (again || signedAt === undefined || !(e instanceof RelayerError) || e.date === undefined) throw e;
        const reason = e.answer.reason;
        if (reason !== "AUTHORIZATION_EXPIRED" && !(reason === "AUTHORIZATION_MISMATCH" && r.lagging)) throw e;
        this.skewMs = e.date - this.now();
        const resigned = this.signedAt();
        if (reason === "AUTHORIZATION_EXPIRED" ? resigned === signedAt : resigned <= signedAt) throw e;
      }
    }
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
  // a success whose body could not be read, or is not JSON, as status 0.
  private async send(method: string, path: string, headers: Record<string, string>, body: string | Uint8Array | undefined, signal?: AbortSignal): Promise<unknown> {
    const res = await this.answer(method, path, headers, body, signal);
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
    const date = Date.parse(res.headers.get("date") ?? "");
    const when = Number.isNaN(date) ? undefined : date;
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
const uploadOf = (c: Content) => (signedAt: bigint): Statement => ({ kind: "Upload", dataHash: c.dataHash, fileSize: c.fileSize, signedAt });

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
  };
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
