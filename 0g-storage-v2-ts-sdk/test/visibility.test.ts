import { afterEach, describe, expect, it, vi } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import { StorageClient } from "../src/client.js";
import { NoSuchFileError, UsageError } from "../src/errors.js";
import { OWNER_PAYS, READERS_PAY } from "../src/relayauth.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import type { Tuning } from "../src/tuning.js";
import { FakeCluster } from "./support/cluster.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer, accountId } from "./support/relayer.js";
import { hex, unhex } from "./support/vectors.js";

const k = unhex("55".repeat(32));
const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);

const closers: (() => Promise<void>)[] = [];
afterEach(async () => {
  for (const c of closers.splice(0).reverse()) await c();
});

// relayed is a fake relayer and a client over it signing with k, its
// RelayerClient's clock now, with one upload of data through it; upload
// uploads more. Uploads go through a client of their own, on the local
// clock, so that none corrects the clock under test.
async function relayed(data = bytes(10), opts: { tuning?: Tuning; now?: () => number } = {}) {
  const fake = new FakeRelayer();
  const url = relayerURL(await fake.start());
  const relayer = new RelayerClient(url, fake.domain, k, opts.tuning ?? fast, opts.now);
  const uploader = new RelayerClient(url, fake.domain, k, fast);
  closers.push(() => fake.close(), () => relayer.close(), () => uploader.close());
  const env = new FakeCluster([[1]]).env(fast);
  const sdk = StorageClient.fromParts({ env, key: k, relayer, close: async () => {} });
  const upload = (d: Uint8Array) => StorageClient.fromParts({ env, key: k, relayer: uploader, close: async () => {} }).upload(d);
  const u = await upload(data);
  return { fake, relayer, sdk, upload, u, h: unhex(u.dataHash) };
}

describe("the relayer client's visibility changes", () => {
  it("publishes, publishes as an object and unpublishes a file, answering its visibility and who pays", async () => {
    const { fake, relayer, u, h } = await relayed();
    const who = accountId(addressOf(k));
    expect(await relayer.publish(h, false, READERS_PAY)).toEqual({ fileId: u.fileId, public: true, object: false, accountId: who, paidBy: "" });
    expect(await relayer.publish(h, true, OWNER_PAYS)).toEqual({ fileId: u.fileId, public: true, object: true, accountId: who, paidBy: who });
    expect(await relayer.unpublish(h)).toEqual({ fileId: u.fileId, public: false, object: false, accountId: who, paidBy: "" });
    expect(fake.visibilityAsks.map((a) => [a.kind, a.paidBy])).toEqual([["Publish", ""], ["PublishObject", "owner"], ["Unpublish", undefined]]);
  });

  it("signs each file's statements strictly increasing, each file on its own clock", async () => {
    const base = Date.now();
    const { fake, relayer, upload, h } = await relayed(bytes(10), { now: () => base });
    const h2 = unhex((await upload(bytes(10, 2))).dataHash);
    await relayer.publish(h, false, READERS_PAY);
    await relayer.unpublish(h);
    await relayer.publish(h2, false, READERS_PAY);
    const t = BigInt(Math.floor(base / 1000));
    expect(fake.visibilityAsks.map((a) => a.signedAt)).toEqual([t, t + 1n, t]);
  });

  it("re-signs a statement from a clock ahead at the corrected clock, which the file's next statement keeps", async () => {
    const { fake, relayer, h } = await relayed(bytes(10), { now: () => Date.now() + 20 * 60_000 });
    await relayer.publish(h, false, READERS_PAY);
    expect(fake.calls.filter((c) => c === "publish" || c === "unpublish")).toHaveLength(2);
    await relayer.unpublish(h);
    expect(fake.calls.filter((c) => c === "publish" || c === "unpublish")).toHaveLength(3);
    const [first, second] = fake.visibilityAsks.map((a) => Number(a.signedAt));
    expect(Math.abs(first! * 1000 - Date.now())).toBeLessThan(5_000);
    expect(second).toBe(first! + 1);
  });

  it("never signs two statements on one file at the same signedAt, made at once", async () => {
    const base = Date.now();
    const { fake, relayer, h } = await relayed(bytes(10), { now: () => base });
    await Promise.all([relayer.publish(h, false, READERS_PAY), relayer.unpublish(h), relayer.publish(h, true, READERS_PAY)].map((p) => p.catch(() => undefined)));
    const at = fake.visibilityAsks.map((a) => a.signedAt);
    expect(new Set(at).size).toBe(at.length);
  });

  it("builds a link on the relayer's route, the hash in lower-case hex without 0x, its query escaped", async () => {
    const { fake, relayer, h } = await relayed();
    expect(relayer.link(h, { owner: "a&b#c" })).toBe(`${fake.url}/v1/files/${hex(h)}?owner=a%26b%23c`);
  });
});

describe("setPublic and publishObject", () => {
  it("publish through the relayer, the owner paying, and answer the owner's link, an unpublish none", async () => {
    const { fake, sdk, u } = await relayed();
    const who = accountId(addressOf(k));
    const link = `${fake.url}/v1/files/${u.dataHash}?owner=${who}`;
    const paid = { fileId: u.fileId, public: true, accountId: who, paidBy: who, url: link };
    expect(await sdk.setPublic(u.dataHash, true, { paidBy: "owner" })).toEqual({ ...paid, object: false });
    expect(await sdk.publishObject(u.dataHash, { paidBy: "owner" })).toEqual({ ...paid, object: true });
    expect(await sdk.setPublic(u.dataHash, false)).toEqual({ fileId: u.fileId, public: false, object: false, accountId: who, paidBy: "" });
    expect(fake.visibilityAsks.map((a) => [a.kind, a.paidBy])).toEqual([["Publish", "owner"], ["PublishObject", "owner"], ["Unpublish", undefined]]);
  });

  // A plain link to a file whose readers pay is refused, so there is none to
  // give (paid-by-design.md §5).
  it("leave each reader to pay unless told, answering no link", async () => {
    const { fake, sdk, u } = await relayed();
    const readers = { fileId: u.fileId, public: true, accountId: accountId(addressOf(k)), paidBy: "" };
    expect(await sdk.setPublic(u.dataHash, true)).toEqual({ ...readers, object: false });
    expect(await sdk.publishObject(u.dataHash, {})).toEqual({ ...readers, object: true });
    expect(fake.visibilityAsks.map((a) => a.paidBy)).toEqual(["", ""]);
    expect((await sdk.listFiles()).files[0]).toMatchObject({ public: true, object: true, paidBy: "" });
  });

  it("refuse a payer they cannot take, and one for a private file, sending nothing", async () => {
    const { fake, sdk, u } = await relayed();
    const asked = fake.calls.length;
    for (const paidBy of ["", "readers", accountId(addressOf(k))]) {
      await expect(sdk.setPublic(u.dataHash, true, { paidBy })).rejects.toThrow(/paidBy is ("owner", the file's account, or another account's agreement|empty: leave it out)/);
      await expect(sdk.publishObject(u.dataHash, { paidBy })).rejects.toThrow(UsageError);
    }
    await expect(sdk.setPublic(u.dataHash, false, { paidBy: "owner" })).rejects.toThrow(/paidBy goes with a public file/);
    expect(fake.calls.length).toBe(asked);
  });

  it("go direct to the layout without a relayer, answering no link", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = StorageClient.fromParts({ env: c.env(fast), key: k, close: async () => {} });
    const u = await sdk.upload(bytes(10));
    const who = addressOf(k);
    expect(await sdk.setPublic(u.dataHash, true)).toEqual({ fileId: u.fileId, public: true, object: false, accountId: who, paidBy: "" });
    expect(await sdk.publishObject(unhex(u.dataHash), { paidBy: "owner" })).toEqual({ fileId: u.fileId, public: true, object: true, accountId: who, paidBy: who });
    expect((await sdk.listFiles()).files[0]).toMatchObject({ public: true, object: true, paidBy: who });
    expect(await sdk.setPublic(u.dataHash, false)).toMatchObject({ public: false, object: false, paidBy: "" });
    expect(c.visibilityCalls).toEqual([
      { user: who, dataHash: u.dataHash, public: true, object: false, paidBy: "" },
      { user: who, dataHash: u.dataHash, public: true, object: true, paidBy: "owner" },
      { user: who, dataHash: u.dataHash, public: false, object: false, paidBy: "" },
    ]);
    await expect(sdk.setPublic("ab".repeat(32), true)).rejects.toThrow(NoSuchFileError);
  });

  it("answer no such file of the account's as a NoSuchFileError through the relayer", async () => {
    const { sdk } = await relayed();
    await expect(sdk.setPublic("ab".repeat(32), true)).rejects.toThrow(NoSuchFileError);
    await expect(sdk.publishObject("ab".repeat(32))).rejects.toThrow(NoSuchFileError);
  });

  it("need userKey, sending nothing without it", async () => {
    const { fake, u } = await relayed();
    const keyless = new RelayerClient(relayerURL(fake.url), fake.domain, undefined, fast);
    closers.push(() => keyless.close());
    const sdk = StorageClient.fromParts({ env: new FakeCluster([[1]]).env(fast), key: undefined, relayer: keyless, close: async () => {} });
    const asked = fake.calls.length;
    await expect(sdk.setPublic(u.dataHash, true)).rejects.toThrow(UsageError);
    await expect(sdk.publishObject(u.dataHash)).rejects.toThrow(UsageError);
    expect(fake.calls.length).toBe(asked);
  });
});

// intoASecond waits until the clock is 50 to 300 ms into a second, so that a
// test's few quick statements share their second.
async function intoASecond(): Promise<void> {
  while (Date.now() % 1000 < 50 || Date.now() % 1000 >= 300) await new Promise((r) => setTimeout(r, 10));
}

describe("a visibility statement refused as out of order", () => {
  const slow: Tuning = { ...fast, controlPlaneWaitMs: 5_000, controlPlaneBackoffMs: 200, controlPlaneMaxBackoffMs: 400 };
  const mismatch = { status: 401, code: "PermissionDenied", reason: "AUTHORIZATION_MISMATCH" };
  it.each([
    { name: "restarted ahead", changedAt: 1, ok: true, sent: (t: number, at: number[], n: number) => n === 2 && at.join() === [t, t + 2].join() },
    { name: "a later change", changedAt: 600, ok: true, sent: (t: number, at: number[], n: number) => n === 2 && at.join() === [t, t + 601].join() },
    { name: "the window's edge", changedAt: 900, ok: true, sent: (t: number, at: number[], n: number) => n >= 3 && n <= 8 && at.join() === [t, t + 901].join() },
    { name: "a device behind", changedAt: 0, behindMs: 30_000, ok: true, sent: (t: number, at: number[], n: number) => n === 2 && at.join() === [t - 30, t + 1].join() },
    { name: "changedAt every time", plan: (t: number) => ({ refuse: { ...mismatch, changedAt: t + 10 } }), ok: false, sent: (_t: number, _at: number[], n: number) => n === 2 },
    { name: "no changedAt, Date not ahead", plan: (_t: number, i: number) => (i === 0 ? { refuse: mismatch } : undefined), ok: false, sent: (_t: number, _at: number[], n: number) => n === 1 },
    { name: "no changedAt, Date ahead", skewMs: 5_000, plan: (_t: number, i: number) => (i === 0 ? { refuse: mismatch } : undefined), ok: true,
      sent: (t: number, at: number[], n: number) => n === 2 && at[1]! >= t + 4 && at[1]! <= t + 5 },
  ])("$name", async (row: { changedAt?: number; behindMs?: number; skewMs?: number; plan?: (t: number, i: number) => object | undefined; ok: boolean; sent: (t: number, at: number[], n: number) => boolean }) => {
    const { fake, relayer, u, h } = await relayed(bytes(10), { tuning: slow, now: () => Date.now() - (row.behindMs ?? 0) });
    await intoASecond();
    const t = Math.floor(Date.now() / 1000);
    if (row.changedAt !== undefined) fake.visibility.set(u.fileId, { public: false, object: false, paidBy: "", changedAt: t + row.changedAt, grantsCutoff: 0 });
    fake.skewMs = row.skewMs ?? 0;
    let i = 0;
    if (row.plan) fake.onVisibility = () => row.plan!(t, i++);
    const start = Date.now();
    const got = await relayer.publish(h, false, READERS_PAY).then(() => true, () => false);
    const sends = fake.calls.filter((c) => c === "publish").length;
    const at = fake.visibilityAsks.map((a) => Number(a.signedAt));
    expect({ ok: got, sent: row.sent(t, at, sends) }).toEqual({ ok: row.ok, sent: true });
    if (row.changedAt !== undefined && row.changedAt < 900) expect(Date.now() - start).toBeLessThan(150);
    if (row.changedAt === 900) expect(Date.now()).toBeGreaterThanOrEqual((t + 1) * 1000);
  });

  it("is an idempotent success when the change applied and only its reply was lost, re-sent with its signedAt", async () => {
    const { fake, sdk, u } = await relayed(bytes(10), { tuning: { ...fast, controlPlaneWaitMs: 5_000 } });
    await sdk.setPublic(u.dataHash, true);
    let lost = false;
    fake.onVisibility = (kind) => (kind === "Unpublish" && !lost
      ? ((lost = true), { applied: true, refuse: { status: 503, code: "Unavailable", reason: "", retry: true, retryAfter: 1 } })
      : undefined);
    expect(await sdk.setPublic(u.dataHash, false)).toMatchObject({ public: false });
    const unpublished = fake.visibilityAsks.filter((a) => a.kind === "Unpublish").map((a) => a.signedAt);
    expect(unpublished).toHaveLength(2);
    expect(unpublished[1]).toBe(unpublished[0]);
    expect(BigInt(fake.visibility.get(u.fileId)!.changedAt)).toBe(unpublished[0]);
  });
});

describe("endLinks", () => {
  it("ends a file's links through the relayer, the cutoff its statement's signedAt", async () => {
    const { fake, sdk, u } = await relayed();
    const e = await sdk.endLinks(u.dataHash);
    const [ask] = fake.visibilityAsks;
    expect(ask).toMatchObject({ kind: "EndReadGrants", dataHash: u.dataHash });
    expect(e).toEqual({ fileId: u.fileId, grantsCutoff: new Date(Number(ask!.signedAt) * 1000) });
    await expect(sdk.endLinks("ab".repeat(32))).rejects.toThrow(NoSuchFileError);
  });

  it("keeps its signedAt when the cutoff moved and only its reply was lost", async () => {
    const { fake, sdk, u } = await relayed(bytes(10), { tuning: { ...fast, controlPlaneWaitMs: 5_000 } });
    let lost = false;
    fake.onVisibility = () => (!lost ? ((lost = true), { applied: true, refuse: { status: 503, code: "Unavailable", reason: "", retry: true, retryAfter: 1 } }) : undefined);
    const e = await sdk.endLinks(u.dataHash);
    const at = fake.visibilityAsks.map((a) => a.signedAt);
    expect(at).toHaveLength(2);
    expect(at[1]).toBe(at[0]);
    expect(e.grantsCutoff).toEqual(new Date(Number(at[0]) * 1000));
  });

  it("warns when this clock is behind the deployment's, by the relayer's Date or the layout's cutoff", async () => {
    const warn = vi.spyOn(process, "emitWarning").mockImplementation(() => {});
    try {
      const { fake, sdk, u } = await relayed();
      for (const skewMs of [0, -5_000]) {
        fake.skewMs = skewMs;
        await sdk.endLinks(u.dataHash);
      }
      expect(warn).not.toHaveBeenCalled();
      fake.skewMs = 2_000;
      await sdk.endLinks(u.dataHash);
      expect(warn).toHaveBeenCalledTimes(1);
      expect(String(warn.mock.calls[0]![0])).toMatch(new RegExp(`^endLinks of ${u.dataHash}: this clock is behind the deployment's by [12]s: grants signed in that gap still open the file$`));

      warn.mockClear();
      const c = new FakeCluster([[1]]);
      const direct = StorageClient.fromParts({ env: c.env(fast), key: k, close: async () => {} });
      const d = await direct.upload(bytes(10));
      expect(await direct.endLinks(d.dataHash)).toMatchObject({ fileId: d.fileId });
      expect(warn).not.toHaveBeenCalled();
      const ahead = BigInt(Math.floor(Date.now() / 1000) + 5);
      c.files[0]!.grantsCutoff = ahead;
      expect((await direct.endLinks(d.dataHash)).grantsCutoff).toEqual(new Date(Number(ahead) * 1000));
      expect(warn).toHaveBeenCalledTimes(1);
      expect(String(warn.mock.calls[0]![0])).toMatch(/behind the deployment's by [456]s/);
    } finally {
      warn.mockRestore();
    }
  });

  it("needs userKey, sending nothing without it", async () => {
    const { fake, u } = await relayed();
    const keyless = new RelayerClient(relayerURL(fake.url), fake.domain, undefined, fast);
    closers.push(() => keyless.close());
    const sdk = StorageClient.fromParts({ env: new FakeCluster([[1]]).env(fast), key: undefined, relayer: keyless, close: async () => {} });
    const asked = fake.calls.length;
    await expect(sdk.endLinks(u.dataHash)).rejects.toThrow(UsageError);
    expect(fake.calls.length).toBe(asked);
  });
});

describe("a public upload", () => {
  it("publishes on the retried upload's dedup after its publish failed once", async () => {
    const { fake, sdk } = await relayed();
    let refused = false;
    fake.onVisibility = (kind) => (kind === "Publish" && !refused
      ? ((refused = true), { refuse: { status: 403, code: "PermissionDenied", reason: "ACCOUNT", accountReason: "limit_publish" } })
      : undefined);
    const data = bytes(10, 9);
    const who = accountId(addressOf(k));
    await expect(sdk.upload(data, { public: true, paidBy: "owner" })).rejects.toThrow(/limit_publish|ACCOUNT/);
    const again = await sdk.upload(data, { public: true, paidBy: "owner" });
    expect(again).toMatchObject({ dedup: true, public: true, paidBy: who, url: `${fake.url}/v1/files/${again.dataHash}?owner=${who}` });
    expect((await sdk.listFiles()).files.find((f) => f.dataHash === again.dataHash)).toMatchObject({ public: true, object: false, paidBy: who });
  });

  it("that is a dedup hit publishes once, direct or through the relayer", async () => {
    const c = new FakeCluster([[1]]);
    const direct = StorageClient.fromParts({ env: c.env(fast), key: k, close: async () => {} });
    await direct.upload(bytes(10));
    expect(await direct.upload(bytes(10), { public: true, paidBy: "owner" })).toMatchObject({ dedup: true, public: true, paidBy: addressOf(k) });
    expect(c.visibilityCalls).toEqual([{ user: addressOf(k), dataHash: expect.any(String), public: true, object: false, paidBy: "owner" }]);

    // Its readers pay when it names no payer, so it has no link.
    const { fake, sdk, u } = await relayed();
    const readers = await sdk.upload(bytes(10), { public: true });
    expect(readers).toMatchObject({ dataHash: u.dataHash, dedup: true, public: true, paidBy: "" });
    expect(readers).not.toHaveProperty("url");
    expect(fake.visibilityAsks.map((a) => [a.kind, a.paidBy])).toEqual([["Publish", ""]]);
  });

  it("of an object publishes its list once, the list already held", async () => {
    const { fake, sdk } = await relayed();
    const data = bytes(200, 3);
    const first = await sdk.uploadObject(data, { pieceSize: 64n });
    expect([first.public, first.paidBy]).toEqual([undefined, undefined]);
    const who = accountId(addressOf(k));
    const o = await sdk.uploadObject(data, { pieceSize: 64n, public: true, paidBy: "owner" });
    expect(o).toMatchObject({ objectId: first.objectId, public: true, paidBy: who, url: `${fake.url}/v1/files/${first.objectId}?owner=${who}` });
    expect(fake.visibilityAsks.map((a) => [a.kind, a.dataHash, a.paidBy])).toEqual([["PublishObject", first.objectId, "owner"]]);
  });
});
