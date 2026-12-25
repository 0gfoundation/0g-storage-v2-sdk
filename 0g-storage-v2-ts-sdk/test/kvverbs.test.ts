import { afterEach, describe, expect, it } from "vitest";
import { UsageError } from "../src/errors.js";
import { OutcomeKind, WriteVerdict, type OutcomeRequest } from "../src/gen/kvinstance/v1/instance_pb.js";
import { kvKeySigner } from "../src/kv/auth.js";
import { KvClient, type KvStream } from "../src/kv/client.js";
import { KV_BLIND, KV_RIGHTS } from "../src/kv/limits.js";
import { encodeRecord, type KvOp, type KvWrite } from "../src/kv/record.js";
import { __setNonce } from "../src/kv/txn.js";
import { FakeKvNode } from "./support/kvnode.js";

const signer = kvKeySigner("11".repeat(32));
const OWNER = "01938a8e-0000-7000-8000-00000000000a";
const W = "01938a8e-0000-7000-8000-00000000000b";
const te = new TextEncoder();
const closers: (() => unknown)[] = [];
afterEach(async () => { for (const c of closers.splice(0).reverse()) await c(); });

// client is a KvClient of a fake node uploading every record at 100 and
// answering it committed, k = "v0" read at applied 90; its stream s; and
// the fake. Every record's nonce is {1, 0, …}.
async function client(): Promise<{ c: KvClient; node: FakeKvNode; s: KvStream; nonce: Uint8Array }> {
  const nonce = new Uint8Array(16);
  nonce[0] = 1;
  closers.push(__setNonce(() => nonce.slice()));
  const node = new FakeKvNode({
    write: () => ({ verdict: WriteVerdict.UPLOADED, position: 100n }),
    outcome: (req: OutcomeRequest) => ({ kind: req.position === 100n ? OutcomeKind.COMMITTED : OutcomeKind.NONE, applied: 100n }),
    get: () => [{ found: true, version: 40n, applied: 90n, size: 2n, data: te.encode("v0") }],
  });
  await node.start();
  closers.push(() => node.close());
  const c = await KvClient.connect({ node: node.endpoint, signer, insecureTransport: true });
  closers.push(() => c.close());
  return { c, node, s: c.stream(OWNER, "s"), nonce };
}

// blindRecord is the bytes of a blind record on s of writes and ops.
const blindRecord = (s: KvStream, nonce: Uint8Array, writes: KvWrite[], ops: KvOp[]) =>
  encodeRecord({ nonce, stream: s.id, snapshot: KV_BLIND, reads: [], writes, ops });

type Verb = (c: KvClient, s: KvStream) => Promise<unknown>;

// TS-12: as GO-12's verb rows, each verb sends exactly its record.
describe("each verb", () => {
  const k = te.encode("k");
  const rows: [string, Verb, (s: KvStream, n: Uint8Array) => Uint8Array][] = [
    ["create", (c, s) => c.create(s), (s, n) => blindRecord(s, n, [], [{ op: "create", name: te.encode("s") }])],
    ["drop", (c, s) => c.drop(s), (s, n) => blindRecord(s, n, [], [{ op: "drop" }])],
    ["grant", (c, s) => c.grant(s, W, KV_RIGHTS.read | KV_RIGHTS.write), (s, n) => blindRecord(s, n, [], [{ op: "grant", account: W, rights: 3 }])],
    ["revoke", (c, s) => c.revoke(s, W, KV_RIGHTS.admin), (s, n) => blindRecord(s, n, [], [{ op: "revoke", account: W, rights: 4 }])],
    ["setPublic", (c, s) => c.setPublic(s, true), (s, n) => blindRecord(s, n, [], [{ op: "setPublic", public: true }])],
    ["put", (c, s) => c.put(s, "k", "v"), (s, n) => blindRecord(s, n, [{ kind: "put", key: k, value: te.encode("v") }], [])],
    ["delete", (c, s) => c.delete(s, "k"), (s, n) => blindRecord(s, n, [{ kind: "delete", key: k }], [])],
    [
      "run",
      (c, s) => c.run(s, async (tx) => { tx.put("k", (await tx.get("k")).value!); }),
      (s, n) => encodeRecord({ nonce: n, stream: s.id, snapshot: 90n, reads: [k], writes: [{ kind: "put", key: k, value: te.encode("v0") }], ops: [] }),
    ],
  ];

  it.each(rows)("%s sends its record once and answers its commit", async (_, verb, want) => {
    const { c, node, s, nonce } = await client();
    expect(await verb(c, s)).toEqual({ position: 100n, outcome: { kind: "committed", applied: 100n } });
    expect(node.records).toEqual([want(s, nonce)]);
  });

  it("sends a delete's value as length 0", async () => {
    const { c, node, s } = await client();
    await c.delete(s, "k");
    // The record ends with the delete: code, key length, key, value length.
    expect([...node.records[0]!.subarray(-8)]).toEqual([2, 0, 1, ...te.encode("k"), 0, 0, 0, 0]);
  });

  it.each([
    ["grant rights 0", (c: KvClient, s: KvStream) => c.grant(s, W, 0)],
    ["revoke rights 8", (c: KvClient, s: KvStream) => c.revoke(s, W, 8)],
    ["grant to a malformed account", (c: KvClient, s: KvStream) => c.grant(s, "w", KV_RIGHTS.read)],
    ["delete of an empty key", (c: KvClient, s: KvStream) => c.delete(s, "")],
  ])("refuses %s before any write", async (_, verb) => {
    const { c, node, s } = await client();
    await expect(verb(c, s)).rejects.toThrow(UsageError);
    expect(node.calls("write")).toHaveLength(0);
  });
});
