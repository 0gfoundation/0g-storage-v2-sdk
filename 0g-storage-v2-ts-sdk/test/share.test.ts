import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import { DEFAULT_SHARE_EXPIRES_IN_SECS, StorageClient } from "../src/client.js";
import { UsageError } from "../src/errors.js";
import { MAX_GRANT_LIFE_SECS, decodeGrant, digest } from "../src/relayauth.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import { FakeCluster } from "./support/cluster.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer } from "./support/relayer.js";
import { recoverSigner } from "./support/sigs.js";
import { unhex } from "./support/vectors.js";

const k = unhex("55".repeat(32));
const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);

const closers: (() => Promise<void>)[] = [];
afterEach(async () => {
  for (const c of closers.splice(0).reverse()) await c();
});

// relayed is a fake relayer, a client over it signing with k, its clock
// now, built with shareExpiresInSecs, and one upload through it.
async function relayed(opts: { now?: () => number; shareExpiresInSecs?: number } = {}) {
  const fake = new FakeRelayer();
  const relayer = new RelayerClient(relayerURL(await fake.start()), fake.domain, k, fast, opts.now);
  closers.push(() => fake.close(), () => relayer.close());
  const sdk = StorageClient.fromParts({
    env: new FakeCluster([[1]]).env(fast), key: k, relayer, close: async () => {},
    ...(opts.shareExpiresInSecs !== undefined && { shareExpiresInSecs: opts.shareExpiresInSecs }),
  });
  const u = await sdk.upload(bytes(10));
  return { fake, sdk, u };
}

describe("share and shareObject", () => {
  it("sign a day's Read grant by default, a week's at most, with its link", async () => {
    const { fake, sdk, u } = await relayed();
    const s = await sdk.share(u.dataHash);
    expect(s.grant).toHaveLength(152);
    const g = decodeGrant(s.grant);
    expect(g).toMatchObject({ object: false, hash: unhex(u.dataHash) });
    expect(g.expiresAt - g.signedAt).toBe(BigInt(DEFAULT_SHARE_EXPIRES_IN_SECS));
    expect(Math.abs(Number(g.signedAt) * 1000 - Date.now())).toBeLessThan(5_000);
    expect(s.expiresAt).toEqual(new Date(Number(g.expiresAt) * 1000));
    expect(s.url).toBe(`${fake.url}/v1/files/${u.dataHash}?grant=${s.grant}`);
    const statement = { kind: "Read" as const, dataHash: g.hash, signedAt: g.signedAt, expiresAt: g.expiresAt };
    expect(recoverSigner(digest(fake.domain, statement), g.signature)).toBe(addressOf(k));

    const week = decodeGrant((await sdk.share(u.dataHash, { expiresInSecs: Number(MAX_GRANT_LIFE_SECS) })).grant);
    expect(week.expiresAt - week.signedAt).toBe(MAX_GRANT_LIFE_SECS);
    const asked = fake.calls.length;
    for (const bad of [604_801, 0, -1, 1.5, Number.NaN]) await expect(sdk.share(u.dataHash, { expiresInSecs: bad })).rejects.toThrow(UsageError);
    expect(fake.calls.length).toBe(asked);
  });

  it("signs a ReadObject grant for an object", async () => {
    const { fake, sdk, u } = await relayed();
    const s = await sdk.shareObject(u.dataHash, { expiresInSecs: 60 });
    const g = decodeGrant(s.grant);
    expect(g).toMatchObject({ object: true, hash: unhex(u.dataHash) });
    expect(g.expiresAt - g.signedAt).toBe(60n);
    const statement = { kind: "ReadObject" as const, objectId: g.hash, signedAt: g.signedAt, expiresAt: g.expiresAt };
    expect(recoverSigner(digest(fake.domain, statement), g.signature)).toBe(addressOf(k));
  });

  it("signs after the file's last cutoff, so a share right after endLinks opens the file", async () => {
    const base = Date.now();
    let offset = 0;
    const { sdk, u } = await relayed({ now: () => base + offset });
    const c = BigInt(Math.floor((await sdk.endLinks(u.dataHash)).grantsCutoff.getTime() / 1000));
    const t = BigInt(Math.floor(base / 1000));
    expect(c).toBe(t);
    const signedAt = async (hash: string, ms: number) => {
      offset = ms;
      return decodeGrant((await sdk.share(hash)).grant).signedAt;
    };
    expect([await signedAt(u.dataHash, -5_000), await signedAt(u.dataHash, 0), await signedAt(u.dataHash, 10_000)]).toEqual([c + 1n, c + 1n, t + 10n]);
    expect(await signedAt("cd".repeat(32), -5_000)).toBe(t - 5n);
  });

  it("follows the client's shareExpiresInSecs", async () => {
    const { sdk, u } = await relayed({ shareExpiresInSecs: 3600 });
    const g = decodeGrant((await sdk.share(u.dataHash)).grant);
    expect(g.expiresAt - g.signedAt).toBe(3600n);
    for (const shareExpiresInSecs of [0, 604_801, 1.5]) await expect(StorageClient.connect({ shareExpiresInSecs })).rejects.toThrow(UsageError);
  });

  it("need a key and a relayer", async () => {
    const { fake, u } = await relayed();
    const direct = StorageClient.fromParts({ env: new FakeCluster([[1]]).env(fast), key: k, close: async () => {} });
    await expect(direct.share(u.dataHash)).rejects.toThrow(/relayer/);
    const keyless = new RelayerClient(relayerURL(fake.url), fake.domain, undefined, fast);
    closers.push(() => keyless.close());
    const anonymous = StorageClient.fromParts({ env: new FakeCluster([[1]]).env(fast), key: undefined, relayer: keyless, close: async () => {} });
    await expect(anonymous.shareObject(u.dataHash)).rejects.toThrow(/userKey/);
  });

  it("refuses a relayer of another signing domain before signing", async () => {
    const fake = new FakeRelayer();
    const relayer = new RelayerClient(relayerURL(await fake.start()), { chainId: 1n, verifyingContract: fake.domain.verifyingContract }, k, fast);
    closers.push(() => fake.close(), () => relayer.close());
    const sdk = StorageClient.fromParts({ env: new FakeCluster([[1]]).env(fast), key: k, relayer, close: async () => {} });
    await expect(sdk.share("ab".repeat(32))).rejects.toThrow(/signing domain/);
  });
});
