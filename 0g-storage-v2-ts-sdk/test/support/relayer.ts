import * as http from "node:http";
import type { AddressInfo } from "node:net";
import { dataHashOf, equal, leaf, root, unpack } from "../../src/datahash.js";
import { NAME, VERSION, digest, type Domain, type Statement } from "../../src/relayauth.js";
import { recoverSigner } from "./sigs.js";
import { hex, unhex } from "./vectors.js";

// FakeUpload is an upload as the fake relayer keeps it: whom it is for, where each stored
// chunk is and its bytes, the positions issued to the file, and how many
// permissions were minted for it (each begin mints one).
export interface FakeUpload {
  fileId: bigint;
  user: string;
  // The owner and the label its begin named and signed: "" and empty for
  // the signer's own unlabelled upload.
  owner: string;
  label: Uint8Array;
  dataHash: Uint8Array;
  size: bigint;
  leaves: Uint8Array[];
  startPos: bigint;
  stored: Map<number, bigint>;
  bytes: Map<number, Uint8Array>;
  issued: Set<bigint>;
  minted: number;
  status: "PENDING" | "AVAILABLE";
  deleted: boolean;
}

// Refusal is an answer of the relayer's other than success (§6.5).
export interface Refusal {
  status: number;
  code: string;
  reason: string;
  retry?: boolean;
  retryAfter?: number;
  missing?: [number, number][];
  accountReason?: string;
  resetsAt?: number;
  consoleUrl?: string;
  changedAt?: number;
}

// TicketAsk is what a hot ticket request carried: its signer, none when
// anonymous (sent with neither signature header); the providers it avoided;
// its body's grant, owner, file id and object list; and when the fake
// received it, on its own clock.
export interface TicketAsk {
  user?: string;
  anonymous: boolean;
  avoid: bigint[];
  grant?: string;
  owner?: string;
  fileId?: bigint;
  objectList?: Uint8Array;
  at: number;
}

// FakeVisibility is one file's visibility row as the fake keeps it: whether
// it is public, and as an object; the account that pays for its downloads,
// "" each reader's own, and when the last agreement to pay for it, or stop,
// was signed (absent for none); when it last changed and its grant cutoff,
// unix seconds, 0 for never and none.
export interface FakeVisibility {
  public: boolean;
  object: boolean;
  paidBy: string;
  payerSignedAt?: number;
  changedAt: number;
  grantsCutoff: number;
}

// FakeGrant is an upload grant as the fake keeps it: the signer who made
// it, its grantee and label, its daily cap (0 uncapped), when it was first
// made, unix seconds, and the bytes admitted under it today.
export interface FakeGrant {
  user: string;
  grantee: string;
  label: Uint8Array;
  dailyByteCap: bigint;
  createdAt: number;
  usedToday: bigint;
}

// FakeLogReader is a log reader as the fake keeps it: the signer who made
// it, its reader and label, and when it was first made, unix seconds.
export interface FakeLogReader {
  user: string;
  reader: string;
  label: Uint8Array;
  createdAt: number;
}

// VisibilityKind is the statement a visibility request is signed with.
export type VisibilityKind = "Publish" | "PublishObject" | "Unpublish" | "EndReadGrants";

// VisibilityPlan answers a visibility request: with applied the change is
// made as the fake makes it, then refuse answered, as a reply lost after the
// layout applied it; without, refuse is answered with nothing changed.
export interface VisibilityPlan {
  refuse?: Refusal;
  applied?: boolean;
}

// accountId is the account id the fake gives user's account, which it does
// not otherwise know: a UUID ending in the address's last 12 hex digits.
export function accountId(user: string): string {
  return "00000000-0000-4000-8000-" + user.slice(-12).toLowerCase();
}

// PartPlan is how the fake answers a part: it stores the part's first store
// chunks (all by default), each at its reservation position or where move
// says, waits for hold and delayMs, then answers success, or refuse with
// what it stored, or hangs up without an answer.
export interface PartPlan {
  store?: number;
  move?: Map<number, bigint>;
  hold?: Promise<void>;
  delayMs?: number;
  refuse?: Refusal;
  hangUp?: boolean;
}

// DownloadPlan is how a hot node answers a download's request: with body in
// place of the file's bytes from the byte asked for; declaring length bytes,
// or no length at all with -1; answering etag as its ETag, or none with
// noEtag, If-Match checked against it unless ignoreIfMatch; written in
// pieces of split's sizes, each flushed apart; the stream cut after cutAt
// bytes, or left silent after stallAt until the client hangs up. It may
// also refuse, hang up with no answer, as a dead node does, or stay mute,
// headers neither, until the client hangs up.
export interface DownloadPlan {
  refuse?: Refusal;
  hangUp?: boolean;
  mute?: boolean;
  body?: Uint8Array;
  length?: number;
  etag?: string;
  noEtag?: boolean;
  ignoreIfMatch?: boolean;
  split?: number[];
  cutAt?: number;
  stallAt?: number;
}

// FakeHotNode is a hot node the fake hands tickets for: its provider id,
// and its own server, which serves a stored file to a GET carrying one of
// its tickets for that file; any other ticket is refused 401
// TICKET_INVALID.
export interface FakeHotNode {
  providerId: bigint;
  url: string;
  server: http.Server;
}

// FakeRelayer is the relayer's HTTP API in memory, over a layout it models
// simply: it checks every statement's signature and freshness on its own
// clock, a part's permission and its chunks against their leaves, and
// probes a completion with the moved map it is given. A file is its
// uploader's under the owner and label its begin named; every by-hash call
// but a delete, and the listing, address unlabelled files only. It hands
// tickets for its hot nodes, the first added that a request does not avoid.
export class FakeRelayer {
  chunkSize = 4n;
  maxFileSize = 1n << 30n;
  maxPartBytes = 256 << 20;
  readonly domain: Domain = { chainId: 16602n, verifyingContract: "0x8A3366F6E2F44DaDa740Ea725C24F11a180CCEcD" };
  // The relayer's clock, ahead of the local one.
  skewMs = 0;
  readonly uploads: FakeUpload[] = [];
  // Each call, as "begin", "part <from>", "complete", "delete", "list",
  // "ticket", "standing" or "prices".
  readonly calls: string[] = [];
  readonly begins: { resume: boolean; moved: [number, string][] }[] = [];
  readonly completes: [number, string][][] = [];
  // The permission each part carried, by the begin that minted it (1 first).
  readonly partMints: number[] = [];
  partsInFlight = 0;
  maxPartsInFlight = 0;
  onBegin: ((u: FakeUpload) => void) | undefined;
  // beginRefusal, when set, refuses every signed begin before it registers
  // anything, as the layout refusing the submit does.
  beginRefusal: Refusal | undefined;
  // onBegun may change a begin's answer before it is sent.
  onBegun: ((a: Record<string, unknown>) => void) | undefined;
  // onWritten may change a part's answer, or what a part that ended early
  // carries, before it is sent.
  onWritten: ((w: { stored: number[][]; moved: [number, string][] }) => void) | undefined;
  onPart: ((u: FakeUpload, from: number, n: number) => PartPlan | undefined) | undefined;
  onComplete: ((u: FakeUpload) => Refusal | undefined) | undefined;
  onDelete: (() => Refusal | undefined) | undefined;
  // plain404, when set, answers each route ("GET /v1/info") it matches
  // with a plain-text 404, as a server in front of the relayer would.
  plain404: RegExp | undefined;
  // What each delete named beyond its hash: its label (empty for none) and
  // the file id it expected (0 for none).
  readonly deleteAsks: { label: Uint8Array; expectedFileId: bigint }[] = [];
  readonly hotNodes: FakeHotNode[] = [];
  // Each ticket request, as it came.
  readonly ticketAsks: TicketAsk[] = [];
  // What each listing asked for: the signer of its List statement, and its
  // query, as sent.
  readonly listAsks: { user: string; query: string }[] = [];
  // onTicket may refuse a ticket request; onPick may name the provider a
  // ticket is for, even one the ask avoids, as a layout ignoring avoid for
  // an outside reader does; onTicketed may change a ticket's answer before
  // it is sent.
  onTicket: ((ask: TicketAsk) => Refusal | undefined) | undefined;
  onPick: ((ask: TicketAsk, now: number) => bigint | undefined) | undefined;
  onTicketed: ((t: Record<string, unknown>) => void) | undefined;
  // Each file's visibility row, by file id: none is private.
  readonly visibility = new Map<bigint, FakeVisibility>();
  // Each signed visibility request, and each StopPaying: its kind, signer,
  // signedAt, hash and a publish's payer.
  readonly visibilityAsks: { kind: VisibilityKind | "StopPaying"; user: string; signedAt: bigint; dataHash: string; paidBy?: string }[] = [];
  // onVisibility may plan the answer to a visibility request of kind for u.
  onVisibility: ((kind: VisibilityKind, u: FakeUpload) => VisibilityPlan | undefined) | undefined;
  // accountOf names user's account in a visibility answer.
  accountOf: (user: string) => string = accountId;
  // Each hot GET's provider, Range and If-Match, and how the n-th (0 first)
  // is answered.
  readonly hotGets: { provider: bigint; range?: string; ifMatch?: string }[] = [];
  onHotGet: ((provider: bigint, n: number) => DownloadPlan | undefined) | undefined;
  // What GET /v1/standing answers, by the lowercased address of its
  // Standing statement's signer, a payer's figures in it for an owner of an
  // account that pays for itself; another signer serves, unlimited by a
  // budget, with no payer, as a member does. An answer that names no unpaid
  // clock or email state is of a paid account with its email bound.
  readonly standings = new Map<string, Record<string, unknown>>();
  // standingRefusal, when set, answers every standing with it instead.
  standingRefusal: Refusal | undefined;
  // What GET /v1/prices answers anyone, after pricesRefusals, each answered
  // to one request in turn.
  prices: Record<string, unknown> = { storageMicrosPerTibHour: 0, hotMicrosPerGib: 0, replicas: 0 };
  readonly pricesRefusals: Refusal[] = [];
  // The upload grants made, in the order first made; each grant or revoke
  // as it came, its signer recovered from the statement over its grantee,
  // label and cap; each listing's query; at most grantsPageSize grants a
  // page; onGrantsPage may change a page before it is sent.
  readonly grants: FakeGrant[] = [];
  readonly grantAsks: { user: string; method: string; grantee: string; query: string; body: string }[] = [];
  readonly listGrantAsks: string[] = [];
  grantsPageSize = 1000;
  onGrantsPage: ((a: { grants: unknown[]; more: boolean }) => void) | undefined;
  // The log readers made, in the order first made; each grant or revoke as
  // it came, its signer recovered from the statement over its reader and
  // label; each listing's query; at most logReadersPageSize a page;
  // onLogReadersPage may change a page before it is sent.
  readonly logReaders: FakeLogReader[] = [];
  readonly logReaderAsks: { user: string; method: string; reader: string; query: string }[] = [];
  readonly listLogReaderAsks: string[] = [];
  logReadersPageSize = 1000;
  onLogReadersPage: ((a: { readers: unknown[]; more: boolean }) => void) | undefined;
  // What GET /v1/uploads answers, or uploadsRefusal instead when set, and
  // each listing as it came, its signer recovered from the statement over
  // its label.
  uploadListing: Record<string, unknown> = { uploads: [], completeThrough: "0", state: "active", erasedThrough: "0", registryId: "00".repeat(16) };
  uploadsRefusal: Refusal | undefined;
  readonly uploadsAsks: { user: string; query: string }[] = [];
  url = "";
  private readonly tickets = new Map<string, { provider: bigint; dataHash: string }>();
  private nextPos = 0n;
  private server: http.Server | undefined;

  async start(): Promise<string> {
    this.server = http.createServer((req, res) => {
      this.handle(req, res).catch((e) => { res.destroy(e as Error); });
    });
    await new Promise<void>((resolve) => this.server!.listen(0, "127.0.0.1", resolve));
    this.url = `http://127.0.0.1:${(this.server.address() as AddressInfo).port}`;
    return this.url;
  }

  async close(): Promise<void> {
    for (const s of [this.server, ...this.hotNodes.map((n) => n.server)]) {
      s?.closeAllConnections();
      await new Promise<void>((resolve) => (s ? s.close(() => resolve()) : resolve()));
    }
  }

  // addHotNode starts a hot node of providerId.
  async addHotNode(providerId: bigint): Promise<FakeHotNode> {
    const server = http.createServer((req, res) => {
      this.hotGet(providerId, req, res).catch((e) => { res.destroy(e as Error); });
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    const n = { providerId, url: `http://127.0.0.1:${(server.address() as AddressInfo).port}`, server };
    this.hotNodes.push(n);
    return n;
  }

  upload(fileId: bigint): FakeUpload {
    return this.uploads.find((u) => u.fileId === fileId)!;
  }

  // serve stores data as an available file, as though uploaded, for
  // downloads to read.
  serve(data: Uint8Array): FakeUpload {
    const cs = Number(this.chunkSize);
    const bytes = new Map<number, Uint8Array>();
    for (let i = 0; i * cs < data.length; i++) bytes.set(i, data.slice(i * cs, (i + 1) * cs));
    const leaves = [...bytes.values()].map((b) => leaf(b));
    const u: FakeUpload = {
      fileId: BigInt(this.uploads.length + 1), user: "0x0", owner: "", label: new Uint8Array(), dataHash: dataHashOf(this.chunkSize, BigInt(data.length), root(leaves)), size: BigInt(data.length),
      leaves, startPos: this.nextPos, stored: new Map(), bytes, issued: new Set(), minted: 0, status: "AVAILABLE", deleted: false,
    };
    this.nextPos += BigInt(leaves.length);
    this.uploads.push(u);
    return u;
  }

  private now(): number {
    return Date.now() + this.skewMs;
  }

  private async handle(req: http.IncomingMessage, res: http.ServerResponse): Promise<void> {
    const chunks: Buffer[] = [];
    for await (const c of req) chunks.push(c as Buffer);
    const body = Buffer.concat(chunks);
    const answer = (status: number, json: unknown, headers: Record<string, string> = {}) => {
      res.writeHead(status, { "content-type": "application/json", date: new Date(this.now()).toUTCString(), ...headers });
      res.end(JSON.stringify(json));
    };
    const refuse = (r: Refusal, extra: Record<string, unknown> = {}) =>
      answer(r.status, { code: r.code, reason: r.reason, message: `refused: ${r.reason || r.code}`, retry: r.retry ?? false, ...(r.missing && { missing: r.missing }),
        ...(r.accountReason && { accountReason: r.accountReason }), ...(r.resetsAt && { resetsAt: r.resetsAt }), ...(r.consoleUrl && { consoleUrl: r.consoleUrl }),
        ...(r.changedAt && { changedAt: r.changedAt }), ...extra },
        r.retryAfter !== undefined ? { "retry-after": String(r.retryAfter) } : {});
    // signer recovers who signed the request's statement s, or refuses it:
    // one with no signature as AUTHORIZATION_MISSING.
    const signer = (s: (signedAt: bigint) => Statement): string | undefined => {
      if (req.headers["x-0g-signature"] === undefined) {
        refuse({ status: 401, code: "PermissionDenied", reason: "AUTHORIZATION_MISSING" });
        return undefined;
      }
      const signedAt = BigInt(req.headers["x-0g-signed-at"] as string);
      if (Math.abs(Number(signedAt) * 1000 - this.now()) > 900_000) {
        refuse({ status: 401, code: "PermissionDenied", reason: "AUTHORIZATION_EXPIRED" });
        return undefined;
      }
      return recoverSigner(digest(this.domain, s(signedAt)), unhex((req.headers["x-0g-signature"] as string).slice(2)));
    };
    const url = new URL(req.url!, "http://relayer");
    const route = `${req.method} ${url.pathname}`;
    if (this.plain404?.test(route)) {
      res.writeHead(404, { "content-type": "text/plain" });
      return void res.end("404 page not found");
    }
    let m: RegExpMatchArray | null;
    if (route === "GET /v1/info") {
      const domain = { name: NAME, version: VERSION, chainId: Number(this.domain.chainId), verifyingContract: this.domain.verifyingContract };
      return answer(200, { chunkSize: Number(this.chunkSize), maxFileSize: Number(this.maxFileSize), maxChunksPerFile: 58254, maxPartBytes: this.maxPartBytes, replicas: 3, domain });
    }
    if (route === "POST /v1/uploads") {
      this.calls.push("begin");
      const b = JSON.parse(body.toString()) as { fileSize: number; dataHash: string; chunkHashes: string; resume?: boolean; moved?: [number, string][]; owner?: string; label?: string };
      this.begins.push({ resume: b.resume === true, moved: b.moved ?? [] });
      const dataHash = unhex(b.dataHash);
      const size = BigInt(b.fileSize);
      const owner = b.owner ?? "";
      const label = unhex(b.label ?? "");
      const user = signer((signedAt) => ({ kind: "Upload", owner, label, dataHash, fileSize: size, signedAt }));
      if (!user) return;
      if (this.beginRefusal) return refuse(this.beginRefusal);
      // Deduped per owner and label, as the layout's key is.
      let u = this.uploads.find((x) => x.user === user && x.owner === owner && equal(x.label, label) && equal(x.dataHash, dataHash) && !x.deleted);
      if (!u) {
        const leaves = unpack(new Uint8Array(Buffer.from(b.chunkHashes, "base64")));
        u = { fileId: BigInt(this.uploads.length + 1), user, owner, label, dataHash, size, leaves, startPos: this.nextPos, stored: new Map(), bytes: new Map(), issued: new Set(), minted: 0, status: "PENDING", deleted: false };
        for (let i = 0; i < leaves.length; i++) u.issued.add(u.startPos + BigInt(i));
        this.nextPos += BigInt(leaves.length);
        this.uploads.push(u);
      }
      this.onBegin?.(u);
      const moved = new Map((b.moved ?? []).map(([i, p]) => [i, BigInt(p)]));
      if ([...moved.values()].some((p) => !u.issued.has(p))) return refuse({ status: 400, code: "InvalidArgument", reason: "MOVED_INVALID" });
      // As Begin's probe: chunk 0 absent decides a fresh upload unless the
      // client says it resumes.
      const probed = b.resume === true || moved.size > 0 || u.stored.get(0) === u.startPos;
      const missing = u.status === "AVAILABLE" ? [] : runs(u.leaves.map((_, i) => !probed || u.stored.get(i) !== (moved.get(i) ?? u.startPos + BigInt(i))));
      const completed = u.status === "PENDING" && missing.length === 0 && u.leaves.length > 0;
      if (completed) u.status = "AVAILABLE";
      const dedup = u.status === "AVAILABLE";
      if (!dedup) u.minted++;
      // A dedup names no position, as the layout's answers none; a begin that
      // completed the upload names the reservation it completed.
      const startPos = dedup && !completed ? 0n : u.startPos;
      const begun: Record<string, unknown> = {
        fileId: String(u.fileId), startPos: String(startPos), chunkSize: Number(this.chunkSize), chunks: u.leaves.length, dedup, completed,
        ...(!dedup && { capability: Buffer.from(`cap-${u.fileId}-${u.minted}`).toString("base64") }), missing,
      };
      this.onBegun?.(begun);
      return answer(200, begun);
    }
    if ((m = route.match(/^PUT \/v1\/uploads\/(\d+)\/chunks\/(\d+)$/))) {
      const u = this.upload(BigInt(m[1]!));
      const from = Number(m[2]!);
      this.calls.push(`part ${from}`);
      const user = signer((signedAt) => ({ kind: "Upload", owner: u.owner, label: u.label, dataHash: u.dataHash, fileSize: u.size, signedAt }));
      if (!user) return;
      const mint = /^cap-\d+-(\d+)$/.exec(Buffer.from(req.headers["x-0g-capability"] as string, "base64").toString());
      this.partMints.push(Number(mint?.[1]));
      if (Number(mint?.[1]) !== u.minted) return refuse({ status: 409, code: "FailedPrecondition", reason: "CAPABILITY_STALE" });
      if (u.status !== "PENDING") return refuse({ status: 409, code: "FailedPrecondition", reason: "NOT_PENDING" });
      if (user !== u.user) return refuse({ status: 401, code: "PermissionDenied", reason: "AUTHORIZATION_MISMATCH" });
      const n = Math.ceil(body.length / Number(this.chunkSize));
      this.partsInFlight++;
      this.maxPartsInFlight = Math.max(this.maxPartsInFlight, this.partsInFlight);
      try {
        const plan = this.onPart?.(u, from, n) ?? {};
        const stored: boolean[] = new Array<boolean>(u.leaves.length).fill(false);
        const moved: [number, string][] = [];
        const written = () => {
          const w = { stored: runs(stored), moved };
          this.onWritten?.(w);
          return w;
        };
        for (let k = 0; k < Math.min(n, plan.store ?? n); k++) {
          const i = from + k;
          const chunk = body.subarray(k * Number(this.chunkSize), (k + 1) * Number(this.chunkSize));
          if (!equal(leaf(chunk), u.leaves[i]!)) {
            return refuse({ status: 409, code: "InvalidArgument", reason: "CHUNK_MISMATCH" }, written());
          }
          const pos = plan.move?.get(i) ?? u.startPos + BigInt(i);
          if (plan.move?.has(i)) {
            u.issued.add(pos);
            moved.push([i, String(pos)]);
          }
          u.stored.set(i, pos);
          u.bytes.set(i, new Uint8Array(chunk));
          stored[i] = true;
        }
        await plan.hold;
        if (plan.delayMs) await new Promise((r) => setTimeout(r, plan.delayMs));
        if (plan.hangUp) return void req.socket.destroy();
        if (plan.refuse) return refuse(plan.refuse, written());
        return answer(200, written());
      } finally {
        this.partsInFlight--;
      }
    }
    if ((m = route.match(/^POST \/v1\/uploads\/(\d+)\/complete$/))) {
      const u = this.upload(BigInt(m[1]!));
      this.calls.push("complete");
      const user = signer((signedAt) => ({ kind: "Upload", owner: u.owner, label: u.label, dataHash: u.dataHash, fileSize: u.size, signedAt }));
      if (!user) return;
      const moved = (JSON.parse(body.toString()) as { moved: [number, string][] }).moved;
      this.completes.push(moved);
      if (u.status !== "PENDING") return refuse({ status: 409, code: "FailedPrecondition", reason: "NOT_PENDING" });
      const hooked = this.onComplete?.(u);
      if (hooked) return refuse(hooked);
      const at = new Map(moved.map(([i, p]) => [i, BigInt(p)]));
      if ([...at.values()].some((p) => !u.issued.has(p))) return refuse({ status: 400, code: "InvalidArgument", reason: "MOVED_INVALID" });
      const missing = runs(u.leaves.map((_, i) => u.stored.get(i) !== (at.get(i) ?? u.startPos + BigInt(i))));
      if (missing.length > 0) return refuse({ status: 409, code: "FailedPrecondition", reason: "INCOMPLETE", missing });
      u.status = "AVAILABLE";
      return answer(200, { fileId: String(u.fileId), dataHash: hex(u.dataHash) });
    }
    if ((m = route.match(/^DELETE \/v1\/files\/([0-9a-f]{64})$/))) {
      this.calls.push("delete");
      const dataHash = unhex(m[1]!);
      const label = unhex(url.searchParams.get("label") ?? "");
      const expected = BigInt(url.searchParams.get("expectedFileId") ?? 0);
      this.deleteAsks.push({ label, expectedFileId: expected });
      const user = signer((signedAt) => ({ kind: "Delete", label, dataHash, signedAt }));
      if (!user) return;
      const hooked = this.onDelete?.();
      if (hooked) return refuse(hooked);
      const u = this.uploads.find((x) => x.user === user && equal(x.label, label) && equal(x.dataHash, dataHash) && (expected === 0n || x.fileId === expected));
      if (!u) return refuse({ status: 404, code: "NotFound", reason: "" });
      const now = !u.deleted;
      u.deleted = true;
      return answer(200, { fileId: String(u.fileId), deletedAt: 1_790_000_000, deletedNow: now, erasing: now ? u.leaves.length : 0 });
    }
    if ((m = route.match(/^(PUT|DELETE) \/v1\/files\/([0-9a-f]{64})\/(public|grants)$/)) && !(m[1] === "PUT" && m[3] === "grants")) {
      // Ordered as the relayer orders them (private-reads-design.md §5.3): a
      // call asking for the current state succeeds and writes nothing; a
      // change applies only when signed after the row's changedAt, and is
      // AUTHORIZATION_MISMATCH carrying it otherwise. Ending grants moves the
      // cutoff to the statement's signedAt capped at the fake's clock, never
      // back (§6.4).
      const object = url.searchParams.get("object");
      if (object !== null && !(m[1] === "PUT" && (object === "true" || object === "false"))) return refuse({ status: 400, code: "InvalidArgument", reason: "" });
      const kind: VisibilityKind = m[3] === "grants" ? "EndReadGrants" : m[1] === "DELETE" ? "Unpublish" : object === "true" ? "PublishObject" : "Publish";
      this.calls.push(kind === "EndReadGrants" ? "end grants" : kind === "Unpublish" ? "unpublish" : "publish");
      const dataHash = unhex(m[2]!);
      const publishes = kind === "Publish" || kind === "PublishObject";
      const named = (publishes && body.length > 0 ? JSON.parse(body.toString()) : {}) as { paidBy?: string; payerSignedAt?: number; payerSignature?: string };
      const paidBy = named.paidBy ?? "";
      let at = 0n;
      const user = signer((signedAt) => { at = signedAt; return publishes ? { kind, dataHash, paidBy, signedAt } : { kind, dataHash, signedAt }; });
      if (!user) return;
      this.visibilityAsks.push({ kind, user, signedAt: at, dataHash: m[2]!, ...(publishes && { paidBy }) });
      const u = this.uploads.find((x) => x.user === user && x.label.length === 0 && equal(x.dataHash, dataHash) && !x.deleted);
      if (!u) return refuse({ status: 404, code: "NotFound", reason: "" });
      const plan = this.onVisibility?.(kind, u) ?? {};
      if (plan.refuse && !plan.applied) return refuse(plan.refuse);
      let v = this.visibility.get(u.fileId);
      if (!v) this.visibility.set(u.fileId, (v = { public: false, object: false, paidBy: "", changedAt: 0, grantsCutoff: 0 }));
      if (kind === "EndReadGrants") {
        v.grantsCutoff = Math.max(v.grantsCutoff, Math.min(Number(at), Math.floor(this.now() / 1000)));
        if (plan.refuse) return refuse(plan.refuse);
        return answer(200, { fileId: String(u.fileId), grantsCutoff: v.grantsCutoff });
      }
      const pub = kind !== "Unpublish";
      const obj = kind === "PublishObject";
      const mine = this.accountOf(u.user);
      const pays = paidBy === "owner" ? mine : paidBy;
      const other = pays !== "" && pays !== mine;
      const agreedAt = named.payerSignedAt ?? 0;
      if (v.public !== pub || v.object !== obj || v.paidBy !== pays || (other && v.payerSignedAt !== agreedAt)) {
        // Another account pays by its agreement alone (paid-by-design.md §4):
        // its signature over the owner, the file and the kind of publish,
        // made after the last payer's statement on the file.
        if (other) {
          const agreed: Statement = { kind: "PayForDownloads", owner: mine, dataHash, object: obj, signedAt: BigInt(agreedAt) };
          const by = recoverSigner(digest(this.domain, agreed), unhex((named.payerSignature ?? "").replace(/^0x/, "")));
          if (by === undefined || this.accountOf(by) !== pays || agreedAt <= (v.payerSignedAt ?? 0)) {
            return refuse({ status: 401, code: "PermissionDenied", reason: "PAYER_SIGNATURE_INVALID" });
          }
          v.payerSignedAt = agreedAt;
        }
        if (Number(at) <= v.changedAt) return refuse({ status: 401, code: "PermissionDenied", reason: "AUTHORIZATION_MISMATCH", changedAt: v.changedAt });
        Object.assign(v, { public: pub, object: obj, paidBy: pays, changedAt: Number(at) });
      }
      if (plan.refuse) return refuse(plan.refuse);
      return answer(200, { fileId: String(u.fileId), public: v.public, object: v.object, accountId: this.accountOf(u.user), paidBy: v.paidBy });
    }
    if ((m = route.match(/^DELETE \/v1\/files\/([0-9a-f]{64})\/payer$/))) {
      // The signer's account pays for owner's file no more, ordered after the
      // last payer's statement on it; with nothing to stop, false (§4).
      this.calls.push("stop paying");
      const dataHash = unhex(m[1]!);
      const owner = url.searchParams.get("owner") ?? "";
      let at = 0n;
      const user = signer((signedAt) => { at = signedAt; return { kind: "StopPaying", owner, dataHash, signedAt }; });
      if (!user) return;
      this.visibilityAsks.push({ kind: "StopPaying", user, signedAt: at, dataHash: m[1]! });
      const u = this.uploads.find((x) => this.accountOf(x.user) === owner && x.label.length === 0 && equal(x.dataHash, dataHash) && !x.deleted);
      const v = u && this.visibility.get(u.fileId);
      if (!v || v.paidBy !== this.accountOf(user)) return answer(200, { stopped: false });
      const last = v.payerSignedAt ?? 0;
      if (Number(at) <= last) return refuse({ status: 401, code: "PermissionDenied", reason: "AUTHORIZATION_MISMATCH", changedAt: last });
      Object.assign(v, { paidBy: "", payerSignedAt: Number(at) });
      return answer(200, { stopped: true });
    }
    if (route === "GET /v1/files") {
      this.calls.push("list");
      const user = signer((signedAt) => ({ kind: "List", signedAt }));
      if (!user) return;
      this.listAsks.push({ user, query: url.searchParams.toString() });
      const limit = Number(url.searchParams.get("limit") ?? 100);
      const before = BigInt(url.searchParams.get("before") ?? 0);
      const mine = this.uploads.filter((u) => u.user.toLowerCase() === user.toLowerCase() && u.label.length === 0 && u.status === "AVAILABLE" && !u.deleted && (before === 0n || u.fileId < before)).reverse();
      const page = mine.slice(0, limit);
      return answer(200, {
        files: page.map((u) => ({
          fileId: String(u.fileId), dataHash: hex(u.dataHash), fileSize: Number(u.size), availableAt: 1_790_000_000 + Number(u.fileId),
          public: this.visibility.get(u.fileId)?.public ?? false, object: this.visibility.get(u.fileId)?.object ?? false,
          paidBy: this.visibility.get(u.fileId)?.paidBy ?? "",
        })),
        ...(mine.length > limit && { next: String(page[page.length - 1]!.fileId) }),
      });
    }
    if ((m = route.match(/^(PUT|DELETE) \/v1\/grants\/([^/]+)$/))) {
      // A grant replaces the cap of the same grantee and label and keeps
      // when it was first made; a revoke answers whether there was one.
      const put = m[1] === "PUT";
      this.calls.push(put ? "grant" : "revoke");
      const grantee = decodeURIComponent(m[2]!);
      const label = unhex(url.searchParams.get("label") ?? "");
      const dailyByteCap = put ? BigInt((JSON.parse(body.toString()) as { dailyByteCap: string }).dailyByteCap) : 0n;
      const user = signer((signedAt) => (put ? { kind: "GrantUpload", grantee, label, dailyByteCap, signedAt } : { kind: "RevokeUpload", grantee, label, signedAt }));
      if (!user) return;
      this.grantAsks.push({ user, method: m[1]!, grantee, query: url.searchParams.toString(), body: body.toString() });
      const i = this.grants.findIndex((g) => g.user === user && g.grantee === grantee && equal(g.label, label));
      if (!put) {
        if (i >= 0) this.grants.splice(i, 1);
        return answer(200, { revoked: i >= 0 });
      }
      const g = i >= 0 ? this.grants[i]! : { user, grantee, label, dailyByteCap, createdAt: 1_790_000_000 + this.grants.length, usedToday: 0n };
      if (i >= 0) g.dailyByteCap = dailyByteCap;
      else this.grants.push(g);
      return answer(200, grantJSON({ ...g, usedToday: 0n }));
    }
    if (route === "GET /v1/grants") {
      this.calls.push("list grants");
      const user = signer((signedAt) => ({ kind: "ListUploadGrants", signedAt }));
      if (!user) return;
      this.listGrantAsks.push(url.searchParams.toString());
      const after = [url.searchParams.get("afterGrantee") ?? "", url.searchParams.get("afterLabel") ?? ""] as const;
      const order = (g: FakeGrant) => [g.grantee, hex(g.label)] as const;
      const later = (a: readonly [string, string], b: readonly [string, string]) => a[0] > b[0] || (a[0] === b[0] && a[1] > b[1]);
      const mine = this.grants.filter((g) => g.user === user && (after[0] === "" || later(order(g), after)))
        .sort((a, b) => (later(order(a), order(b)) ? 1 : -1));
      const a = { grants: mine.slice(0, this.grantsPageSize).map(grantJSON) as unknown[], more: mine.length > this.grantsPageSize };
      this.onGrantsPage?.(a);
      return answer(200, a);
    }
    if (route === "GET /v1/uploads") {
      this.calls.push("list uploads");
      const label = unhex(url.searchParams.get("label") ?? "");
      const user = signer((signedAt) => ({ kind: "ListUploads", label, signedAt }));
      if (!user) return;
      this.uploadsAsks.push({ user, query: url.searchParams.toString() });
      if (this.uploadsRefusal) return refuse(this.uploadsRefusal);
      return answer(200, this.uploadListing);
    }
    if ((m = route.match(/^(PUT|DELETE) \/v1\/log-readers\/([^/]+)$/))) {
      // A repeat grant keeps when it was first made; a revoke answers
      // whether there was one.
      const put = m[1] === "PUT";
      this.calls.push(put ? "grant log reader" : "revoke log reader");
      const reader = decodeURIComponent(m[2]!);
      const label = unhex(url.searchParams.get("label") ?? "");
      const user = signer((signedAt) => ({ kind: put ? "GrantLogReader" : "RevokeLogReader", reader, label, signedAt }));
      if (!user) return;
      this.logReaderAsks.push({ user, method: m[1]!, reader, query: url.searchParams.toString() });
      const i = this.logReaders.findIndex((g) => g.user === user && g.reader === reader && equal(g.label, label));
      if (!put) {
        if (i >= 0) this.logReaders.splice(i, 1);
        return answer(200, { revoked: i >= 0 });
      }
      const g = i >= 0 ? this.logReaders[i]! : { user, reader, label, createdAt: 1_790_000_000 + this.logReaders.length };
      if (i < 0) this.logReaders.push(g);
      return answer(200, logReaderJSON(g));
    }
    if (route === "GET /v1/log-readers") {
      this.calls.push("log readers");
      const user = signer((signedAt) => ({ kind: "ListLogReaders", signedAt }));
      if (!user) return;
      this.listLogReaderAsks.push(url.searchParams.toString());
      const after = [url.searchParams.get("afterReader") ?? "", url.searchParams.get("afterLabel") ?? ""] as const;
      const order = (g: FakeLogReader) => [g.reader, hex(g.label)] as const;
      const later = (a: readonly [string, string], b: readonly [string, string]) => a[0] > b[0] || (a[0] === b[0] && a[1] > b[1]);
      const mine = this.logReaders.filter((g) => g.user === user && (after[0] === "" || later(order(g), after)))
        .sort((a, b) => (later(order(a), order(b)) ? 1 : -1));
      const a = { readers: mine.slice(0, this.logReadersPageSize).map(logReaderJSON) as unknown[], more: mine.length > this.logReadersPageSize };
      this.onLogReadersPage?.(a);
      return answer(200, a);
    }
    if ((m = route.match(/^POST \/v1\/hot\/([0-9a-f]{64})$/))) {
      this.calls.push("ticket");
      const dataHash = unhex(m[1]!);
      const b = JSON.parse(body.toString()) as { avoid?: string[]; grant?: string; owner?: string; fileId?: string; objectList?: string };
      const ask: TicketAsk = {
        anonymous: true, avoid: (b.avoid ?? []).map(BigInt), ...(b.grant !== undefined && { grant: b.grant }), ...(b.owner !== undefined && { owner: b.owner }),
        ...(b.fileId !== undefined && { fileId: BigInt(b.fileId) }),
        ...(b.objectList !== undefined && { objectList: new Uint8Array(Buffer.from(b.objectList, "base64")) }), at: this.now(),
      };
      // An ask is anonymous only with neither signature header.
      if (req.headers["x-0g-signature"] !== undefined || req.headers["x-0g-signed-at"] !== undefined) {
        const user = signer((signedAt) => ({ kind: "HotDownload", dataHash, signedAt }));
        if (!user) return;
        ask.user = user;
        ask.anonymous = false;
      }
      this.ticketAsks.push(ask);
      const avoid = ask.avoid;
      const u = this.uploads.find((x) => hex(x.dataHash) === m![1] && x.label.length === 0 && x.status === "AVAILABLE" && !x.deleted);
      if (!u) return refuse({ status: 404, code: "NotFound", reason: "" });
      const hooked = this.onTicket?.(ask);
      if (hooked) return refuse(hooked);
      const picked = this.onPick?.(ask, ask.at);
      const node = picked !== undefined ? this.hotNodes.find((n) => n.providerId === picked) : this.hotNodes.find((n) => !avoid.includes(n.providerId));
      if (!node) return refuse({ status: 503, code: "Unavailable", reason: "NO_HOT_NODE", retry: true, retryAfter: 1 });
      const ticket = `ticket-${this.tickets.size + 1}`;
      this.tickets.set(ticket, { provider: node.providerId, dataHash: m[1]! });
      const t: Record<string, unknown> = {
        url: `${node.url}/v1/files/${m[1]}?ticket=${ticket}`, ticket, providerId: String(node.providerId), fileSize: Number(u.size), maxBytes: 2 * Number(u.size),
        chunkSize: Number(this.chunkSize), expiresAt: Math.floor(this.now() / 1000) + 3600,
      };
      this.onTicketed?.(t);
      return answer(200, t);
    }
    if (route === "GET /v1/standing") {
      this.calls.push("standing");
      const user = signer((signedAt) => ({ kind: "Standing", signedAt }));
      if (!user) return;
      if (this.standingRefusal) return refuse(this.standingRefusal);
      const serving = { accountId: this.accountOf(user), principalId: "", keyId: "", verdict: "serve", reason: "", resetsAt: 0 };
      return answer(200, { unpaidSince: 0, reclaimAt: 0, emailBound: true, ...this.standings.get(user.toLowerCase()) ?? serving });
    }
    if (route === "GET /v1/prices") {
      this.calls.push("prices");
      const refusal = this.pricesRefusals.shift();
      if (refusal) return refuse(refusal);
      return answer(200, this.prices);
    }
    return refuse({ status: 404, code: "NotFound", reason: "" });
  }

  // hotGet serves provider's node's GET of a stored file on one of its
  // tickets for that file: the whole file, or from a Range's first byte,
  // against If-Match.
  private async hotGet(provider: bigint, req: http.IncomingMessage, res: http.ServerResponse): Promise<void> {
    req.resume(); // a GET has no body to read
    const range = req.headers.range;
    const ifMatch = req.headers["if-match"] as string | undefined;
    const plan = this.onHotGet?.(provider, this.hotGets.length) ?? {};
    this.hotGets.push({ provider, ...(range !== undefined && { range }), ...(ifMatch !== undefined && { ifMatch }) });
    const refuse = (r: Refusal) => {
      res.writeHead(r.status, { "content-type": "application/json", ...(r.retryAfter !== undefined && { "retry-after": String(r.retryAfter) }) });
      res.end(JSON.stringify({ code: r.code, reason: r.reason, message: `refused: ${r.reason || r.code}`, retry: r.retry ?? false }));
    };
    const url = new URL(req.url!, "http://hot");
    const m = /^\/v1\/files\/([0-9a-f]{64})$/.exec(url.pathname);
    const t = this.tickets.get(url.searchParams.get("ticket") ?? "");
    if (!m || !t || t.provider !== provider || t.dataHash !== m[1]) return refuse({ status: 401, code: "PermissionDenied", reason: "TICKET_INVALID" });
    const u = this.uploads.find((x) => hex(x.dataHash) === m[1] && x.label.length === 0 && x.status === "AVAILABLE" && !x.deleted);
    if (!u) return refuse({ status: 404, code: "NotFound", reason: "" });
    return this.serveBytes(u, req, res, refuse, plan);
  }

  // serveBytes answers a download of u as plan says.
  private async serveBytes(u: FakeUpload, req: http.IncomingMessage, res: http.ServerResponse, refuse: (r: Refusal) => void, plan: DownloadPlan): Promise<void> {
    const range = req.headers.range;
    const ifMatch = req.headers["if-match"] as string | undefined;
    if (plan.hangUp) return void req.socket.destroy();
    if (plan.refuse) return refuse(plan.refuse);
    if (plan.mute) return void (await new Promise((r) => req.socket.once("close", r)));
    const etag = plan.etag ?? `"${hex(u.dataHash)}"`;
    if (ifMatch !== undefined && ifMatch !== etag && !plan.ignoreIfMatch) return refuse({ status: 412, code: "FailedPrecondition", reason: "" });
    const from = range === undefined ? 0 : Number(/^bytes=(\d+)-$/.exec(range)![1]);
    const body = plan.body ?? Buffer.concat([...u.bytes.keys()].sort((a, b) => a - b).map((i) => u.bytes.get(i)!)).subarray(from);
    const length = plan.length ?? body.length;
    res.writeHead(range === undefined ? 200 : 206, {
      "content-type": "application/octet-stream", ...(!plan.noEtag && { etag }), ...(length >= 0 && { "content-length": String(length) }),
    });
    let rest = body;
    for (const n of plan.split ?? []) {
      res.write(rest.subarray(0, n));
      rest = rest.subarray(n);
      await new Promise((r) => setTimeout(r, 10));
    }
    const stop = plan.cutAt ?? plan.stallAt;
    if (stop === undefined) return void res.end(rest);
    res.flushHeaders();
    res.write(rest.subarray(0, stop));
    if (plan.cutAt !== undefined) {
      // Flushed before the connection drops, so the client reads them.
      await new Promise((r) => setTimeout(r, 20));
      return void req.socket.destroy();
    }
    await new Promise((r) => req.socket.once("close", r));
  }
}

// grantJSON is g as the relayer answers a grant.
function grantJSON(g: FakeGrant): Record<string, unknown> {
  return { grantee: g.grantee, label: hex(g.label), dailyByteCap: g.dailyByteCap.toString(), createdAt: g.createdAt, usedToday: g.usedToday.toString() };
}

// logReaderJSON is g as the relayer answers a log reader.
function logReaderJSON(g: FakeLogReader): Record<string, unknown> {
  return { reader: g.reader, label: hex(g.label), createdAt: g.createdAt };
}

// runs is the runs of set entries, as half-open ranges.
export function runs(set: boolean[]): [number, number][] {
  const out: [number, number][] = [];
  for (let i = 0; i < set.length; i++) {
    if (!set[i]) continue;
    let j = i + 1;
    while (j < set.length && set[j]) j++;
    out.push([i, j]);
    i = j;
  }
  return out;
}
