import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Code, ConnectError } from "@connectrpc/connect";
import { afterEach, describe, expect, it } from "vitest";
import { StorageError, UsageError } from "../src/errors.js";
import { KV_TESTNET_DOMAIN, kvKeySigner } from "../src/kv/auth.js";
import { KvClient, type KvConnectOptions } from "../src/kv/client.js";
import { dialNode } from "../src/kv/node.js";
import { KV_TUNING } from "../src/tuning.js";
import { FakeKvNode, type KvHandlers } from "./support/kvnode.js";
import { mintTestCa } from "./support/testca.js";

const signer = kvKeySigner("11".repeat(32));
const closers: (() => unknown)[] = [];
afterEach(async () => { for (const c of closers.splice(0).reverse()) await c(); });

async function fake(h: KvHandlers = {}, identity?: Parameters<FakeKvNode["start"]>[0]) {
  const node = new FakeKvNode(h);
  await node.start(identity);
  closers.push(() => node.close());
  return node;
}

async function connect(o: KvConnectOptions): Promise<KvClient> {
  const c = await KvClient.connect(o);
  closers.push(() => c.close());
  return c;
}

// TS-08: the node's address, and plaintext to a loopback host alone.
describe("dialNode", () => {
  it.each([
    [{ insecureTransport: true }, "10.0.0.1:7600", /loopback/],
    [{ insecureTransport: true }, "kv.example:7600", /loopback/],
    [{ insecureTransport: true, ca: "pem" }, "127.0.0.1:7600", /ca and insecureTransport/],
    [{}, "kv.example", /host:port/],
    [{}, "https://kv.example:7600", /host:port/],
  ] as const)("refuses %j to %s", async (o, address, why) => {
    const err = await dialNode(address, o).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(UsageError);
    expect((err as Error).message).toMatch(why);
  });

  it("dials localhost in plaintext at a loopback address", async () => {
    const node = await fake();
    const conn = await dialNode(`localhost:${node.endpoint.slice(node.endpoint.lastIndexOf(":") + 1)}`, { insecureTransport: true });
    closers.push(() => conn.close());
    expect((await conn.client.params({})).chunkSize).toBe(4096n);
  });
});

// TS-08
describe("KvClient.connect", () => {
  it("defaults maxResends, outcomePollMs and the domain, 0 included, and keeps what it is given", async () => {
    expect(KV_TUNING).toEqual({ maxResends: 3, outcomePollMs: 1000 });
    const node = await fake();
    for (const o of [{}, { maxResends: 0, outcomePollMs: 0 }]) {
      const c = await connect({ node: node.endpoint, signer, insecureTransport: true, ...o });
      expect([c["maxResends"], c["outcomePollMs"], c["domain"]]).toEqual([3, 1000, KV_TESTNET_DOMAIN]);
    }
    const domain = { chainId: 7n, verifyingContract: "0x" + "ab".repeat(20) };
    const c = await connect({ node: node.endpoint, signer, insecureTransport: true, maxResends: 5, outcomePollMs: 10, domain });
    expect([c["maxResends"], c["outcomePollMs"], c["domain"]]).toEqual([5, 10, domain]);
  });

  it.each([
    [{ maxResends: -1 }, /maxResends/],
    [{ maxResends: 1.5 }, /maxResends/],
    [{ outcomePollMs: -1 }, /outcomePollMs/],
    [{ signer: {} as never }, /signer/],
    [{ node: "10.0.0.1:7600" }, /loopback/],
    [{ node: "kv.example" }, /host:port/],
  ] as [Partial<KvConnectOptions>, RegExp][])("refuses %j before any call", async (o, why) => {
    const err = await KvClient.connect({ node: "127.0.0.1:7600", signer, insecureTransport: true, ...o }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(UsageError);
    expect((err as Error).message).toMatch(why);
  });

  it("asks params once and keeps the chunk size", async () => {
    const node = await fake({ params: () => ({ chunkSize: 1024n }) });
    const c = await connect({ node: node.endpoint, signer, insecureTransport: true });
    expect(c["writer"].chunkSize).toBe(1024n);
    expect(node.calls("params")).toHaveLength(1);
  });

  // DK-01
  it("names the node's account from params, empty before the node's lookup", async () => {
    const id = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b";
    const node = await fake({ params: () => ({ chunkSize: 4096n, accountId: id }) });
    const c = await connect({ node: node.endpoint, signer, insecureTransport: true });
    expect(c.account).toBe(id);
    expect(node.calls("params")).toHaveLength(1);
    const unread = await fake({});
    expect((await connect({ node: unread.endpoint, signer, insecureTransport: true })).account).toBe("");
  });

  it("throws a params error with its code, and a chunk size of 0", async () => {
    const unread = await fake({ params: () => { throw new ConnectError("no layout yet", Code.Unavailable); } });
    const err = await KvClient.connect({ node: unread.endpoint, signer, insecureTransport: true }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ConnectError);
    expect((err as ConnectError).code).toBe(Code.Unavailable);
    const zero = await fake({ params: () => ({ chunkSize: 0n }) });
    await expect(KvClient.connect({ node: zero.endpoint, signer, insecureTransport: true })).rejects.toThrow(StorageError);
    expect(zero.calls("params")).toHaveLength(1);
  });
});

// TS-08: the node's certificate is verified against the roots the caller
// gave, or Node's own.
describe("KvClient.connect over TLS", () => {
  it("verifies the node against ca, as PEM text or the path of a PEM file", async () => {
    const ca = mintTestCa();
    const node = await fake({}, ca.leaf);
    await connect({ node: node.endpoint, signer, ca: ca.caPem });
    const dir = await mkdtemp(join(tmpdir(), "kv-"));
    closers.push(() => rm(dir, { recursive: true, force: true }));
    await writeFile(join(dir, "ca.pem"), ca.caPem);
    await connect({ node: node.endpoint, signer, ca: join(dir, "ca.pem") });
    expect(node.calls("params")).toHaveLength(2);
  });

  it.each([false, true])("fails without the node's roots, or with another CA's, NODE_TLS_REJECT_UNAUTHORIZED=0 %s, reaching no handler", async (env) => {
    const node = await fake({}, mintTestCa().leaf);
    const before = process.env.NODE_TLS_REJECT_UNAUTHORIZED;
    if (env) process.env.NODE_TLS_REJECT_UNAUTHORIZED = "0";
    try {
      await expect(KvClient.connect({ node: node.endpoint, signer })).rejects.toThrow(/certificate/);
      await expect(KvClient.connect({ node: node.endpoint, signer, ca: mintTestCa().caPem })).rejects.toThrow(/certificate/);
    } finally {
      if (before === undefined) delete process.env.NODE_TLS_REJECT_UNAUTHORIZED;
      else process.env.NODE_TLS_REJECT_UNAUTHORIZED = before;
    }
    expect(node.calls("params")).toEqual([]);
  });

  it.each(["secret-looking-text", "/etc/0g/secret-looking-ca.pem"])("refuses a ca holding no certificate, naming ca and never quoting it: %s", async (ca) => {
    const err = await KvClient.connect({ node: "kv.example:7600", signer, ca }).catch((e: unknown) => e) as Error;
    expect(err).toBeInstanceOf(UsageError);
    expect(err.message).toMatch(/^ca /);
    expect(err.message).not.toContain("secret-looking");
  });
});
