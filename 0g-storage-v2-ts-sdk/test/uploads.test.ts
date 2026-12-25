import { create } from "@bufbuild/protobuf";
import { getAddress } from "ethers";
import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import { StorageClient } from "../src/client.js";
import { StorageError, UsageError } from "../src/errors.js";
import { FileStatus, ListUploadsResponseSchema, OwnerState } from "../src/gen/layout/v1/layout_pb.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import { FakeCluster } from "./support/cluster.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer } from "./support/relayer.js";
import { hex, unhex } from "./support/vectors.js";

// LU-18: listUploads, relayed and direct, asking and answering as the Go
// client does: one page from a position, positions as bigint, every field
// mapped.

const key = unhex("55".repeat(32));
const owner = "0193a8f0-6c1e-7a00-8000-00000000000a";
const uploader = "0x00000000000000000000000000000000000000b2";
const zgkv = new TextEncoder().encode("zg-kv");
const leafA = new Uint8Array(32).fill(0xa1);
const leafB = new Uint8Array(32).fill(0xb2);
const hashOf = (n: number) => { const h = new Uint8Array(32); h[31] = n; return h; };
const registry = "0102030405060708090a0b0c0d0e0f10";

// The page both paths answer: an unfinished upload, then an available one
// of two chunks, as the client names them.
const listing = {
  uploads: [
    { fileId: 11n, startPos: 10n, available: false, uploaderAccount: owner, uploaderKey: getAddress(uploader), size: 5n,
      dataHash: hex(hashOf(1)), chunkHashes: [leafA], submittedAt: new Date(1_793_354_400_000), positions: [] },
    { fileId: 13n, startPos: 12n, available: true, uploaderAccount: owner, uploaderKey: getAddress(uploader), size: 8n,
      dataHash: hex(hashOf(2)), chunkHashes: [leafA, leafB], submittedAt: new Date(1_793_354_401_000), positions: [12n, 1n << 60n] },
  ],
  completeThrough: 1n << 60n, state: "active", erasedThrough: 7n, registryId: registry,
};

// relayedListing is the page as the relayer's body spells it.
function relayedListing(): Record<string, unknown> {
  const row = (id: string, start: string, status: string, h: number, size: number, leaves: Uint8Array[], at: number, positions: string[]) => ({
    fileId: id, startPos: start, status, uploaderAccount: owner, uploaderKey: uploader, fileSize: size, dataHash: hex(hashOf(h)),
    chunkHashes: Buffer.concat(leaves).toString("base64"), submittedAt: at, positions,
  });
  return {
    uploads: [row("11", "10", "pending", 1, 5, [leafA], 1_793_354_400, []), row("13", "12", "available", 2, 8, [leafA, leafB], 1_793_354_401, ["12", String(1n << 60n)])],
    completeThrough: String(1n << 60n), state: "active", erasedThrough: "7", registryId: registry,
  };
}

describe("listUploads", () => {
  let fake: FakeRelayer;
  afterEach(async () => { await fake?.close(); });

  async function relayed(c = new FakeCluster([[1]])) {
    fake = new FakeRelayer();
    const relayer = new RelayerClient(relayerURL(await fake.start()), fake.domain, key, fast);
    return StorageClient.fromParts({ env: c.env(fast), key, relayer, close: () => relayer.close() });
  }

  it("lists uploads relayed and direct", async () => {
    const sdk = await relayed();
    fake.uploadListing = relayedListing();
    expect(await sdk.listUploads({ label: "zg-kv", from: 10n, limit: 4 })).toEqual(listing);
    expect(await sdk.listUploads({ label: zgkv })).toEqual(listing);
    // The fake recovers the signer from the statement over the label: the
    // key's address means the label was signed.
    expect(fake.uploadsAsks).toEqual([
      { user: addressOf(key), query: "label=7a672d6b76&from=10&limit=4" },
      { user: addressOf(key), query: "label=7a672d6b76" },
    ]);
    await sdk.close();

    const c = new FakeCluster([[1]]);
    c.uploadListing = create(ListUploadsResponseSchema, {
      uploads: [
        { fileId: 11n, startPos: 10n, status: FileStatus.PENDING, uploaderAccount: owner, uploaderKey: uploader, fileSize: 5n, dataHash: hashOf(1),
          chunkHashes: leafA, submittedAt: 1_793_354_400n },
        { fileId: 13n, startPos: 12n, status: FileStatus.AVAILABLE, uploaderAccount: owner, uploaderKey: uploader, fileSize: 8n, dataHash: hashOf(2),
          chunkHashes: new Uint8Array([...leafA, ...leafB]), submittedAt: 1_793_354_401n, positions: [12n, 1n << 60n] },
      ],
      completeThrough: 1n << 60n, state: OwnerState.ACTIVE, erasedThrough: 7n, registryId: unhex(registry),
    });
    const direct = StorageClient.fromParts({ env: c.env(fast), key, close: async () => {} });
    expect(await direct.listUploads({ label: "zg-kv", from: 10n, limit: 4 })).toEqual(listing);
    expect(await direct.listUploads({ owner, label: zgkv })).toEqual(listing);
    const user = addressOf(key);
    expect(c.listUploadsCalls).toEqual([
      { user, owner: "", label: zgkv, fromPosition: 10n, limit: 4 },
      { user, owner, label: zgkv, fromPosition: 0n, limit: 0 },
    ]);
  });

  // A closing or erasing account's page names its state and no row.
  it("names a closing account's state", async () => {
    const sdk = await relayed();
    fake.uploadListing = { ...relayedListing(), uploads: [], state: "erasing" };
    expect(await sdk.listUploads({ label: "zg-kv" })).toEqual({ ...listing, uploads: [], state: "erasing" });
    await sdk.close();
    const c = new FakeCluster([[1]]);
    c.uploadListing = create(ListUploadsResponseSchema, { completeThrough: 1n << 60n, state: OwnerState.CLOSING, erasedThrough: 7n, registryId: unhex(registry) });
    const direct = StorageClient.fromParts({ env: c.env(fast), key, close: async () => {} });
    expect(await direct.listUploads({ label: "zg-kv" })).toEqual({ ...listing, uploads: [], state: "closing" });
  });

  // A page the client cannot read whole is the relayer's or the layout's
  // fault, an error, never a page read in part.
  it("refuses a page it cannot read whole", async () => {
    const sdk = await relayed();
    for (const bad of [{ registryId: "0102" }, { registryId: registry.toUpperCase() }, { state: "gone" }, { completeThrough: 5 }]) {
      fake.uploadListing = { ...relayedListing(), ...bad };
      await expect(sdk.listUploads({ label: "zg-kv" })).rejects.toThrow(StorageError);
    }
    const rows = relayedListing().uploads as Record<string, unknown>[];
    for (const bad of [{ status: "released" }, { chunkHashes: "AAAA" }, { uploaderKey: "0xb2" }, { positions: [12] }]) {
      fake.uploadListing = { ...relayedListing(), uploads: [{ ...rows[0], ...bad }] };
      await expect(sdk.listUploads({ label: "zg-kv" })).rejects.toThrow(StorageError);
    }
    await sdk.close();

    const c = new FakeCluster([[1]]);
    const direct = StorageClient.fromParts({ env: c.env(fast), key, close: async () => {} });
    const row = { fileId: 11n, startPos: 10n, status: FileStatus.PENDING, uploaderAccount: owner, uploaderKey: uploader, fileSize: 5n, dataHash: hashOf(1), chunkHashes: leafA };
    for (const bad of [
      { registryId: unhex(registry).subarray(1) }, { state: OwnerState.UNSPECIFIED },
      { uploads: [{ ...row, status: FileStatus.UNSPECIFIED }] }, { uploads: [{ ...row, chunkHashes: leafA.subarray(1) }] }, { uploads: [{ ...row, uploaderKey: "0xb2" }] },
    ]) {
      c.uploadListing = create(ListUploadsResponseSchema, { state: OwnerState.ACTIVE, registryId: unhex(registry), ...bad });
      await expect(direct.listUploads({ label: "zg-kv" })).rejects.toThrow(StorageError);
    }
  });

  it("refuses bad arguments and a client without userKey, before sending anything", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = await relayed(c);
    await expect(sdk.listUploads({ label: "" })).rejects.toThrow(UsageError);
    await expect(sdk.listUploads({ label: "k".repeat(33) })).rejects.toThrow(UsageError);
    await expect(sdk.listUploads({ label: "zg-kv", from: -1n })).rejects.toThrow(UsageError);
    await expect(sdk.listUploads({ label: "zg-kv", from: 1n << 64n })).rejects.toThrow(UsageError);
    await expect(sdk.listUploads({ label: "zg-kv", limit: -1 })).rejects.toThrow(UsageError);
    await expect(sdk.listUploads({ label: "zg-kv", limit: 2 ** 32 })).rejects.toThrow(UsageError);
    await expect(sdk.listUploads({ label: "zg-kv", limit: 1.5 })).rejects.toThrow(UsageError);
    // A relayed listing is the signer's own account's: its statement names
    // no owner.
    await expect(sdk.listUploads({ owner, label: "zg-kv" })).rejects.toThrow(UsageError);
    const anon = StorageClient.fromParts({ env: c.env(fast), key: undefined, close: async () => {} });
    await expect(anon.listUploads({ label: "zg-kv" })).rejects.toThrow(new UsageError("listUploads needs userKey"));
    expect([c.calls, c.listUploadsCalls, fake.calls]).toEqual([[], [], []]);
    await sdk.close();
  });
});
