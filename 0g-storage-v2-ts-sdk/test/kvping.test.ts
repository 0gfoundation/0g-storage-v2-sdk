import { Code } from "@connectrpc/connect";
import { afterEach, describe, expect, it, vi } from "vitest";
import { StorageError } from "../src/errors.js";
import { KvClient } from "../src/kv/client.js";
import { KV_TUNING } from "../src/tuning.js";
import { kvRig, type Rig } from "./support/kvrig.js";
import { Proxy } from "./support/proxy.js";

// The pings' timings shrunk for this file alone: the client reads them from
// KV_TUNING when it is made.
vi.mock("../src/tuning.js", async (importOriginal) => {
  const tuning = await importOriginal<typeof import("../src/tuning.js")>();
  return { ...tuning, KV_TUNING: Object.freeze({ ...tuning.KV_TUNING, pingIntervalMs: 200, pingTimeoutMs: 200 }) };
});

let rig: Rig | undefined;
let proxy: Proxy | undefined;
afterEach(async () => { await proxy?.close(); await rig?.close(); proxy = rig = undefined; });

describe("the KV client's keepalive", () => {
  // silenced dials a client through a proxy, makes one call, then freezes
  // the proxy: the connection is up and answering, then goes silent.
  async function silenced(): Promise<KvClient> {
    rig = await kvRig();
    proxy = await Proxy.start(rig.fake.endpoint);
    const c = await KvClient.dial({ address: proxy.endpoint, insecureTransport: true });
    await c.status();
    proxy.froze = true;
    return c;
  }

  // failsAtPing makes a call that reaches no one and hears nothing, whose
  // own deadline is 5 s away: it fails Unavailable at the ping's timeout.
  async function failsAtPing(c: KvClient): Promise<void> {
    const start = Date.now();
    const err = await c.status({ signal: AbortSignal.timeout(5_000) }).catch((e: unknown) => e);
    const took = Date.now() - start;
    expect(err).toBeInstanceOf(StorageError);
    expect((err as StorageError).code).toBe(Code.Unavailable);
    expect(took).toBeLessThan(200 + 200 + 1_000);
  }

  it("fails a call on a connection gone silent at the ping's timeout, not at its deadline", async () => {
    expect(KV_TUNING).toMatchObject({ pingIntervalMs: 200, pingTimeoutMs: 200 });
    const c = await silenced();
    try {
      await failsAtPing(c);
      expect(rig?.fake.methods()).toEqual(["Status"]);
    } finally {
      // Closed at once, while the dead connection's socket is still closing:
      // its late error must find a listener, or it ends the process.
      c.close();
    }
  }, 10_000);

  it("fails a retry made at once after a ping's timeout as Unavailable too, throwing nothing uncaught", async () => {
    const c = await silenced();
    try {
      await failsAtPing(c);
      await failsAtPing(c);
    } finally {
      c.close();
    }
  }, 10_000);
});
