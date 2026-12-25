import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import { StorageClient } from "../src/client.js";
import { RefusedError, StorageError, UsageError } from "../src/errors.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import { FakeCluster } from "./support/cluster.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer } from "./support/relayer.js";
import { unhex } from "./support/vectors.js";

// GR-29: grantUpload, revokeUpload and listUploadGrants, relayed and direct,
// asking and answering as the Go client does.

const key = unhex("55".repeat(32));
const w = "0193a8f0-6c1e-7a00-8000-00000000000b";
const w2 = "0193a8f0-6c1e-7a00-8000-00000000000c";
const zgkv = new TextEncoder().encode("zg-kv");

describe("upload grants", () => {
  let fake: FakeRelayer;
  afterEach(async () => { await fake?.close(); });

  // relayed is a client whose grant calls go through a fake relayer.
  async function relayed(c = new FakeCluster([[1]])) {
    fake = new FakeRelayer();
    const relayer = new RelayerClient(relayerURL(await fake.start()), fake.domain, key, fast);
    return StorageClient.fromParts({ env: c.env(fast), key, relayer, close: () => relayer.close() });
  }

  it("grants, revokes and lists upload grants over the relayer", async () => {
    const sdk = await relayed();
    const g = await sdk.grantUpload(w, { label: "zg-kv", dailyByteCap: 1_048_576n });
    expect(g).toEqual({ grantee: w, label: zgkv, dailyByteCap: 1_048_576n, createdAt: new Date(1_790_000_000_000), usedToday: 0n });
    await sdk.grantUpload(w2);
    // The fake recovers each signer from the statement over the request's
    // grantee, label and cap: the key's address means all three were signed.
    expect(fake.grantAsks).toEqual([
      { user: addressOf(key), method: "PUT", grantee: w, query: "label=7a672d6b76", body: '{"dailyByteCap":"1048576"}' },
      { user: addressOf(key), method: "PUT", grantee: w2, query: "", body: '{"dailyByteCap":"0"}' },
    ]);
    fake.grants[0]!.usedToday = 5n;
    expect(await sdk.listUploadGrants()).toEqual([
      { grantee: w, label: zgkv, dailyByteCap: 1_048_576n, createdAt: new Date(1_790_000_000_000), usedToday: 5n },
      { grantee: w2, label: new Uint8Array(), dailyByteCap: 0n, createdAt: new Date(1_790_000_001_000), usedToday: 0n },
    ]);
    expect(await sdk.revokeUpload(w, { label: zgkv })).toBe(true);
    expect(await sdk.revokeUpload(w, { label: zgkv })).toBe(false);
    expect((await sdk.listUploadGrants()).map((x) => x.grantee)).toEqual([w2]);
    expect(fake.calls).toEqual(["grant", "grant", "list grants", "revoke", "revoke", "list grants"]);
    await sdk.close();
  });

  it("grants, revokes and lists upload grants direct", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = StorageClient.fromParts({ env: c.env(fast), key, close: async () => {} });
    const g = await sdk.grantUpload(w, { label: zgkv, dailyByteCap: 1_048_576n });
    expect(g).toEqual({ grantee: w, label: zgkv, dailyByteCap: 1_048_576n, createdAt: new Date(1_700_000_000_000), usedToday: 0n });
    await sdk.grantUpload(w2);
    c.grants[0]!.usedToday = 5n;
    expect(await sdk.listUploadGrants()).toEqual([
      { grantee: w, label: zgkv, dailyByteCap: 1_048_576n, createdAt: new Date(1_700_000_000_000), usedToday: 5n },
      { grantee: w2, label: new Uint8Array(), dailyByteCap: 0n, createdAt: new Date(1_700_000_001_000), usedToday: 0n },
    ]);
    expect(await sdk.revokeUpload(w, { label: "zg-kv" })).toBe(true);
    expect(await sdk.revokeUpload(w, { label: "zg-kv" })).toBe(false);
    expect((await sdk.listUploadGrants()).map((x) => x.grantee)).toEqual([w2]);
    const user = addressOf(key);
    expect(c.grantCalls).toEqual([
      { call: "GrantUpload", user, grantee: w, label: zgkv, dailyByteCap: 1_048_576n },
      { call: "GrantUpload", user, grantee: w2, label: new Uint8Array(), dailyByteCap: 0n },
      { call: "ListUploadGrants", user, grantee: "", label: new Uint8Array() },
      { call: "RevokeUpload", user, grantee: w, label: zgkv },
      { call: "RevokeUpload", user, grantee: w, label: zgkv },
      { call: "ListUploadGrants", user, grantee: "", label: new Uint8Array() },
    ]);
  });

  it("listUploadGrants walks every page", async () => {
    const grantees = [w, w2, "0193a8f0-6c1e-7a00-8000-00000000000d"];
    const listed = grantees.flatMap((g) => [[g, ""], [g, "zg-kv"]]);
    const c = new FakeCluster([[1]]);
    c.grantsPageSize = 2;
    const direct = StorageClient.fromParts({ env: c.env(fast), key, close: async () => {} });
    for (const g of grantees) for (const label of ["", "zg-kv"]) await direct.grantUpload(g, { label });
    const mine = await direct.listUploadGrants();
    expect(mine.map((x) => [x.grantee, new TextDecoder().decode(x.label)])).toEqual(listed);
    expect(c.grantCalls.filter((x) => x.call === "ListUploadGrants").map((x) => [x.grantee, new TextDecoder().decode(x.label)])).toEqual([["", ""], [w, "zg-kv"], [w2, "zg-kv"]]);

    const sdk = await relayed();
    fake.grantsPageSize = 2;
    for (const g of grantees) for (const label of ["", "zg-kv"]) await sdk.grantUpload(g, { label });
    const all = await sdk.listUploadGrants();
    expect(all.map((x) => [x.grantee, new TextDecoder().decode(x.label)])).toEqual(listed);
    expect(fake.listGrantAsks).toEqual(["", `afterGrantee=${w}&afterLabel=7a672d6b76`, `afterGrantee=${w2}&afterLabel=7a672d6b76`]);
    // A page that says more follow and names none is the relayer's fault.
    fake.onGrantsPage = (a) => { a.grants = []; a.more = true; };
    await expect(sdk.listUploadGrants()).rejects.toThrow(StorageError);
    await sdk.close();
  });

  // UPLOAD_GRANT_CAP lifts at its resetsAt, the next UTC midnight, past any
  // wait: the upload throws it at once, as the Go relayclient does, rather
  // than send the begin again for controlPlaneWaitMs.
  it("throws a begin past its grant's daily cap at once, sent once", async () => {
    const sdk = await relayed();
    fake.beginRefusal = { status: 429, code: "ResourceExhausted", reason: "UPLOAD_GRANT_CAP", retry: false, resetsAt: 1_766_102_400 };
    const err = await sdk.upload(new Uint8Array(10), { owner: w, label: "zg-kv" }).catch((e) => e);
    expect(err).toBeInstanceOf(RefusedError);
    expect(err).toMatchObject({ reason: "UPLOAD_GRANT_CAP", retry: false, resetsAt: new Date(1_766_102_400_000) });
    expect(fake.calls).toEqual(["begin"]);
    await sdk.close();
  });

  it("refuses bad arguments and a client without userKey, before sending anything", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = await relayed(c);
    await expect(sdk.grantUpload(w, { label: "k".repeat(33) })).rejects.toThrow(UsageError);
    await expect(sdk.revokeUpload(w, { label: new Uint8Array(33) })).rejects.toThrow(UsageError);
    await expect(sdk.grantUpload(w, { dailyByteCap: -1n })).rejects.toThrow(UsageError);
    await expect(sdk.grantUpload(w, { dailyByteCap: 1n << 64n })).rejects.toThrow(UsageError);
    const anon = StorageClient.fromParts({ env: c.env(fast), key: undefined, close: async () => {} });
    await expect(anon.grantUpload(w)).rejects.toThrow(new UsageError("grantUpload needs userKey"));
    await expect(anon.revokeUpload(w)).rejects.toThrow(UsageError);
    await expect(anon.listUploadGrants()).rejects.toThrow(UsageError);
    expect([c.calls, fake.calls]).toEqual([[], []]);
    await sdk.close();
  });
});
