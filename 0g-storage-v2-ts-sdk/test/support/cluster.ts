import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { WriteCooldown } from "../../src/cooldown.js";
import { equal, leaf, unpack } from "../../src/datahash.js";
import type { Env } from "../../src/env.js";
import {
  CompleteUploadResponseSchema, DeleteFileResponseSchema, EndReadGrantsResponseSchema, FileStatus, GetFileByHashResponseSchema, GetFileResponseSchema,
  GetLayoutResponseSchema, GrantLogReaderResponseSchema, GrantUploadResponseSchema, ListFilesResponseSchema, ListLogReadersResponseSchema,
  ListUploadGrantsResponseSchema, ListUploadsResponseSchema, NextTokensResponseSchema, RevokeLogReaderResponseSchema, RevokeUploadResponseSchema,
  SetFileVisibilityResponseSchema, StopPayingResponseSchema, SubmitUploadResponseSchema,
  OwnerState, type GetPricesResponse, type GetStandingResponse,
} from "../../src/gen/layout/v1/layout_pb.js";
import { EntryState, RefusalReason as NodeReason } from "../../src/gen/storage/v1/storage_pb.js";
import { Placement, nodesOf, project, type Layout, type LayoutApi, type NodeRef } from "../../src/layout.js";
import type { ChunkRead, NodeTransport, ReadRequest, WriteRequest } from "../../src/transport.js";
import type { Tuning } from "../../src/tuning.js";
import { fast, nodeRefused } from "./fakes.js";
import { hex } from "./vectors.js";

type Fault = Error | undefined;

// FakeNode is a storage node in memory: write-once entries at an epoch.
// onWrite and onRead may answer a call with an error instead.
export class FakeNode {
  readonly entries = new Map<bigint, { state: EntryState; payload: Uint8Array }>();
  readonly writes: WriteRequest[] = [];
  readonly reads: ReadRequest[] = [];
  onWrite: ((req: WriteRequest) => Fault) | undefined;
  onRead: ((req: ReadRequest) => Fault | Promise<Fault>) | undefined;
  constructor(readonly ref: NodeRef, public epoch: bigint) {}
}

interface FakeFile {
  fileId: bigint;
  user: string;
  // The owner its submit named ("" for the user's own) and its label (empty
  // for none): a file is deduped per owner and label.
  owner: string;
  label: Uint8Array;
  size: bigint;
  dataHash: Uint8Array;
  leaves: Uint8Array[];
  startPos: bigint;
  positions: bigint[];
  status: FileStatus;
  submittedAt: bigint;
  availableAt?: bigint;
  deletedAt?: bigint;
  // Its visibility row: none is private, paid for by no account, never
  // changed, with no grant cutoff.
  public?: boolean;
  object?: boolean;
  paidBy?: string;
  changedAt?: bigint;
  grantsCutoff?: bigint;
}

// FakeCluster is a layout and its nodes in memory, behind the same
// interfaces the flows use: LayoutApi and NodeTransport. It places, reserves
// and probes as the layout does, simply. A lookup by hash and a delete take
// a label; every other by-hash call, and the listing, address unlabelled
// files only.
export class FakeCluster {
  readonly nodes = new Map<bigint, FakeNode>();
  readonly files: FakeFile[] = [];
  layout: Layout;
  nextPos = 0n;
  calls: string[] = [];
  // What each SubmitUpload named beyond the content, and what each DeleteFile
  // named beyond its hash (expectedFileId 0 for none).
  readonly submits: { owner: string; label: Uint8Array }[] = [];
  readonly deletes: { label: Uint8Array; expectedFileId: bigint }[] = [];
  // Hooks on the layout's calls: answer with an error, or undefined to go on.
  // SubmitUpload waits for its hook, so a test can change the file first.
  onSubmit: (() => Fault | Promise<Fault>) | undefined;
  onNextTokens: (() => Fault) | undefined;
  onComplete: ((fileId: bigint) => Fault | ReturnType<typeof create<typeof CompleteUploadResponseSchema>>) | undefined;
  onGetLayout: (() => void) | undefined;
  onDelete: (() => Fault) | undefined;
  // What GetStanding and GetPrices answer, or the error they throw instead;
  // unset, the layout keeps no accounts. standingUsers are the users
  // GetStanding was asked about.
  standing: GetStandingResponse | Error | undefined;
  prices: GetPricesResponse | Error | undefined;
  readonly standingUsers: string[] = [];
  // Each SetFileVisibility asked for, and a hook that may answer one, or an
  // EndReadGrants, with an error instead.
  readonly visibilityCalls: {
    user: string; dataHash: string; public: boolean; object: boolean; paidBy: string; payerSignedAt?: bigint; payerSignature?: string;
  }[] = [];
  onVisibility: (() => Fault) | undefined;
  // Each StopPaying asked for, and what it answers.
  readonly stopCalls: { user: string; owner: string; dataHash: string }[] = [];
  stopped = false;
  // The upload grants made, in the order first made, each with its
  // granter; each grant call as it came, its cursor as grantee and label
  // for a listing; and at most grantsPageSize grants a page.
  readonly grants: { user: string; grantee: string; label: Uint8Array; dailyByteCap: bigint; createdAt: bigint; usedToday: bigint }[] = [];
  readonly grantCalls: { call: string; user: string; grantee: string; label: Uint8Array; dailyByteCap?: bigint }[] = [];
  grantsPageSize = 1000;
  // The log readers made, in the order first made, each with its granter;
  // each log-reader call as it came, its cursor as reader and label for a
  // listing; and at most logReadersPageSize a page.
  readonly logReaders: { user: string; reader: string; label: Uint8Array; createdAt: bigint }[] = [];
  readonly logReaderCalls: { call: string; user: string; reader: string; label: Uint8Array }[] = [];
  logReadersPageSize = 1000;
  // What ListUploads answers, or listUploadsError instead when set, and
  // each listing asked as it came.
  uploadListing = create(ListUploadsResponseSchema, { state: OwnerState.ACTIVE, registryId: new Uint8Array(16) });
  listUploadsError: Error | undefined;
  readonly listUploadsCalls: { user: string; owner: string; label: Uint8Array; fromPosition: bigint; limit: number }[] = [];
  // capability is the write capability SubmitUpload and NextTokens grant a
  // file for a range from start; empty, as an insecure layout grants.
  capability: (fileId: bigint, start: bigint) => Uint8Array = (fileId) => cap(fileId);

  // stripes lists each stripe's provider ids, head to tail.
  constructor(stripes: number[][], chunkSize = 4n, epoch = 1n) {
    const ref = (id: number): NodeRef => ({ providerId: BigInt(id), endpoint: `node-${id}:9000`, operatorAddress: "" });
    this.layout = { epoch, r: stripes[0]!.length, chunkSize, maxFileSize: 1n << 30n, segments: [{ startPos: 0n, stripes: stripes.map((s) => s.map(ref)) }] };
    for (const s of stripes) for (const id of s) this.nodes.set(BigInt(id), new FakeNode(ref(id), epoch));
  }

  node(id: number): FakeNode {
    return this.nodes.get(BigInt(id))!;
  }

  // bumpEpoch publishes a new epoch and seals every node to it.
  bumpEpoch(): void {
    this.layout = { ...this.layout, epoch: this.layout.epoch + 1n };
    for (const n of this.nodes.values()) n.epoch = this.layout.epoch;
  }

  replicas(pos: bigint): FakeNode[] {
    return project(this.layout, pos).replicas.map((r) => this.nodes.get(r.providerId)!);
  }

  readonly transport: NodeTransport = {
    write: async (ref, req) => {
      const n = this.nodes.get(ref.providerId)!;
      n.writes.push(req);
      const fault = n.onWrite?.(req);
      if (fault) throw fault;
      if (req.epoch !== n.epoch) throw nodeRefused(NodeReason.WRONG_EPOCH, false, Code.FailedPrecondition, n.epoch);
      if (n.entries.has(req.position)) throw nodeRefused(NodeReason.OVERWRITE, false, Code.AlreadyExists);
      n.entries.set(req.position, { state: EntryState.DATA, payload: req.payload });
    },
    read: async (ref, req): Promise<ChunkRead> => {
      const n = this.nodes.get(ref.providerId)!;
      n.reads.push(req);
      await new Promise((r) => setTimeout(r, 1));
      const fault = await n.onRead?.(req);
      if (fault) throw fault;
      if (req.epoch !== n.epoch) throw nodeRefused(NodeReason.WRONG_EPOCH, false, Code.FailedPrecondition, n.epoch);
      return n.entries.get(req.position) ?? { state: EntryState.EMPTY, payload: new Uint8Array() };
    },
    prune: () => {},
    close: async () => {},
  };

  private file(fileId: bigint): FakeFile {
    const f = this.files.find((x) => x.fileId === fileId && x.deletedAt === undefined);
    if (!f) throw new ConnectError(`no file ${fileId}`, Code.NotFound);
    return f;
  }

  // live is user's available unlabelled file with dataHash, NotFound
  // otherwise.
  private live(user: string, dataHash: Uint8Array): FakeFile {
    const f = this.files.find((x) => x.user === user && x.label.length === 0 && equal(x.dataHash, dataHash) && x.status === FileStatus.AVAILABLE && x.deletedAt === undefined);
    if (!f) throw new ConnectError("no such file", Code.NotFound);
    return f;
  }

  private allocate(n: number): bigint {
    const start = this.nextPos;
    this.nextPos += BigInt(n);
    return start;
  }

  readonly api: LayoutApi = {
    getLayout: async () => {
      this.calls.push("GetLayout");
      this.onGetLayout?.();
      const l = this.layout;
      return create(GetLayoutResponseSchema, {
        epoch: l.epoch, r: l.r, chunkSize: l.chunkSize, maxFileSize: l.maxFileSize,
        segments: l.segments.map((s) => ({ startPos: s.startPos, stripes: s.stripes.map((st) => ({ nodes: st })) })),
      });
    },
    submitUpload: async (req) => {
      this.calls.push("SubmitUpload");
      const fault = await this.onSubmit?.();
      if (fault) throw fault;
      const dataHash = req.dataHash!;
      const owner = req.owner ?? "";
      const label = req.label ?? new Uint8Array();
      this.submits.push({ owner, label });
      const mine = this.files.find((f) => f.user === req.user && f.owner === owner && equal(f.label, label) && equal(f.dataHash, dataHash) && f.deletedAt === undefined);
      if (mine?.status === FileStatus.AVAILABLE) return create(SubmitUploadResponseSchema, { fileId: mine.fileId, dedup: true, chunkSize: this.layout.chunkSize });
      if (mine) return create(SubmitUploadResponseSchema, { fileId: mine.fileId, startPos: mine.startPos, chunkSize: this.layout.chunkSize, writeCapability: this.capability(mine.fileId, mine.startPos) });
      const leaves = unpack(req.chunkHashes!);
      const f: FakeFile = {
        fileId: BigInt(this.files.length + 1), user: req.user!, owner, label, size: req.fileSize!, dataHash, leaves,
        startPos: this.allocate(leaves.length), positions: [], status: FileStatus.PENDING,
        submittedAt: 1_699_999_000n + BigInt(this.files.length + 1),
      };
      this.files.push(f);
      return create(SubmitUploadResponseSchema, { fileId: f.fileId, startPos: f.startPos, chunkSize: this.layout.chunkSize, writeCapability: this.capability(f.fileId, f.startPos) });
    },
    nextTokens: async (req) => {
      this.calls.push("NextTokens");
      const fault = this.onNextTokens?.();
      if (fault) throw fault;
      const f = this.file(req.fileId!);
      const startPos = this.allocate(req.count!);
      return create(NextTokensResponseSchema, { startPos, epoch: this.layout.epoch, writeCapability: this.capability(f.fileId, startPos) });
    },
    completeUpload: async (req) => {
      this.calls.push("CompleteUpload");
      const f = this.file(req.fileId!);
      const hooked = this.onComplete?.(f.fileId);
      if (hooked instanceof Error) throw hooked;
      if (hooked) return hooked;
      const positions = req.positions!;
      const failures = [];
      for (const [i, pos] of positions.entries()) {
        for (const n of this.replicas(pos)) {
          const e = n.entries.get(pos);
          if (!e || e.state !== EntryState.DATA || !equal(leaf(e.payload), f.leaves[i]!)) {
            failures.push({ position: pos, endpoint: n.ref.endpoint, state: e ? EntryState[e.state] : "EMPTY", hashMismatch: e?.state === EntryState.DATA });
          }
        }
      }
      if (failures.length === 0) {
        f.status = FileStatus.AVAILABLE;
        f.positions = [...positions];
        f.availableAt ??= 1_700_000_000n + f.fileId;
      }
      return create(CompleteUploadResponseSchema, { status: f.status, failures });
    },
    getFile: async (req) => {
      this.calls.push("GetFile");
      const f = this.file(req.fileId!);
      return create(GetFileResponseSchema, {
        user: f.user, fileSize: f.size, dataHash: f.dataHash, status: f.status, positions: f.positions, chunkHashes: packAll(f.leaves),
        submittedAt: f.submittedAt, availableAt: f.availableAt ?? 0n,
      });
    },
    getFileByHash: async (req) => {
      this.calls.push("GetFileByHash");
      const label = req.label ?? new Uint8Array();
      const copies = this.files.filter((f) => equal(f.dataHash, req.dataHash!) && equal(f.label, label) && f.status === FileStatus.AVAILABLE && f.deletedAt === undefined).slice(0, 4);
      if (copies.length === 0) throw new ConnectError("no AVAILABLE copy", Code.NotFound);
      const f = copies[0]!;
      return create(GetFileByHashResponseSchema, {
        fileSize: f.size, chunkSize: this.layout.chunkSize, chunkHashes: packAll(f.leaves),
        copies: copies.map((c) => ({ fileId: c.fileId, positions: c.positions })),
      });
    },
    listFiles: async (req) => {
      this.calls.push("ListFiles");
      const limit = req.limit || 100;
      const before = req.beforeFileId ?? 0n;
      const mine = this.files
        .filter((f) => f.user === req.user && f.label.length === 0 && f.status === FileStatus.AVAILABLE && f.deletedAt === undefined && (before === 0n || f.fileId < before))
        .sort((a, b) => (a.fileId < b.fileId ? 1 : -1));
      const page = mine.slice(0, limit);
      return create(ListFilesResponseSchema, {
        files: page.map((f) => ({ fileId: f.fileId, dataHash: f.dataHash, fileSize: f.size, availableAt: f.availableAt!, public: f.public ?? false, object: f.object ?? false, paidBy: f.paidBy ?? "" })),
        nextBeforeFileId: mine.length > limit ? page[page.length - 1]!.fileId : 0n,
      });
    },
    deleteFile: async (req) => {
      const fault = this.onDelete?.();
      if (fault) throw fault;
      const label = req.label ?? new Uint8Array();
      const expected = req.expectedFileId ?? 0n;
      this.deletes.push({ label, expectedFileId: expected });
      const f = this.files.find((x) => x.user === req.user && equal(x.label, label) && equal(x.dataHash, req.dataHash!) && (expected === 0n || x.fileId === expected));
      if (!f) throw new ConnectError("no such file", Code.NotFound);
      const now = f.deletedAt === undefined;
      f.deletedAt ??= 1_700_000_000n;
      return create(DeleteFileResponseSchema, { fileId: f.fileId, deletedAt: f.deletedAt, deletedNow: now, erasing: BigInt(f.positions.length) });
    },
    // A direct call applies at once (private-reads-design.md §5.3): the
    // change is stamped max(now, changedAt + 1), and the answer names the
    // file's user as its account, which the fake does not otherwise know.
    setFileVisibility: async (req) => {
      this.calls.push("SetFileVisibility");
      const fault = this.onVisibility?.();
      if (fault) throw fault;
      if (req.object && !req.public) throw new ConnectError("object goes with public", Code.InvalidArgument);
      const f = this.live(req.user!, req.dataHash!);
      this.visibilityCalls.push({ user: req.user!, dataHash: hex(req.dataHash!), public: req.public!, object: req.object!, paidBy: req.paidBy!,
        ...(req.payerSignature?.length && { payerSignedAt: req.payerSignedAt!, payerSignature: hex(req.payerSignature) }) });
      const paidBy = req.paidBy === "owner" ? f.user : req.paidBy!;
      if ((f.public ?? false) !== req.public || (f.object ?? false) !== req.object || (f.paidBy ?? "") !== paidBy) {
        Object.assign(f, { public: req.public, object: req.object, paidBy, changedAt: max(nowSecs(), (f.changedAt ?? 0n) + 1n) });
      }
      return create(SetFileVisibilityResponseSchema, { fileId: f.fileId, public: f.public ?? false, object: f.object ?? false, accountId: f.user, paidBy: f.paidBy ?? "" });
    },
    stopPaying: async (req) => {
      this.calls.push("StopPaying");
      this.stopCalls.push({ user: req.user!, owner: req.owner!, dataHash: hex(req.dataHash!) });
      return create(StopPayingResponseSchema, { stopped: this.stopped });
    },
    // The cutoff moves to now, never back (§6.4).
    endReadGrants: async (req) => {
      this.calls.push("EndReadGrants");
      const fault = this.onVisibility?.();
      if (fault) throw fault;
      const f = this.live(req.user!, req.dataHash!);
      f.grantsCutoff = max(f.grantsCutoff ?? 0n, nowSecs());
      return create(EndReadGrantsResponseSchema, { fileId: f.fileId, grantsCutoff: f.grantsCutoff });
    },
    // A grant replaces the cap of the same grantee and label and keeps
    // when it was first made.
    grantUpload: async (req) => {
      const [user, grantee, label, dailyByteCap] = [req.user!, req.grantee!, req.label ?? new Uint8Array(), req.dailyByteCap ?? 0n];
      this.grantCalls.push({ call: "GrantUpload", user, grantee, label, dailyByteCap });
      let g = this.grants.find((x) => x.user === user && x.grantee === grantee && equal(x.label, label));
      if (g) g.dailyByteCap = dailyByteCap;
      else this.grants.push((g = { user, grantee, label, dailyByteCap, createdAt: 1_700_000_000n + BigInt(this.grants.length), usedToday: 0n }));
      return create(GrantUploadResponseSchema, { createdAt: g.createdAt });
    },
    revokeUpload: async (req) => {
      const [user, grantee, label] = [req.user!, req.grantee!, req.label ?? new Uint8Array()];
      this.grantCalls.push({ call: "RevokeUpload", user, grantee, label });
      const i = this.grants.findIndex((x) => x.user === user && x.grantee === grantee && equal(x.label, label));
      if (i >= 0) this.grants.splice(i, 1);
      return create(RevokeUploadResponseSchema, { revoked: i >= 0 });
    },
    listUploadGrants: async (req) => {
      const [user, after, afterLabel] = [req.user!, req.afterGrantee ?? "", hex(req.afterLabel ?? new Uint8Array())];
      this.grantCalls.push({ call: "ListUploadGrants", user, grantee: after, label: req.afterLabel ?? new Uint8Array() });
      const later = (g: string, l: string, h: string, hl: string) => g > h || (g === h && l > hl);
      const mine = this.grants.filter((g) => g.user === user && (after === "" || later(g.grantee, hex(g.label), after, afterLabel)))
        .sort((a, b) => (later(a.grantee, hex(a.label), b.grantee, hex(b.label)) ? 1 : -1));
      const page = mine.slice(0, this.grantsPageSize).map((g) => ({ grantee: g.grantee, label: g.label, dailyByteCap: g.dailyByteCap, createdAt: g.createdAt, usedToday: g.usedToday }));
      return create(ListUploadGrantsResponseSchema, { grants: page, more: mine.length > this.grantsPageSize });
    },
    listUploads: async (req) => {
      this.listUploadsCalls.push({ user: req.user!, owner: req.owner ?? "", label: req.label ?? new Uint8Array(), fromPosition: req.fromPosition ?? 0n, limit: req.limit ?? 0 });
      if (this.listUploadsError) throw this.listUploadsError;
      return this.uploadListing;
    },
    // A repeat grant keeps when it was first made.
    grantLogReader: async (req) => {
      const [user, reader, label] = [req.user!, req.reader!, req.label ?? new Uint8Array()];
      this.logReaderCalls.push({ call: "GrantLogReader", user, reader, label });
      let g = this.logReaders.find((x) => x.user === user && x.reader === reader && equal(x.label, label));
      if (!g) this.logReaders.push((g = { user, reader, label, createdAt: 1_700_000_000n + BigInt(this.logReaders.length) }));
      return create(GrantLogReaderResponseSchema, { createdAt: g.createdAt });
    },
    revokeLogReader: async (req) => {
      const [user, reader, label] = [req.user!, req.reader!, req.label ?? new Uint8Array()];
      this.logReaderCalls.push({ call: "RevokeLogReader", user, reader, label });
      const i = this.logReaders.findIndex((x) => x.user === user && x.reader === reader && equal(x.label, label));
      if (i >= 0) this.logReaders.splice(i, 1);
      return create(RevokeLogReaderResponseSchema, { revoked: i >= 0 });
    },
    listLogReaders: async (req) => {
      const [user, after, afterLabel] = [req.user!, req.afterReader ?? "", hex(req.afterLabel ?? new Uint8Array())];
      this.logReaderCalls.push({ call: "ListLogReaders", user, reader: after, label: req.afterLabel ?? new Uint8Array() });
      const later = (r: string, l: string, h: string, hl: string) => r > h || (r === h && l > hl);
      const mine = this.logReaders.filter((g) => g.user === user && (after === "" || later(g.reader, hex(g.label), after, afterLabel)))
        .sort((a, b) => (later(a.reader, hex(a.label), b.reader, hex(b.label)) ? 1 : -1));
      const page = mine.slice(0, this.logReadersPageSize).map((g) => ({ reader: g.reader, label: g.label, createdAt: g.createdAt }));
      return create(ListLogReadersResponseSchema, { readers: page, more: mine.length > this.logReadersPageSize });
    },
    getStanding: async (req) => {
      this.calls.push("GetStanding");
      this.standingUsers.push(req.user!);
      return answer(this.standing, "GetStanding");
    },
    getPrices: async () => {
      this.calls.push("GetPrices");
      return answer(this.prices, "GetPrices");
    },
  };

  env(tuning: Tuning = fast): Env {
    const writeCooldown = new WriteCooldown(tuning.unreachableCooldownMs);
    return {
      layout: this.api,
      placement: new Placement(this.api, (l) => {
        writeCooldown.prune(nodesOf(l));
      }),
      transport: this.transport,
      writeCooldown,
      tuning,
    };
  }
}

// answer is what a call set by a test answers: its response, or its error
// thrown; unset, Unimplemented.
function answer<T>(set: T | Error | undefined, call: string): T {
  if (set instanceof Error) throw set;
  if (set === undefined) throw new ConnectError(`${call}: this layout keeps no accounts`, Code.Unimplemented);
  return set;
}

const nowSecs = () => BigInt(Math.floor(Date.now() / 1000));
const max = (a: bigint, b: bigint) => (a > b ? a : b);

const cap = (fileId: bigint) => new TextEncoder().encode(`cap-${fileId}`);

function packAll(leaves: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(leaves.length * 32);
  leaves.forEach((l, i) => out.set(l, i * 32));
  return out;
}
