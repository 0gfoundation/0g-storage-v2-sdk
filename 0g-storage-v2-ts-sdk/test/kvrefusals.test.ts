import { create, toBinary } from "@bufbuild/protobuf";
import { Code } from "@connectrpc/connect";
import { afterEach, describe, expect, it } from "vitest";
import { StorageError } from "../src/errors.js";
import { CommitPartSchema, Instance, type CommitPart } from "../src/gen/kvinstance/v1/instance_pb.js";
import { KvClient } from "../src/kv/client.js";
import { KvDomainMismatchError, KvInstanceMismatchError, KvLevelError } from "../src/kv/errors.js";
import { METHOD_LEVEL } from "./support/kvgate.js";
import { KV_DOMAIN, kvRig, type Rig } from "./support/kvrig.js";

let rig: Rig;
afterEach(async () => { await rig.close(); });

describe("a guarded instance", () => {
  // The fake hashes the message it decoded, encoded again: this checks that
  // each call is signed over the message it sends. That the bytes on the
  // wire are the bytes hashed (§13 test 23) is the e2e's, against the Rust
  // instance's body check (e2e/kv.test.ts).
  it("admits each of the 17 methods signed over the message the client sends", async () => {
    rig = await kvRig({ level: "own" });
    const c = rig.client;
    await c.status();
    const s = (await c.createStream("s")).stream;
    await c.getStream(s);
    await c.get(s, "k");
    await c.grantWriter(s, "p");
    await c.revokeWriter(s, "p");
    await c.grantAdmin(s, "p");
    await c.revokeAdmin(s, "p");
    await c.renounceAdmin(s);
    await c.setWriterCap(s, "p", 1n);
    await c.offerOwnership(s, "a");
    await c.withdrawOffer(s);
    await c.acceptOwnership(s);
    await c.runTxn(async (t) => { await t.get(s, "k"); t.put(s, "k", "v"); });
    for await (const e of c.scan(s)) expect(e.key.length).toBe(1);
    await c.dropStream(s);
    expect(new Set(rig.fake.methods())).toEqual(new Set(Object.keys(METHOD_LEVEL)));
    for (const seen of rig.fake.seen) expect(seen.admitted?.signer).toBe(rig.user);
  });

  it("refuses a client without a key", async () => {
    rig = await kvRig({ level: "own" });
    const c = await KvClient.dial({ address: rig.fake.endpoint, insecureTransport: true });
    await expect(c.status()).rejects.toMatchObject({ code: Code.Unauthenticated, message: "kv Status: unauthenticated" });
    c.close();
  });
});

describe("a misconfigured client", () => {
  it("fails on a statement for another instance, naming the right one, without sending it again", async () => {
    rig = await kvRig({ level: "own" });
    const wrong = "0x00000000000000000000000000000000000000a1";
    const c = await KvClient.dial({ address: rig.fake.endpoint, insecureTransport: true, userKey: rig.userKey, instanceAddress: wrong, chainId: 16602, storagePayouts: KV_DOMAIN.verifyingContract });
    const err = await c.status().catch((e: unknown) => e) as KvInstanceMismatchError;
    expect(err).toBeInstanceOf(KvInstanceMismatchError);
    expect(err.answered).toBe(rig.operator.toLowerCase());
    expect(err.message).toContain(rig.operator.toLowerCase());
    expect(rig.fake.methods()).toEqual(["Status"]);
    c.close();
  });

  it("fails signing under another chain, naming both domains", async () => {
    rig = await kvRig({ level: "own" });
    const c = await KvClient.dial({ address: rig.fake.endpoint, insecureTransport: true, userKey: rig.userKey, instanceAddress: rig.operator, chainId: 1, storagePayouts: KV_DOMAIN.verifyingContract });
    const err = await c.status().catch((e: unknown) => e) as KvDomainMismatchError;
    expect(err).toBeInstanceOf(KvDomainMismatchError);
    expect([err.domain, err.answered]).toEqual([`1:${KV_DOMAIN.verifyingContract}`, `16602:${KV_DOMAIN.verifyingContract}`]);
    c.close();
  });
});

describe("a key's level", () => {
  it("bounds its methods: a narrower key is refused a wider one, which never runs", async () => {
    rig = await kvRig({ level: "write" });
    const s = rig.fake.store.create("s").stream;
    const err = await rig.client.dropStream(s).catch((e: unknown) => e) as KvLevelError;
    expect(err).toBeInstanceOf(KvLevelError);
    expect([err.level, err.needs]).toEqual(["write", "own"]);
    expect(rig.fake.store.stream(s).info.dropMark).toBe(0n);
    rig.keys.set(rig.user.toLowerCase(), "none");
    await expect(rig.client.status()).rejects.toMatchObject({ level: "none", needs: "read" });
    rig.keys.delete(rig.user.toLowerCase());
    const unknown = await rig.client.status().catch((e: unknown) => e) as StorageError;
    expect(unknown.constructor).toBe(StorageError);
    expect(unknown.code).toBe(Code.Unauthenticated);
  });

  it("at read commits a read-only transaction, and is refused a Commit that writes or resolves", async () => {
    rig = await kvRig({ level: "read" });
    const s = rig.fake.store.create("s").stream;
    rig.fake.store.put(s, "k", "v");
    expect(await rig.client.runTxn(async (t) => { await t.get(s, "k"); })).toBe(1n);
    const t = await rig.client.begin();
    t.put(s, "j", "w");
    const err = await t.commit().catch((e: unknown) => e) as KvLevelError;
    expect(err).toBeInstanceOf(KvLevelError);
    expect([err.level, err.needs]).toEqual(["read", "write"]);
    expect((await rig.client.get(s, "j")).found).toBe(false);
    rig.keys.set(rig.user.toLowerCase(), "write");
    rig.fake.script.push({ unknown: true });
    const u = await rig.client.begin();
    u.put(s, "j", "w");
    const unknown = await u.commit().catch((e: unknown) => e) as { resolve(): Promise<bigint> };
    rig.keys.set(rig.user.toLowerCase(), "read");
    await expect(unknown.resolve()).rejects.toBeInstanceOf(KvLevelError);
  });
});

// A guarded instance refuses a Commit header without a 16-byte salt, which
// makes the salted header of §4.2 every caller's; an open one ignores it.
describe("a Commit header's salt", () => {
  const send = async (r: Rig, salt: Uint8Array) => {
    const first = create(CommitPartSchema, { part: { case: "header", value: { snapshot: 0n, salt } } });
    const end = create(CommitPartSchema, { part: { case: "end", value: {} } });
    async function* parts(): AsyncIterable<CommitPart> { yield first; yield end; }
    const signed = r.client.sign(`/${Instance.typeName}/Commit`, toBinary(CommitPartSchema, first));
    const res = await r.client.transport.stream(Instance.method.commit, undefined, undefined, signed?.headers, parts());
    for await (const ev of res.message) return ev.event.case;
    return undefined;
  };

  it("is refused INVALID_ARGUMENT by a guarded instance unless it is 16 bytes", async () => {
    rig = await kvRig({ level: "write" });
    for (const n of [0, 15, 17]) await expect(send(rig, new Uint8Array(n))).rejects.toMatchObject({ code: Code.InvalidArgument, rawMessage: expect.stringContaining("salt") });
    expect(rig.fake.headers).toEqual([]);
    expect(await send(rig, new Uint8Array(16))).toBe("reply");
  });

  it("is ignored by an open instance", async () => {
    rig = await kvRig();
    expect(await send(rig, new Uint8Array())).toBe("reply");
  });
});
