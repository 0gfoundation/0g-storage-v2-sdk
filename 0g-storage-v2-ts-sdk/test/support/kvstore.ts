import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { keccak_256 } from "@noble/hashes/sha3.js";
import { StreamInfoSchema, StreamState, type StreamInfo } from "../../src/gen/kv/v1/kv_pb.js";
import type { MessageInitShape } from "@bufbuild/protobuf";
import type { ScanEntrySchema } from "../../src/gen/kvinstance/v1/instance_pb.js";
import { streamId } from "../../src/kv/keys.js";
import { hex } from "./vectors.js";

// Version is one write of a key: its commit and value, undefined for a
// delete.
interface Version { commit: bigint; value: Uint8Array | undefined }

interface Stream {
  info: StreamInfo;
  keys: Map<string, { key: Uint8Array; versions: Version[] }>;
  lastWrite: bigint;
}

export const keyHash = (key: Uint8Array): Uint8Array => keccak_256(key).slice(0, 16);

// FakeStore is a fake instance's data: streams with every version of every
// key, so a read at any commit sees that commit, and last, the last commit.
export class FakeStore {
  last = 0n;
  readonly streams = new Map<string, Stream>();

  constructor(private readonly operator: string, readonly principal = "p-operator", readonly account = "a-operator") {}

  create(name: string): StreamInfo {
    const id = streamId(this.operator, name);
    if (this.streams.has(hex(id))) throw new ConnectError("stream exists", Code.AlreadyExists);
    const info = create(StreamInfoSchema, { stream: id, name, creatorPrincipal: this.principal, state: StreamState.ACTIVE, ownerAccount: this.account });
    this.streams.set(hex(id), { info, keys: new Map(), lastWrite: 0n });
    return info;
  }

  stream(id: Uint8Array): Stream {
    const s = this.streams.get(hex(id));
    if (!s) throw new ConnectError("no such stream", Code.NotFound);
    return s;
  }

  // read is key's version at commit at (0: the last).
  read(id: Uint8Array, key: Uint8Array, at: bigint): Version | undefined {
    const vs = this.stream(id).keys.get(hex(key))?.versions ?? [];
    const upTo = at === 0n ? this.last : at;
    return vs.filter((v) => v.commit <= upTo).at(-1);
  }

  // write applies writes as commit last + 1.
  write(writes: { stream: Uint8Array; key: Uint8Array; value: Uint8Array | undefined }[]): bigint {
    const commit = ++this.last;
    for (const w of writes) {
      const s = this.stream(w.stream);
      const k = s.keys.get(hex(w.key)) ?? { key: w.key, versions: [] };
      k.versions.push({ commit, value: w.value });
      s.keys.set(hex(w.key), k);
      s.lastWrite = commit;
    }
    return commit;
  }

  // put commits key = value, as another committer at the layout does.
  put(id: Uint8Array, key: string, value: string): bigint {
    return this.write([{ stream: id, key: new TextEncoder().encode(key), value: new TextEncoder().encode(value) }]);
  }

  // conflict is the commit after snapshot that wrote something a read set
  // names, with the stream and the key's hash (zero for a whole stream).
  conflict(snapshot: bigint, reads: { stream: Uint8Array; keys: Uint8Array[]; wholeStream: boolean }[]): { commit: bigint; stream: Uint8Array; key: Uint8Array } | undefined {
    for (const r of reads) {
      const s = this.stream(r.stream);
      if (r.wholeStream && s.lastWrite > snapshot) return { commit: s.lastWrite, stream: r.stream, key: new Uint8Array(16) };
      for (const key of r.keys) {
        const v = s.keys.get(hex(key))?.versions.at(-1);
        if (v && v.commit > snapshot) return { commit: v.commit, stream: r.stream, key: keyHash(key) };
      }
    }
    return undefined;
  }

  // scan is a page of stream's live keys at at, as the instance pages them:
  // from the cursor (exclusive), at most limit, values of at most inlineMax
  // bytes inline; cursor is the last key while more may follow.
  scan(id: Uint8Array, o: { from: Uint8Array; to: Uint8Array; prefix: Uint8Array; limit: number; reverse: boolean; at: bigint; cursor: Uint8Array }, inlineMax: number): { entries: MessageInitShape<typeof ScanEntrySchema>[]; at: bigint; cursor: Uint8Array } {
    const at = o.at === 0n ? this.last : o.at;
    const cmp = (a: Uint8Array, b: Uint8Array) => Buffer.compare(a, b) * (o.reverse ? -1 : 1);
    const live = [...this.stream(id).keys.values()]
      .map((k) => ({ key: k.key, v: k.versions.filter((v) => v.commit <= at).at(-1) }))
      .filter((k) => k.v?.value !== undefined)
      .filter((k) => (o.prefix.length ? Buffer.from(k.key).subarray(0, o.prefix.length).equals(o.prefix) : (!o.from.length || Buffer.compare(k.key, o.from) >= 0) && (!o.to.length || Buffer.compare(k.key, o.to) < 0)))
      .filter((k) => !o.cursor.length || cmp(k.key, o.cursor) > 0)
      .sort((a, b) => cmp(a.key, b.key));
    const page = live.slice(0, o.limit);
    const entries = page.map(({ key, v }) => {
      const inline = v!.value!.length <= inlineMax;
      return { key, version: v!.commit, size: BigInt(v!.value!.length), inline, ...(inline && { value: v!.value! }) };
    });
    return { entries, at, cursor: live.length > page.length ? page.at(-1)!.key : new Uint8Array() };
  }
}
