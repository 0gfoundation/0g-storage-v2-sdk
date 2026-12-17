import { createServer, type AddressInfo } from "node:net";
import { afterEach, describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  LAYOUT_CERT_CONTEXT, NODE_CERT_CONTEXT, USER_CERT_CONTEXT, addressOf, mintIdentity, readBinding,
} from "../src/auth/binding.js";
import { dialTarget } from "../src/auth/session.js";
import { StorageError, UsageError } from "../src/errors.js";
import { GetLayoutResponseSchema } from "../src/gen/layout/v1/layout_pb.js";
import { EntryState, ReadResponseSchema } from "../src/gen/storage/v1/storage_pb.js";
import { GrpcNodeTransport, dialLayout } from "../src/transport.js";
import { DEFAULT_TUNING } from "../src/tuning.js";
import { serveLayout, serveNode, type Served } from "./support/servers.js";
import { unhex } from "./support/vectors.js";

const operatorKey = unhex("22".repeat(32));
const operator = addressOf(operatorKey);
const userKey = unhex("44".repeat(32));
const user = mintIdentity(USER_CERT_CONTEXT, 0n, userKey);
const t = { ...DEFAULT_TUNING, rpcTimeoutMs: 2_000 };
const soon = () => Date.now() + 2_000;

let servers: Served[] = [];
let transports: { close(): unknown }[] = [];
afterEach(async () => {
  for (const tr of transports) await tr.close();
  for (const s of servers) await s.close();
  servers = [];
  transports = [];
});

async function node(providerId: bigint, reads: { n: number } = { n: 0 }) {
  const s = await serveNode({
    read: (req) => {
      reads.n++;
      return create(ReadResponseSchema, { state: EntryState.DATA, payload: new TextEncoder().encode(`pos ${req.position}`) });
    },
  }, mintIdentity(NODE_CERT_CONTEXT, providerId, operatorKey));
  servers.push(s);
  return s;
}

function transport(identity: typeof user | undefined = user) {
  const tr = new GrpcNodeTransport({ insecure: false, identity }, t);
  transports.push(tr);
  return tr;
}

describe("GrpcNodeTransport, secure", () => {
  it("reads from a node bound to the provider and operator the layout names, presenting the user's certificate", async () => {
    const s = await node(7n);
    const got = await transport().read({ providerId: 7n, endpoint: s.endpoint, operatorAddress: operator }, { epoch: 1n, position: 3n, ticket: new Uint8Array() }, soon());
    expect(got.state).toBe(EntryState.DATA);
    expect(new TextDecoder().decode(got.payload)).toBe("pos 3");
    expect(readBinding(USER_CERT_CONTEXT, s.clientCerts[0]!)).toEqual({ providerId: 0n, signer: addressOf(userKey) });
  });

  it("sends the read's ticket on the wire", async () => {
    const tickets: Uint8Array[] = [];
    const s = await serveNode({
      read: (req) => {
        tickets.push(req.ticket);
        return create(ReadResponseSchema, { state: EntryState.EMPTY });
      },
    }, mintIdentity(NODE_CERT_CONTEXT, 7n, operatorKey));
    servers.push(s);
    await transport().read({ providerId: 7n, endpoint: s.endpoint, operatorAddress: operator }, { epoch: 1n, position: 3n, ticket: new Uint8Array([1, 2, 3]) }, soon());
    expect(tickets).toEqual([new Uint8Array([1, 2, 3])]);
  });

  it("sends nothing to a node bound to another identity, failing as a down node does", async () => {
    const reads = { n: 0 };
    const s = await node(8n, reads);
    const err = await transport().read({ providerId: 7n, endpoint: s.endpoint, operatorAddress: operator }, { epoch: 1n, position: 3n, ticket: new Uint8Array() }, soon()).catch((e) => e);
    expect(err).toBeInstanceOf(ConnectError);
    expect((err as ConnectError).code).toBe(Code.Unavailable);
    expect((err as ConnectError).rawMessage).toContain("want (provider 7");
    expect(reads.n).toBe(0);
  });

  it("fails a call to a server that speaks no TLS as a down node", async () => {
    const s = await serveNode({ read: () => create(ReadResponseSchema, { state: EntryState.DATA }) });
    servers.push(s);
    const err = await transport().read({ providerId: 7n, endpoint: s.endpoint, operatorAddress: operator }, { epoch: 1n, position: 0n, ticket: new Uint8Array() }, soon()).catch((e) => e);
    expect((err as ConnectError).code).toBe(Code.Unavailable);
  });

  it("fails a node that accepts TCP but never finishes TLS after rpcTimeoutMs, and close() releases it", async () => {
    let accepted = 0;
    let closed = 0;
    const silent = createServer((sock) => {
      accepted++;
      sock.resume(); // read, so the client's close is seen
      sock.on("close", () => closed++);
    });
    await new Promise<void>((r) => silent.listen(0, "127.0.0.1", r));
    const endpoint = `127.0.0.1:${(silent.address() as AddressInfo).port}`;
    const tr = new GrpcNodeTransport({ insecure: false, identity: user }, { ...t, rpcTimeoutMs: 300 });
    const start = Date.now();
    const err = await tr.read({ providerId: 7n, endpoint, operatorAddress: operator }, { epoch: 1n, position: 0n, ticket: new Uint8Array() }, Date.now() + 5_000).catch((e) => e);
    expect((err as ConnectError).code).toBe(Code.Unavailable);
    expect(Date.now() - start).toBeLessThan(2_000);
    const pending = tr.read({ providerId: 7n, endpoint, operatorAddress: operator }, { epoch: 1n, position: 1n, ticket: new Uint8Array() }, Date.now() + 5_000).catch((e) => e);
    await new Promise((r) => setTimeout(r, 50));
    await tr.close();
    expect(((await pending) as ConnectError).code).toBe(Code.Unavailable);
    await new Promise((r) => setTimeout(r, 50));
    expect(accepted).toBe(2);
    expect(closed).toBe(2);
    await new Promise<void>((r) => silent.close(() => r()));
  });

  it("refuses a node without an operator address before dialing it", async () => {
    const s = await node(7n);
    await expect(transport().read({ providerId: 7n, endpoint: s.endpoint, operatorAddress: "" }, { epoch: 1n, position: 0n, ticket: new Uint8Array() }, soon())).rejects.toThrow(StorageError);
    expect(s.connections()).toBe(0);
  });

  it("reads anonymously without a user identity", async () => {
    const s = await node(7n);
    const tr = new GrpcNodeTransport({ insecure: false, identity: undefined }, t);
    transports.push(tr);
    await tr.read({ providerId: 7n, endpoint: s.endpoint, operatorAddress: operator }, { epoch: 1n, position: 0n, ticket: new Uint8Array() }, soon());
    expect(s.clientCerts[0]).toHaveLength(0);
  });

  it("keeps one connection per node, and redials one a prune closed", async () => {
    const s = await node(7n);
    const tr = transport();
    const ref = { providerId: 7n, endpoint: s.endpoint, operatorAddress: operator };
    await tr.read(ref, { epoch: 1n, position: 0n, ticket: new Uint8Array() }, soon());
    await tr.read(ref, { epoch: 1n, position: 1n, ticket: new Uint8Array() }, soon());
    expect(s.connections()).toBe(1);
    tr.prune(2n, [ref]);
    await tr.read(ref, { epoch: 2n, position: 2n, ticket: new Uint8Array() }, soon());
    expect(s.connections()).toBe(1);
    tr.prune(3n, []);
    await tr.read(ref, { epoch: 3n, position: 3n, ticket: new Uint8Array() }, soon());
    expect(s.connections()).toBe(2);
    tr.prune(1n, []); // an older layout's prune closes nothing
    await tr.read(ref, { epoch: 3n, position: 4n, ticket: new Uint8Array() }, soon());
    expect(s.connections()).toBe(2);
  });

  it("fails every call once closed", async () => {
    const s = await node(7n);
    const tr = transport();
    await tr.close();
    await expect(tr.read({ providerId: 7n, endpoint: s.endpoint, operatorAddress: operator }, { epoch: 1n, position: 0n, ticket: new Uint8Array() }, soon())).rejects.toThrow("closed");
  });

  it("gives up on a node that does not answer by the deadline", async () => {
    const s = await serveNode({ read: () => new Promise(() => {}) }, mintIdentity(NODE_CERT_CONTEXT, 7n, operatorKey));
    servers.push(s);
    const err = await transport().read({ providerId: 7n, endpoint: s.endpoint, operatorAddress: operator }, { epoch: 1n, position: 0n, ticket: new Uint8Array() }, Date.now() + 300).catch((e) => e);
    expect((err as ConnectError).code).toBe(Code.DeadlineExceeded);
  });
});

describe("GrpcNodeTransport, insecure", () => {
  it("speaks plaintext HTTP/2", async () => {
    const s = await serveNode({ read: () => create(ReadResponseSchema, { state: EntryState.HOLE }) });
    servers.push(s);
    const tr = new GrpcNodeTransport({ insecure: true }, t);
    transports.push(tr);
    expect((await tr.read({ providerId: 1n, endpoint: s.endpoint, operatorAddress: "" }, { epoch: 1n, position: 0n, ticket: new Uint8Array() }, soon())).state).toBe(EntryState.HOLE);
  });
});

describe("dialLayout", () => {
  const signerKey = unhex("33".repeat(32));
  const layoutImpl = { getLayout: () => create(GetLayoutResponseSchema, { epoch: 4n }) };

  it("verifies the layout's binding to the service address", async () => {
    const s = await serveLayout(layoutImpl, mintIdentity(LAYOUT_CERT_CONTEXT, 0n, signerKey));
    servers.push(s);
    const ok = dialLayout(s.endpoint, { insecure: false, identity: user }, addressOf(signerKey), t);
    transports.push(ok);
    expect((await ok.client.getLayout({})).epoch).toBe(4n);
    const wrong = dialLayout(s.endpoint, { insecure: false, identity: user }, operator, t);
    transports.push(wrong);
    await expect(wrong.client.getLayout({})).rejects.toMatchObject({ code: Code.Unavailable });
  });

  it("refuses a service address that is not one", () => {
    expect(() => dialLayout("127.0.0.1:1", { insecure: false, identity: undefined }, "0x12", t)).toThrow(UsageError);
  });
});

describe("dialTarget", () => {
  // A URL elides the scheme's default port: https://host:443 has port "".
  it.each([
    ["https://storage.example:443", "storage.example", 443],
    ["https://[::1]:443", "::1", 443],
    ["https://127.0.0.1:8443", "127.0.0.1", 8443],
  ])("dials %s at %s port %i", (url, host, port) => {
    expect(dialTarget(new URL(url))).toEqual({ host, port });
  });
});
