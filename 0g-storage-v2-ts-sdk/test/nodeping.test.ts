import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { afterEach, describe, expect, it, vi } from "vitest";
import { NODE_CERT_CONTEXT, USER_CERT_CONTEXT, addressOf, mintIdentity } from "../src/auth/binding.js";
import { EntryState, ReadResponseSchema } from "../src/gen/storage/v1/storage_pb.js";
import type { NodeRef } from "../src/layout.js";
import { GrpcNodeTransport, type TransportSecurity } from "../src/transport.js";
import { DEFAULT_TUNING } from "../src/tuning.js";
import { serveNode, type Served } from "./support/servers.js";
import { uncaughtDuring } from "./support/uncaught.js";
import { unhex } from "./support/vectors.js";
import { Proxy } from "./support/proxy.js";

// The data path pings at max(rpcTimeoutMs, 10 s) and waits rpcTimeoutMs for
// the answer. The wait is shrunk through the tuning below; the 10 s floor
// on the interval is shrunk for this file alone, in every session manager
// connect makes.
const PING_INTERVAL_MS = 200;
vi.mock("@connectrpc/connect-node", async (importOriginal) => {
  const m = await importOriginal<typeof import("@connectrpc/connect-node")>();
  class Shrunk extends m.Http2SessionManager {
    constructor(...[url, pings, options]: ConstructorParameters<typeof m.Http2SessionManager>) {
      super(url, { ...pings, pingIntervalMs: PING_INTERVAL_MS }, options);
    }
  }
  return { ...m, Http2SessionManager: Shrunk };
});

const t = { ...DEFAULT_TUNING, rpcTimeoutMs: 200 };
const operatorKey = unhex("22".repeat(32));
const user = mintIdentity(USER_CERT_CONTEXT, 0n, unhex("44".repeat(32)));

let served: Served | undefined;
let proxy: Proxy | undefined;
let tr: GrpcNodeTransport | undefined;
afterEach(async () => {
  await tr?.close();
  await proxy?.close();
  await served?.close();
  served = proxy = tr = undefined;
});

const variants: [string, boolean][] = [["plaintext", true], ["verified TLS", false]];

describe.each(variants)("the data path's keepalive, %s", (_name, insecure) => {
  // silenced stands up a storage node behind a proxy, reads from it once,
  // then freezes the proxy: the connection is up and answering, then goes
  // silent.
  async function silenced(): Promise<NodeRef> {
    const impl = { read: () => create(ReadResponseSchema, { state: EntryState.DATA }) };
    served = await serveNode(impl, insecure ? undefined : mintIdentity(NODE_CERT_CONTEXT, 7n, operatorKey));
    proxy = await Proxy.start(served.endpoint);
    const security: TransportSecurity = insecure ? { insecure: true } : { insecure: false, identity: user };
    tr = new GrpcNodeTransport(security, t);
    const node = { providerId: 7n, endpoint: proxy.endpoint, operatorAddress: insecure ? "" : addressOf(operatorKey) };
    expect((await tr.read(node, { epoch: 1n, position: 0n, ticket: new Uint8Array() }, Date.now() + 2_000)).state).toBe(EntryState.DATA);
    proxy.froze = true;
    return node;
  }

  // failsAtPing reads from a node that hears nothing and answers nothing,
  // the read's deadline 5 s away: it fails Unavailable at the ping's
  // timeout.
  async function failsAtPing(node: NodeRef): Promise<void> {
    const start = Date.now();
    const err = await tr!.read(node, { epoch: 1n, position: 1n, ticket: new Uint8Array() }, Date.now() + 5_000).catch((e: unknown) => e);
    const took = Date.now() - start;
    expect(err).toBeInstanceOf(ConnectError);
    expect((err as ConnectError).code).toBe(Code.Unavailable);
    expect((err as ConnectError).rawMessage).toBe("PING timed out");
    expect(took).toBeLessThan(PING_INTERVAL_MS + t.rpcTimeoutMs + 1_000);
  }

  it("fails a read on a connection gone silent at the ping's timeout, and a close right after throws nothing uncaught", async () => {
    const node = await silenced();
    const uncaught = await uncaughtDuring(async () => {
      await failsAtPing(node);
      // Closed at once, while the dead connection's socket is still
      // closing: its late error must find a listener, or it ends the process.
      await tr!.close();
    });
    expect(uncaught).toEqual([]);
  }, 10_000);

  it("fails a retry made at once after a ping's timeout as Unavailable too, throwing nothing uncaught", async () => {
    const node = await silenced();
    const uncaught = await uncaughtDuring(async () => {
      await failsAtPing(node);
      if (insecure) {
        await failsAtPing(node);
        return;
      }
      // A verified-TLS retry made at once fails before it reaches the dead
      // session: its manager has not yet seen the session end, so it stages
      // no new connection, and the dial it asks for finds none. It never
      // reaches the window this file guards; it shows only that the retry
      // fails cleanly.
      const err = await tr!.read(node, { epoch: 1n, position: 1n, ticket: new Uint8Array() }, Date.now() + 5_000).catch((e: unknown) => e);
      expect(err).toBeInstanceOf(ConnectError);
      expect((err as ConnectError).code).toBe(Code.Unavailable);
    });
    expect(uncaught).toEqual([]);
  }, 10_000);
});
