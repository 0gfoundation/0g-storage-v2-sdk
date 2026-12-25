import * as http2 from "node:http2";
import type { DescMessage, MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError, createContextKey, createContextValues, type HandlerContext } from "@connectrpc/connect";
import type { Identity } from "../../src/auth/binding.js";
import {
  KvNode, type DeletableReplySchema, type DeletableRequest, type ForgetReplySchema, type ForgetRequest, type GetPartSchema, type GetRequest,
  type OutcomeReplySchema, type OutcomeRequest, type ParamsReplySchema, type ScanReplySchema, type ScanRequest, type StatusReplySchema,
  type StatusRequest, type StreamReplySchema, type StreamRequest, type WriteHeader, type WriteReplySchema,
} from "../../src/gen/kvinstance/v1/instance_pb.js";
import { serve, type Served } from "./servers.js";

type Answer<S extends DescMessage> = MessageInitShape<S> | Promise<MessageInitShape<S>>;

// BREAK is a write handler's answer that closes the call's stream without a
// reply, as a node lost mid-write does.
export const BREAK = Symbol("break");

// KvHandlers are a fake node's answers, one per RPC. A handler throws a
// ConnectError to answer an error. An unset one answers Unimplemented, but
// params, which answers chunk size 4096.
export interface KvHandlers {
  params?: () => Answer<typeof ParamsReplySchema>;
  write?: (header: WriteHeader, record: Uint8Array) => Answer<typeof WriteReplySchema> | typeof BREAK | Promise<typeof BREAK>;
  get?: (req: GetRequest) => MessageInitShape<typeof GetPartSchema>[] | Promise<MessageInitShape<typeof GetPartSchema>[]>;
  scan?: (req: ScanRequest) => Answer<typeof ScanReplySchema>;
  outcome?: (req: OutcomeRequest) => Answer<typeof OutcomeReplySchema>;
  stream?: (req: StreamRequest) => Answer<typeof StreamReplySchema>;
  status?: (req: StatusRequest) => Answer<typeof StatusReplySchema>;
  deletable?: (req: DeletableRequest) => Answer<typeof DeletableReplySchema>;
  forget?: (req: ForgetRequest) => Answer<typeof ForgetReplySchema>;
}

export type KvMethod = keyof KvHandlers;

const nodeRequest = createContextKey<http2.Http2ServerRequest | undefined>(undefined);

// FakeKvNode is a scripted KvNode in the test process, plaintext or TLS
// presenting an identity, for what the example instance cannot stage
// exactly: a lagging stream answer, conflicts in a row, a broken write. Its
// handlers can change while it serves.
export class FakeKvNode {
  // The requests each RPC took, in order; a write's is its header.
  private readonly seen = new Map<KvMethod, unknown[]>();
  // Every record a write received, and each write's data part sizes.
  readonly records: Uint8Array[] = [];
  readonly partSizes: number[][] = [];
  private served: Served | undefined;

  constructor(public handlers: KvHandlers = {}) {}

  get endpoint(): string {
    if (!this.served) throw new Error("the fake KV node is not started");
    return this.served.endpoint;
  }

  calls(method: KvMethod): unknown[] {
    return this.seen.get(method) ?? [];
  }

  async start(identity?: Identity): Promise<string> {
    const unary = <R>(method: Exclude<KvMethod, "params" | "write" | "get">) => async (req: R) => {
      this.take(method, req);
      const h = this.handlers[method] as ((r: R) => unknown) | undefined;
      if (!h) throw new ConnectError(`fake KV node: ${method} unscripted`, Code.Unimplemented);
      return h(req) as never;
    };
    this.served = await serve((r) => r.service(KvNode, {
      params: async (req) => {
        this.take("params", req);
        return this.handlers.params ? this.handlers.params() : { chunkSize: 4096n };
      },
      write: async (parts, ctx) => {
        let header: WriteHeader | undefined;
        const data: Uint8Array[] = [];
        for await (const p of parts) {
          if (p.part.case === "header" && header === undefined && data.length === 0) header = p.part.value;
          else if (p.part.case === "data" && header !== undefined) data.push(p.part.value);
          else throw new ConnectError("fake KV node: a write is its header, then data parts", Code.InvalidArgument);
        }
        if (!header) throw new ConnectError("fake KV node: a write without a header", Code.InvalidArgument);
        this.take("write", header);
        const record = Buffer.concat(data);
        this.records.push(new Uint8Array(record));
        this.partSizes.push(data.map((d) => d.length));
        if (!this.handlers.write) throw new ConnectError("fake KV node: write unscripted", Code.Unimplemented);
        const answer = await this.handlers.write(header, new Uint8Array(record));
        if (answer === BREAK) return breakStream(ctx);
        return answer;
      },
      get: (req) => this.get(req),
      scan: unary("scan"),
      outcome: unary("outcome"),
      stream: unary("stream"),
      status: unary("status"),
      deletable: unary("deletable"),
      forget: unary("forget"),
    }), identity, "127.0.0.1", (req) => createContextValues().set(nodeRequest, req as http2.Http2ServerRequest));
    return this.served.endpoint;
  }

  async close(): Promise<void> {
    await this.served?.close();
  }

  private async *get(req: GetRequest): AsyncIterable<MessageInitShape<typeof GetPartSchema>> {
    this.take("get", req);
    if (!this.handlers.get) throw new ConnectError("fake KV node: get unscripted", Code.Unimplemented);
    yield* await this.handlers.get(req);
  }

  private take(method: KvMethod, req: unknown): void {
    const list = this.seen.get(method) ?? [];
    list.push(req);
    this.seen.set(method, list);
  }
}

// breakStream resets the call's HTTP/2 stream, so no reply and no status
// reach the client, and waits for the handler's context to end with it.
function breakStream(ctx: HandlerContext): Promise<never> {
  ctx.values.get(nodeRequest)?.stream.close(http2.constants.NGHTTP2_INTERNAL_ERROR);
  return new Promise<never>((_, reject) => {
    if (ctx.signal.aborted) reject(ctx.signal.reason);
    ctx.signal.addEventListener("abort", () => reject(ctx.signal.reason), { once: true });
  });
}
