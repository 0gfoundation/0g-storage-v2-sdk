import { afterEach, describe, expect, it } from "vitest";
import type { MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { createGrpcTransport } from "@connectrpc/connect-node";
import { KvNode, WriteVerdict, type WritePartSchema } from "../src/gen/kvinstance/v1/instance_pb.js";
import { BREAK, FakeKvNode, type KvHandlers } from "./support/kvnode.js";
import { uncaughtDuring } from "./support/uncaught.js";

const nodes: FakeKvNode[] = [];
afterEach(async () => { for (const n of nodes.splice(0)) await n.close(); });

async function started(h: KvHandlers = {}) {
  const node = new FakeKvNode(h);
  nodes.push(node);
  const client = createClient(KvNode, createGrpcTransport({ baseUrl: `http://${await node.start()}` }));
  return { node, client };
}

async function* parts(...ps: MessageInitShape<typeof WritePartSchema>[]) {
  yield* ps;
}

const header = { owner: new Uint8Array(16).fill(1), dataHash: new Uint8Array(32).fill(2), size: 4n, signedAt: 9n, signature: new Uint8Array(65) };
const enc = (s: string) => new TextEncoder().encode(s);

// The scripted node the TS-08 to TS-20 unit tests run against.
describe("the fake KV node", () => {
  it("assembles a write's header and data parts before its handler", async () => {
    let got: [bigint, string] | undefined;
    const { node, client } = await started({
      write: (h, record) => { got = [h.size, Buffer.from(record).toString()]; return { verdict: WriteVerdict.UPLOADED, position: 100n }; },
    });
    const reply = await client.write(parts({ part: { case: "header", value: header } }, { part: { case: "data", value: enc("ab") } }, { part: { case: "data", value: enc("cd") } }));
    expect(reply.position).toBe(100n);
    expect(got).toEqual([4n, "abcd"]);
    expect(node.records).toEqual([enc("abcd")]);
    expect(node.partSizes).toEqual([[2, 2]]);
    expect(node.calls("write")).toMatchObject([{ size: 4n, signedAt: 9n }]);
  });

  it("closes a write's stream without a reply on BREAK", async () => {
    const { node, client } = await started({ write: () => BREAK });
    const uncaught = await uncaughtDuring(async () => {
      const err = await client.write(parts({ part: { case: "header", value: header } }, { part: { case: "data", value: enc("ab") } })).catch((e: unknown) => e);
      expect(err).toBeInstanceOf(ConnectError);
    });
    expect(uncaught).toEqual([]);
    expect(node.records).toHaveLength(1);
  });

  it("answers chunk size 4096 to params unless scripted, and Unimplemented to an unscripted call", async () => {
    const { node, client } = await started();
    expect((await client.params({})).chunkSize).toBe(4096n);
    expect(node.calls("params")).toHaveLength(1);
    const err = await client.status({}).catch((e: unknown) => e);
    expect(ConnectError.from(err).code).toBe(Code.Unimplemented);
    node.handlers.params = () => ({ chunkSize: 0n });
    expect((await client.params({})).chunkSize).toBe(0n);
  });

  it("streams a get's scripted parts", async () => {
    const { node, client } = await started({ get: () => [{ found: true, size: 4n, data: enc("ab") }, { data: enc("cd") }] });
    const got: string[] = [];
    for await (const p of client.get({ key: enc("k") })) got.push(Buffer.from(p.data).toString());
    expect(got).toEqual(["ab", "cd"]);
    expect(node.calls("get")).toMatchObject([{ key: enc("k") }]);
  });
});
