import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import { StorageClient } from "../src/client.js";
import { Code, RefusedError, UsageError } from "../src/errors.js";
import { parsePayer } from "../src/relayauth.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import { FakeCluster } from "./support/cluster.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer, accountId } from "./support/relayer.js";
import { hex, unhex } from "./support/vectors.js";

const ownerKey = unhex("55".repeat(32));
const payerKey = unhex("66".repeat(32));
const owner = accountId(addressOf(ownerKey));
const payer = accountId(addressOf(payerKey));
const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);

const closers: (() => Promise<void>)[] = [];
afterEach(async () => {
  for (const c of closers.splice(0).reverse()) await c();
});

// through is a client over fake signing with key.
function through(fake: FakeRelayer, key: Uint8Array | undefined): StorageClient {
  const relayer = new RelayerClient(relayerURL(fake.url), fake.domain, key, fast);
  closers.push(() => relayer.close());
  return StorageClient.fromParts({ env: new FakeCluster([[1]]).env(fast), key, relayer, close: async () => {} });
}

// stored is a fake relayer holding a file u of the account owner; publisher
// is that account's client, and other one of the account payer.
async function stored() {
  const fake = new FakeRelayer();
  await fake.start();
  closers.push(() => fake.close());
  const publisher = through(fake, ownerKey);
  return { fake, publisher, other: through(fake, payerKey), u: await publisher.upload(bytes(10)) };
}

const payerRefused = { code: Code.PermissionDenied, reason: "PAYER_SIGNATURE_INVALID", retry: false };

// paid-by-design.md §4: another account agrees to pay for a file, its owner
// publishes with the agreement, and the paying account may stop.
describe("another account pays", () => {
  it("by its agreement, with which the owner publishes, answering the link that account pays for", async () => {
    const { fake, publisher, other, u } = await stored();
    const agreement = await other.payForDownloads({ owner, dataHash: u.dataHash });
    expect(parsePayer(agreement).account).toBe(payer);
    expect(fake.visibilityAsks).toEqual([]); // agreeing changes nothing
    expect(await publisher.setPublic(u.dataHash, true, { paidBy: agreement })).toEqual({
      fileId: u.fileId, public: true, object: false, accountId: owner, paidBy: payer, url: `${fake.url}/v1/files/${u.dataHash}?owner=${owner}`,
    });
    expect((await publisher.listFiles()).files[0]).toMatchObject({ public: true, paidBy: payer });
  });

  it("only for what it agreed to: its file or that object, by its own signature, each signed after the last", async () => {
    const { publisher, other, u } = await stored();
    const agreement = await other.payForDownloads({ owner, dataHash: unhex(u.dataHash) });
    await expect(publisher.publishObject(u.dataHash, { paidBy: agreement })).rejects.toMatchObject(payerRefused);
    const second = await publisher.upload(bytes(10, 2));
    await expect(publisher.setPublic(second.dataHash, true, { paidBy: agreement })).rejects.toMatchObject(payerRefused);
    const forged = agreement.replace(/.{4}$/, (end) => (end === "0000" ? "1100" : "0000"));
    await expect(publisher.setPublic(u.dataHash, true, { paidBy: forged })).rejects.toThrow(RefusedError);
    expect((await publisher.listFiles()).files.map((f) => f.public)).toEqual([false, false]);

    const forObject = await other.payForDownloads({ owner, dataHash: u.dataHash, object: true });
    expect(parsePayer(forObject).signedAt).toBeGreaterThan(parsePayer(agreement).signedAt);
    expect(await publisher.publishObject(u.dataHash, { paidBy: forObject })).toMatchObject({ public: true, object: true, paidBy: payer });
  });

  // Its own clock may be minutes off with no refusal saying so: signed early
  // it is refused as before the upload, signed late it outlasts a stop.
  it.each([-300_000, 300_000])("signed at the relayer's clock, %i ms from its own", async (skewMs) => {
    const { fake, other, u } = await stored();
    fake.skewMs = skewMs;
    const file = { owner, dataHash: u.dataHash };
    const first = parsePayer(await other.payForDownloads(file)).signedAt;
    const off = Math.floor((Date.now() + skewMs) / 1000) - Number(first);
    expect(off).toBeGreaterThanOrEqual(0);
    expect(off).toBeLessThanOrEqual(2);
    expect(parsePayer(await other.payForDownloads({ ...file, object: true })).signedAt).toBeGreaterThan(first);
  });

  it("until it stops, after which each reader pays and the agreement is spent", async () => {
    const { fake, publisher, other, u } = await stored();
    const file = { owner, dataHash: u.dataHash };
    expect(await other.stopPaying(file)).toBe(false); // not paying yet
    const agreement = await other.payForDownloads(file);
    await publisher.setPublic(u.dataHash, true, { paidBy: agreement });
    expect(await publisher.stopPaying(file)).toBe(false); // only the payer stops
    expect(await other.stopPaying(file)).toBe(true);
    expect((await publisher.listFiles()).files[0]).toMatchObject({ public: true, paidBy: "" });
    expect(await other.stopPaying(file)).toBe(false);
    await expect(publisher.setPublic(u.dataHash, true, { paidBy: agreement })).rejects.toMatchObject(payerRefused);
    expect(fake.visibilityAsks.filter((a) => a.kind === "StopPaying").map((a) => a.dataHash)).toEqual(Array(4).fill(u.dataHash));
  });

  it("and its stop, signed no later than its last statement on the file, is signed once more past it", async () => {
    const { fake, other, u } = await stored();
    const ahead = Math.floor(Date.now() / 1000) + 100;
    fake.visibility.set(u.fileId, { public: true, object: false, paidBy: payer, payerSignedAt: ahead, changedAt: 1, grantsCutoff: 0 });
    expect(await other.stopPaying({ owner, dataHash: u.dataHash })).toBe(true);
    const at = fake.visibilityAsks.map((a) => a.signedAt);
    expect(at).toHaveLength(2);
    expect(at[1]).toBe(BigInt(ahead) + 1n);
  });

  it("direct: the publish carries the agreement to the layout, and the stop names the owner", async () => {
    const { other, u } = await stored();
    const agreement = await other.payForDownloads({ owner, dataHash: u.dataHash });
    const c = new FakeCluster([[1]]);
    const direct = StorageClient.fromParts({ env: c.env(fast), key: ownerKey, close: async () => {} });
    await direct.upload(bytes(10));
    expect(await direct.setPublic(u.dataHash, true, { paidBy: agreement })).toMatchObject({ public: true, paidBy: payer });
    const { signedAt, signature } = parsePayer(agreement);
    expect(c.visibilityCalls).toEqual([{
      user: addressOf(ownerKey), dataHash: u.dataHash, public: true, object: false, paidBy: payer, payerSignedAt: signedAt, payerSignature: hex(signature),
    }]);
    for (const stopped of [true, false]) {
      c.stopped = stopped;
      expect(await direct.stopPaying({ owner, dataHash: u.dataHash })).toBe(stopped);
    }
    expect(c.stopCalls).toEqual(Array(2).fill({ user: addressOf(ownerKey), owner, dataHash: u.dataHash }));
  });

  it("and needs the owner's account id, a data hash, a key and, to agree, a relayer: anything less sends nothing", async () => {
    const { fake, other, u } = await stored();
    const asked = fake.calls.length;
    const refusesAll = async (sdk: StorageClient, file: { owner: string; dataHash: string }, why: RegExp) => {
      for (const call of [sdk.payForDownloads(file), sdk.stopPaying(file)]) {
        const e = await call.then(() => undefined, (x: unknown) => x);
        expect(e).toBeInstanceOf(UsageError);
        expect((e as Error).message).toMatch(why);
      }
    };
    for (const bad of ["", "owner", "0193A8F0-6C1E-7A00-8000-00000000000A", `${owner} `]) {
      await refusesAll(other, { owner: bad, dataHash: u.dataHash }, /owner is the id of the account that holds the file/);
    }
    await refusesAll(other, { owner, dataHash: "ab" }, /is not a data hash/);
    await refusesAll(through(fake, undefined), { owner, dataHash: u.dataHash }, /userKey/);
    const c = new FakeCluster([[1]]);
    const direct = StorageClient.fromParts({ env: c.env(fast), key: payerKey, close: async () => {} });
    await expect(direct.payForDownloads({ owner, dataHash: u.dataHash })).rejects.toThrow(/set relayer/);
    expect([fake.calls.length, c.calls]).toEqual([asked, []]);
  });
});
