import type { Client } from "@connectrpc/connect";
import { StorageError, UsageError } from "./errors.js";
import type { GetLayoutResponse, LayoutService } from "./gen/layout/v1/layout_pb.js";

// The limits every peer derives from the layout package's constants
// (testdata/conformance/limits.json): a message carries one chunk plus
// framing, a file at most so many chunks, and an upload's label at most so
// many bytes (empty is no label).
export const MAX_CHUNK_SIZE = 4 * 1024 * 1024;
export const MAX_MESSAGE_SIZE = MAX_CHUNK_SIZE + 64 * 1024;
export const MAX_CHUNKS_PER_FILE = 58254;
export const MAX_LABEL_SIZE = 32;

// Label is an upload's label as a caller names it: its bytes, or text taken
// as its UTF-8 bytes; empty for none. The layout reads it as opaque bytes.
export type Label = Uint8Array | string;

// labelOf is label's bytes, empty when absent; one of more than
// MAX_LABEL_SIZE bytes is a UsageError, before anything is sent.
export function labelOf(label: Label | undefined): Uint8Array {
  const b = typeof label === "string" ? new TextEncoder().encode(label) : label ?? new Uint8Array();
  if (b.length > MAX_LABEL_SIZE) throw new UsageError(`a label is at most ${MAX_LABEL_SIZE} bytes, not ${b.length}`);
  return b;
}
// The largest page of a user's files ListFiles answers (ListFilesRequest).
export const MAX_LIST_LIMIT = 1000;

// NodeRef is a storage node as the layout names it. operatorAddress is the
// address its certificate's binding must recover to; empty only in insecure
// mode.
export interface NodeRef {
  providerId: bigint;
  endpoint: string;
  operatorAddress: string;
}

export interface Segment {
  startPos: bigint;
  stripes: NodeRef[][];
}

// Layout is the placement of every position at one epoch, and the largest
// file the layout takes.
export interface Layout {
  epoch: bigint;
  r: number;
  chunkSize: bigint;
  maxFileSize: bigint;
  segments: Segment[];
}

export function layoutFromProto(resp: GetLayoutResponse): Layout {
  return {
    epoch: resp.epoch,
    r: resp.r,
    chunkSize: resp.chunkSize,
    maxFileSize: resp.maxFileSize,
    segments: resp.segments.map((s) => ({
      startPos: s.startPos,
      stripes: s.stripes.map((st) => st.nodes.map((n) => ({ providerId: n.providerId, endpoint: n.endpoint, operatorAddress: n.operatorAddress }))),
    })),
  };
}

// project maps pos to its stripe and that stripe's replicas, head to tail:
// the segment with the greatest start ≤ pos, then stripe pos mod its stripe
// count.
export function project(l: Layout, pos: bigint): { stripe: number; replicas: NodeRef[] } {
  let seg: Segment | undefined;
  for (const s of l.segments) {
    if (s.startPos > pos) break;
    seg = s;
  }
  if (!seg || seg.stripes.length === 0) throw new StorageError(`layout at epoch ${l.epoch} places no stripe at position ${pos}`);
  const stripe = Number(pos % BigInt(seg.stripes.length));
  return { stripe, replicas: [...seg.stripes[stripe]!] };
}

// nodeKey names a node by all three fields: a connection verified one
// operator's binding, so a node the layout names another way is another.
export const nodeKey = (n: NodeRef): string => `${n.providerId}|${n.endpoint}|${n.operatorAddress}`;

// nodesOf is every node l names, each once, in layout order.
export function nodesOf(l: Layout): NodeRef[] {
  const seen = new Map<string, NodeRef>();
  for (const s of l.segments) for (const st of s.stripes) for (const n of st) if (!seen.has(nodeKey(n))) seen.set(nodeKey(n), n);
  return [...seen.values()];
}

// firstReplica is the replica of a chain of r a verified read of pos asks
// first: Go's placement.FirstReplica, its product wrapped at 64 bits.
export function firstReplica(pos: bigint, r: number): number {
  return Number((BigInt.asUintN(64, pos * 0x9e3779b97f4a7c15n) >> 32n) % BigInt(r));
}

export type LayoutApi = Pick<Client<typeof LayoutService>,
  "getLayout" | "nextTokens" | "submitUpload" | "completeUpload" | "getFile" | "getFileByHash" | "deleteFile" | "listFiles" | "getStanding" | "getPrices" | "setFileVisibility" | "stopPaying" | "endReadGrants"
  | "grantUpload" | "revokeUpload" | "listUploadGrants" | "listUploads" | "grantLogReader" | "revokeLogReader" | "listLogReaders">;

// Placement is the client's layout cache. A refresh never moves it to an
// older epoch: refreshes in flight at once may be answered in either order.
// onRefresh sees the cached layout after each refresh, to close the
// connections of nodes it no longer names.
export class Placement {
  private cached: Layout | undefined;
  constructor(
    private readonly api: Pick<LayoutApi, "getLayout" | "nextTokens">,
    private readonly onRefresh: (l: Layout) => void = () => {},
  ) {}

  async refresh(signal?: AbortSignal): Promise<Layout> {
    const l = layoutFromProto(await this.api.getLayout({}, signal ? { signal } : {}));
    if (!this.cached || l.epoch >= this.cached.epoch) this.cached = l;
    this.onRefresh(this.cached);
    return this.cached;
  }

  async current(signal?: AbortSignal): Promise<Layout> {
    return this.cached ?? this.refresh(signal);
  }

  async resolve(pos: bigint, signal?: AbortSignal): Promise<{ epoch: bigint; replicas: NodeRef[] }> {
    const l = await this.current(signal);
    return { epoch: l.epoch, replicas: project(l, pos).replicas };
  }

  // tokens asks for n retry positions for fileId, and the write capability
  // that covers them; only the file's owner may, while it is PENDING.
  async tokens(fileId: bigint, n: number, signal?: AbortSignal): Promise<{ startPos: bigint; capability: Uint8Array }> {
    const resp = await this.api.nextTokens({ fileId, count: n }, signal ? { signal } : {});
    return { startPos: resp.startPos, capability: resp.writeCapability };
  }
}
