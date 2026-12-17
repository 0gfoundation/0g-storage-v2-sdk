import { create, toBinary, type DescMessage, type MessageInitShape, type MessageShape } from "@bufbuild/protobuf";
import type { HandlerContext, ServiceImpl } from "@connectrpc/connect";
import { StreamState, WriterCapSchema, type StreamInfo } from "../../src/gen/kv/v1/kv_pb.js";
import {
  CommitReplySchema, GetPartSchema, GetRequestSchema, Instance, ScanRequestSchema, type CommitHeader,
} from "../../src/gen/kvinstance/v1/instance_pb.js";
import { fakeCommit, type Script } from "./kvcommit.js";
import { FakeGate, type Admitted, type GateOptions, type Level } from "./kvgate.js";
import { FakeStore } from "./kvstore.js";
import { serve, type Served } from "./servers.js";
import type { Identity } from "../../src/auth/binding.js";

export type { Level, Script };


// Seen is a call the fake took: its method, its headers, and what the gate
// found, when it admitted it.
export interface Seen { method: string; header: Headers; admitted?: Admitted }

export interface FakeKvOptions extends GateOptions {
  identity?: Identity;
  // The address it listens on: 127.0.0.1 unless told.
  host?: string;
  // The value bytes of one Get part, and the largest value a scan inlines.
  partSize?: number;
  inlineMax?: number;
  // A Get whose parts carry one byte less than the size it names.
  shortGet?: boolean;
}

// FakeKv is a kvinstance.v1 server on 127.0.0.1 over a FakeStore, behind a
// FakeGate: guarded when keys are given, open otherwise. It applies every
// commit at once, so its applied number is always the last.
export class FakeKv {
  readonly store: FakeStore;
  readonly gate: FakeGate;
  readonly seen: Seen[] = [];
  readonly headers: CommitHeader[] = [];
  readonly script: Script[] = [];
  holdCommit: Promise<void> | undefined;
  readonly records = new Map<bigint, MessageInitShape<typeof CommitReplySchema>>();
  private served!: Served;

  private constructor(private readonly o: FakeKvOptions) {
    this.store = new FakeStore(o.operator);
    this.gate = new FakeGate(o);
  }

  static async start(o: FakeKvOptions): Promise<FakeKv> {
    const f = new FakeKv(o);
    f.served = await serve((r) => r.service(Instance, f.impl()), o.identity, o.host);
    return f;
  }

  get endpoint(): string { return this.served.endpoint; }
  close(): Promise<void> { return this.served.close(); }
  methods(): string[] { return this.seen.map((s) => s.method); }

  admit(method: string, ctx: HandlerContext, first: Uint8Array): Admitted {
    const s: Seen = { method, header: new Headers(ctx.requestHeader) };
    this.seen.push(s);
    // Every answer carries the instance's own clock, as hyper's date does.
    ctx.responseHeader.set("date", new Date((this.o.nowMs ?? Date.now)()).toUTCString());
    s.admitted = this.gate.admit(method, ctx.requestHeader, first);
    return s.admitted;
  }

  // The gate hashes the decoded request encoded again, not the bytes that
  // came: the wire bytes are checked against the Rust instance (e2e).
  private unary<D extends DescMessage, R>(method: string, desc: D, fn: (req: MessageShape<D>) => R) {
    return (req: MessageShape<D>, ctx: HandlerContext): R => {
      this.admit(method, ctx, toBinary(desc, req));
      return fn(req);
    };
  }

  private impl(): Partial<ServiceImpl<typeof Instance>> {
    const st = this.store;
    const m = Instance.method;
    const info = (fn: (i: StreamInfo) => void) => (req: { stream: Uint8Array }) => { const i = st.stream(req.stream).info; fn(i); return i; };
    return {
      status: this.unary("Status", m.status.input, () => ({ applied: st.last, operator: this.o.operator.toLowerCase() })),
      begin: this.unary("Begin", m.begin.input, () => ({ snapshot: st.last })),
      scan: this.unary("Scan", ScanRequestSchema, (r) => st.scan(r.stream, { ...r, limit: r.limit || 1000 }, this.o.inlineMax ?? 8)),
      getStream: this.unary("GetStream", m.getStream.input, (r) => st.stream(r.stream).info),
      createStream: this.unary("CreateStream", m.createStream.input, (r) => st.create(r.name)),
      grantAdmin: this.unary("GrantAdmin", m.grantAdmin.input, (r) => info((i) => i.admins.push(r.principalId))(r)),
      renounceAdmin: this.unary("RenounceAdmin", m.renounceAdmin.input, info((i) => { i.admins = i.admins.filter((a) => a !== st.principal); })),
      revokeAdmin: this.unary("RevokeAdmin", m.revokeAdmin.input, (r) => info((i) => { i.admins = i.admins.filter((a) => a !== r.principalId); })(r)),
      grantWriter: this.unary("GrantWriter", m.grantWriter.input, (r) => info((i) => i.writers.push(r.principalId))(r)),
      revokeWriter: this.unary("RevokeWriter", m.revokeWriter.input, (r) => info((i) => { i.writers = i.writers.filter((a) => a !== r.principalId); })(r)),
      setWriterCap: this.unary("SetWriterCap", m.setWriterCap.input, (r) => info((i) => {
        i.writerCaps = i.writerCaps.filter((c) => c.principalId !== r.principalId);
        if (r.capped) i.writerCaps.push(create(WriterCapSchema, { principalId: r.principalId, maxRecordBytesPerDay: r.maxRecordBytesPerDay }));
      })(r)),
      offerOwnership: this.unary("OfferOwnership", m.offerOwnership.input, (r) => info((i) => { i.pendingAccount = r.toAccount; })(r)),
      withdrawOffer: this.unary("WithdrawOffer", m.withdrawOffer.input, info((i) => { i.pendingAccount = ""; })),
      acceptOwnership: this.unary("AcceptOwnership", m.acceptOwnership.input, info((i) => { i.ownerAccount = st.account; i.pendingAccount = ""; })),
      dropStream: this.unary("DropStream", m.dropStream.input, info((i) => { i.dropMark = st.write([]); i.state = StreamState.DROPPED; })),
      get: (req, ctx) => this.get(req, ctx),
      commit: (reqs, ctx) => fakeCommit(this, reqs, ctx),
    };
  }

  private async *get(req: MessageShape<typeof GetRequestSchema>, ctx: HandlerContext): AsyncGenerator<MessageInitShape<typeof GetPartSchema>> {
    this.admit("Get", ctx, toBinary(GetRequestSchema, req));
    const at = req.at === 0n ? this.store.last : req.at;
    const v = this.store.read(req.stream, req.key, at);
    const value = v?.value;
    if (!value) return yield { found: false, at };
    const n = this.o.partSize ?? 1 << 20;
    if (this.o.shortGet) return yield { found: true, version: v.commit, at, size: BigInt(value.length), data: value.subarray(1) };
    yield { found: true, version: v.commit, at, size: BigInt(value.length), data: value.subarray(0, n) };
    for (let o = n; o < value.length; o += n) yield { data: value.subarray(o, o + n) };
  }
}
