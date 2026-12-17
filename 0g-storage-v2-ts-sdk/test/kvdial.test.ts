import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createRequire } from "node:module";
import { Code } from "@connectrpc/connect";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TESTNET } from "../src/client.js";
import { StorageError, UsageError } from "../src/errors.js";
import { KvClient } from "../src/kv/client.js";
import { KV_DOMAIN, kvRig, newKey, type Rig } from "./support/kvrig.js";
import { hex } from "./support/vectors.js";

const key = hex(newKey());
const instanceAddress = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed";
let rig: Rig | undefined;
afterEach(async () => { await rig?.close(); rig = undefined; });

describe("KvClient.dial", () => {
  it.each([
    [{ address: "kv.example.com:7600", insecureTransport: true }, /loopback/],
    [{ address: "10.0.0.1:7600", insecureTransport: true }, /loopback/],
    [{ address: "127.0.0.1:7600", insecureTransport: true, ca: "pem" }, /ca and insecureTransport/],
    [{ address: "kv.example.com" }, /host:port/],
    [{ address: "https://kv.example.com:7600" }, /host:port/],
    [{ address: "kv.example.com:7600", userKey: key }, /instanceAddress/],
    [{ address: "kv.example.com:7600", userKey: key, instanceAddress: "0x12" }, /instanceAddress/],
    [{ address: "kv.example.com:7600", userKey: key, instanceAddress, chainId: 0 }, /chainId/],
    [{ address: "kv.example.com:7600", userKey: key, instanceAddress, storagePayouts: "0x0000000000000000000000000000000000000000" }, /StoragePayouts/],
    [{ address: "kv.example.com:7600", userKey: key, instanceAddress: "0x0000000000000000000000000000000000000000" }, /instanceAddress/],
    [{ address: "kv.example.com:7600", ca: "/etc/kv/no-such-ca.pem" }, /^ca /],
    [{ address: "kv.example.com:7600", ca: "-----BEGIN CERTIFICATE-----\nbm90IGEgY2VydA==\n-----END CERTIFICATE-----\n" }, /^ca /],
  ])("refuses %j before any call", async (options, why) => {
    await expect(KvClient.dial(options)).rejects.toThrow(UsageError);
    await expect(KvClient.dial(options)).rejects.toThrow(why);
  });

  it("refuses a malformed key without quoting it", async () => {
    const bad = "0x" + "zz".repeat(32);
    const err = await KvClient.dial({ address: "kv.example.com:7600", userKey: bad, instanceAddress }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(UsageError);
    expect((err as Error).message).not.toContain("zz");
  });

  it("reads a key from a file, and signs under the testnet's domain unless told otherwise", async () => {
    const path = join(await mkdtemp(join(tmpdir(), "kv-")), "key");
    await writeFile(path, key + "\n", { mode: 0o600 });
    const c = await KvClient.dial({ address: "kv.example.com:7600", userKey: path, instanceAddress: instanceAddress.toLowerCase() });
    expect(c.signer?.domain).toEqual({ chainId: BigInt(TESTNET.chainId), verifyingContract: TESTNET.storagePayouts });
    expect(c.signer?.instance).toBe(instanceAddress);
    c.close();
  });

  it("connects nothing: an unreachable instance fails the first call, not dial", async () => {
    const c = await KvClient.dial({ address: "127.0.0.1:1", insecureTransport: true });
    const err = await c.status().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(StorageError);
    expect((err as StorageError).code).toBe(Code.Unavailable);
    c.close();
  });

  it("sends no x-0g entry without a key, as an open instance takes it", async () => {
    rig = await kvRig();
    expect((await rig.client.status()).operator).toBe(rig.operator.toLowerCase());
    expect([...rig.fake.seen[0]!.header.keys()].filter((k) => k.startsWith("x-0g-"))).toEqual([]);
  });

  it("fails once closed", async () => {
    rig = await kvRig();
    rig.client.close();
    await expect(rig.client.status()).rejects.toThrow(/closed/);
  });
});

describe("the KV client's TLS", () => {
  it("verifies the instance against the roots it is given, as PEM text or the path of a PEM file", async () => {
    rig = await kvRig({ tls: true, level: "read" });
    expect((await rig.client.status()).operator).toBe(rig.operator.toLowerCase());
    const pem = rig.caPem!;
    const dir = await mkdtemp(join(tmpdir(), "kv-"));
    try {
      await writeFile(join(dir, "ca.pem"), pem);
      const c = await KvClient.dial({ address: rig.fake.endpoint, userKey: rig.userKey, instanceAddress: rig.operator, chainId: 16602, storagePayouts: KV_DOMAIN.verifyingContract, ca: join(dir, "ca.pem") });
      try {
        expect((await c.status()).operator).toBe(rig.operator.toLowerCase());
      } finally {
        c.close();
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  // A path, DER or base64 given as ca would otherwise fail every call as an
  // unverifiable certificate, with nothing pointing at ca.
  it("refuses a ca holding no certificate, naming ca and never quoting it", async () => {
    const dir = await mkdtemp(join(tmpdir(), "kv-"));
    await writeFile(join(dir, "ca.der"), Buffer.from("secret-looking-bytes"));
    try {
      for (const ca of [join(dir, "ca.der"), join(dir, "missing.pem"), "secret-looking-text"]) {
        const err = await KvClient.dial({ address: "kv.example.com:7600", ca }).catch((e: unknown) => e) as Error;
        expect(err).toBeInstanceOf(UsageError);
        expect(err.message).toMatch(/^ca /);
        expect(err.message).not.toContain("secret-looking");
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  it.each([false, true])("fails the first call without the instance's roots, NODE_TLS_REJECT_UNAUTHORIZED=0 %s, reaching no handler", async (env) => {
    rig = await kvRig({ tls: true, level: "read", client: { ca: undefined as never } });
    const c = await KvClient.dial({ address: rig.fake.endpoint, userKey: rig.userKey, instanceAddress: rig.operator });
    const before = process.env.NODE_TLS_REJECT_UNAUTHORIZED;
    if (env) process.env.NODE_TLS_REJECT_UNAUTHORIZED = "0";
    try {
      const err = await c.status().catch((e: unknown) => e);
      expect(err).toBeInstanceOf(StorageError);
      expect(rig.fake.seen).toEqual([]);
    } finally {
      if (before === undefined) delete process.env.NODE_TLS_REJECT_UNAUTHORIZED;
      else process.env.NODE_TLS_REJECT_UNAUTHORIZED = before;
      c.close();
    }
  });

  it("cannot reach a TLS instance over plaintext", async () => {
    rig = await kvRig({ tls: true });
    const c = await KvClient.dial({ address: rig.fake.endpoint, insecureTransport: true });
    await expect(c.status()).rejects.toThrow(StorageError);
    expect(rig.fake.seen).toEqual([]);
    c.close();
  });
});

// D14: plaintext never leaves the host, whatever a resolver says. localhost
// is dialled at 127.0.0.1, then [::1], without asking one.
describe("the KV client's plaintext to localhost", () => {
  const dns = createRequire(import.meta.url)("node:dns") as typeof import("node:dns");

  it.each(["127.0.0.1", "::1"])("reaches an instance on %s without asking a resolver", async (host) => {
    rig = await kvRig({ host });
    const port = rig.fake.endpoint.slice(rig.fake.endpoint.lastIndexOf(":") + 1);
    const asked = vi.spyOn(dns, "lookup").mockImplementation(((_h: string, _o: unknown, cb: (e: Error) => void) => {
      cb(Object.assign(new Error("the resolver would answer another host"), { code: "ENOTFOUND" }));
    }) as never);
    const c = await KvClient.dial({ address: `localhost:${port}`, insecureTransport: true });
    try {
      expect((await c.status()).operator).toBe(rig.operator.toLowerCase());
      expect(asked).not.toHaveBeenCalled();
    } finally {
      asked.mockRestore();
      c.close();
    }
  });
});
