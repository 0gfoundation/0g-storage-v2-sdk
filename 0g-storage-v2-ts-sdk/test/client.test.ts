import { mkdtemp, readFile, readdir, writeFile, type FileHandle } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Readable, Writable } from "node:stream";
import { afterEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { ZeroAddress, getAddress, isAddress } from "ethers";
import { Code, ConnectError } from "@connectrpc/connect";
import { LAYOUT_CERT_CONTEXT, NODE_CERT_CONTEXT, addressOf, mintIdentity } from "../src/auth/binding.js";
import { fetch } from "undici";
import { StorageClient, TESTNET, relayerOf, type ConnectOptions } from "../src/client.js";
import { InsufficientBalanceError, IntegrityError, NoSuchFileError, RefusedError, StorageError, UsageError } from "../src/errors.js";
import { ReadResponseSchema, WriteResponseSchema } from "../src/gen/storage/v1/storage_pb.js";
import { FileStatus, GetPricesResponseSchema, GetStandingResponseSchema, PayerStandingSchema } from "../src/gen/layout/v1/layout_pb.js";
import { hashObject } from "../src/object.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import { openSource } from "../src/source.js";
import { FakeCluster } from "./support/cluster.js";
import { accountRefused, fast } from "./support/fakes.js";
import { FakeRelayer } from "./support/relayer.js";
import { serveLayout, serveNode, type Served } from "./support/servers.js";
import { hex, unhex } from "./support/vectors.js";

// Every HTTP request the relayer client sends goes through undici's fetch:
// a passthrough spy on it sees what a call asks of the network.
vi.mock("undici", async (importOriginal) => {
  const undici = await importOriginal<typeof import("undici")>();
  return { ...undici, fetch: vi.fn(undici.fetch) };
});

const key = unhex("55".repeat(32));
const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);

// client is a StorageClient over c; anonymous makes one without a key.
function client(c: FakeCluster, anonymous = false) {
  const k = anonymous ? undefined : key;
  return StorageClient.fromParts({ env: c.env(fast), key: k, close: async () => {} });
}

describe("StorageClient over a fake cluster", () => {
  it("uploads, finds, downloads and deletes a file", async () => {
    const c = new FakeCluster([[1, 2, 3], [4, 5, 6]]);
    const sdk = client(c);
    const data = bytes(10);
    const up = await sdk.upload(data);
    expect(up.dedup).toBe(false);
    expect(await sdk.fileStatus(up.dataHash)).toEqual({ status: "AVAILABLE", size: 10n, chunks: 3, fileIds: [up.fileId], dataHash: up.dataHash });
    expect(await sdk.fileStatus({ fileId: up.fileId })).toMatchObject({ status: "AVAILABLE", size: 10n, chunks: 3, dataHash: up.dataHash });
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    await sdk.download(up.dataHash, join(dir, "out"));
    expect(new Uint8Array(await readFile(join(dir, "out")))).toEqual(data);
    const d = await sdk.delete(up.dataHash);
    expect(d).toMatchObject({ fileId: up.fileId, deletedNow: true });
    expect(d.deletedAt).toBeInstanceOf(Date);
    expect(await sdk.delete(up.dataHash)).toMatchObject({ deletedNow: false });
    await expect(sdk.fileStatus(up.dataHash)).rejects.toThrow(NoSuchFileError);
  });

  it("uploads as the key's address", async () => {
    const c = new FakeCluster([[1]]);
    await client(c).upload(bytes(3));
    expect(c.files[0]!.user).toBe(addressOf(key));
  });

  it("needs userKey to upload or delete, but not to download", async () => {
    const c = new FakeCluster([[1]]);
    const up = await client(c).upload(bytes(3));
    const anon = client(c, true);
    await expect(anon.upload(bytes(3))).rejects.toThrow(UsageError);
    await expect(anon.delete(up.dataHash)).rejects.toThrow(UsageError);
    await expect(anon.fileStatus(up.dataHash)).resolves.toMatchObject({ status: "AVAILABLE" });
  });

  it("names a refused balance, its account reason and the console", async () => {
    const c = new FakeCluster([[1]]);
    c.onSubmit = () => accountRefused("no_funds");
    const err = await client(c).upload(bytes(3)).catch((e) => e);
    expect(err).toBeInstanceOf(InsufficientBalanceError);
    expect(err).toMatchObject({ reason: "ACCOUNT", accountReason: "no_funds", consoleUrl: "https://console.example", retry: false, code: Code.FailedPrecondition });
  });

  it("reports a file it does not know", async () => {
    const sdk = client(new FakeCluster([[1]]));
    await expect(sdk.fileStatus("ab".repeat(32))).rejects.toThrow(NoSuchFileError);
    await expect(sdk.fileStatus({ fileId: 9n })).rejects.toThrow(NoSuchFileError);
    await expect(sdk.delete("ab".repeat(32))).rejects.toThrow(NoSuchFileError);
  });

  it("refuses bad arguments before sending anything", async () => {
    const sdk = client(new FakeCluster([[1]]));
    await expect(sdk.download("xyz", join(tmpdir(), "never"))).rejects.toThrow(UsageError);
  });

  it("fails every call once closed, and an upload under way", async () => {
    const c = new FakeCluster([[1, 2]]);
    const sdk = client(c);
    c.node(2).onWrite = () => { void sdk.close(); return new (class extends Error {})(); };
    await expect(sdk.upload(bytes(3))).rejects.toThrow(StorageError);
    await expect(sdk.upload(bytes(3))).rejects.toThrow("closed");
  });

  it("ends an upload still spooling its stream when closed", async () => {
    const sdk = client(new FakeCluster([[1, 2]]));
    const stalled = new Readable({ read() {} });
    const upload = sdk.upload(stalled);
    setTimeout(() => void sdk.close(), 20);
    await expect(upload).rejects.toThrow("closed");
  }, 2_000);
});

describe("listFiles", () => {
  it("lists the user's available files newest first, a page at a time", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = client(c);
    const ups = [];
    for (const seed of [1, 2, 3]) ups.push(await sdk.upload(bytes(5, seed)));
    const [a, b, d] = ups.map((u) => u.fileId) as [bigint, bigint, bigint];
    const first = await sdk.listFiles({ limit: 2 });
    expect(first.files.map((f) => f.fileId)).toEqual([d, b]);
    expect(first.next).toBe(b);
    expect(await sdk.listFiles({ limit: 2, before: first.next! })).toEqual({
      files: [{ fileId: a, dataHash: ups[0]!.dataHash, size: 5n, availableAt: new Date(Number(1_700_000_000n + a) * 1000) }],
    });
  });

  it("leaves pending and deleted files out", async () => {
    const c = new FakeCluster([[1, 2]]);
    const owner = client(c);
    const kept = await owner.upload(bytes(5, 1));
    const gone = await owner.upload(bytes(5, 2));
    await owner.delete(gone.dataHash);
    c.node(2).onWrite = () => new ConnectError("down", Code.Internal);
    c.onNextTokens = () => new ConnectError("no", Code.FailedPrecondition);
    await expect(owner.upload(bytes(5, 3))).rejects.toThrow(); // left pending
    expect((await owner.listFiles()).files.map((f) => f.fileId)).toEqual([kept.fileId]);
  });

  it("signs listFiles() with a List statement and takes no address", async () => {
    const fake = new FakeRelayer();
    const url = relayerURL(await fake.start());
    const relayer = new RelayerClient(url, fake.domain, key, fast);
    const keylessRelayer = new RelayerClient(url, fake.domain, undefined, fast);
    try {
      const c = new FakeCluster([[1]]);
      const sdk = StorageClient.fromParts({ env: c.env(fast), key, relayer, close: async () => {} });
      const ups = [];
      for (const seed of [1, 2, 3]) ups.push(await sdk.upload(bytes(5, seed)));
      const first = await sdk.listFiles({ limit: 2 });
      expect(first.files.map((f) => f.fileId)).toEqual([ups[2]!.fileId, ups[1]!.fileId]);
      const rest = await sdk.listFiles({ before: first.next! });
      expect(rest.files.map((f) => f.fileId)).toEqual([ups[0]!.fileId]);
      expect(rest.next).toBeUndefined();
      const who = addressOf(key);
      expect(fake.listAsks).toEqual([{ user: who, query: "limit=2" }, { user: who, query: `before=${first.next}` }]);
      expect(c.calls).not.toContain("ListFiles");

      const keyless = StorageClient.fromParts({ env: c.env(fast), key: undefined, relayer: keylessRelayer, close: async () => {} });
      const asked = fake.calls.length;
      await expect(keyless.listFiles({ limit: 2 })).rejects.toThrow(UsageError);
      expect(fake.calls.length).toBe(asked);
    } finally {
      await relayer.close();
      await keylessRelayer.close();
      await fake.close();
    }
  });

  it("refuses bad arguments before sending anything", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = client(c);
    for (const opts of [{ limit: 0 }, { limit: 1001 }, { limit: 1.5 }, { before: 0n }]) {
      await expect(sdk.listFiles(opts)).rejects.toThrow(UsageError);
    }
    await expect(client(c, true).listFiles()).rejects.toThrow(UsageError);
    expect(c.calls).not.toContain("ListFiles");
  });
});

// collector is a stream keeping what is written to it.
function collector() {
  const parts: Buffer[] = [];
  const w = new Writable({ write(chunk: Buffer, _e, cb) { parts.push(chunk); cb(); } });
  return { w, got: () => new Uint8Array(Buffer.concat(parts)) };
}

describe("StorageClient through a relayer", () => {
  let fake: FakeRelayer;
  afterEach(async () => { await fake?.close(); });

  // relayed is a client over c whose uploads, downloads, deletes and
  // listings go through a fake relayer, signing under domain (the fake's by default).
  async function relayed(c: FakeCluster, domain = { chainId: 16602n, verifyingContract: "0x8A3366F6E2F44DaDa740Ea725C24F11a180CCEcD" }) {
    fake = new FakeRelayer();
    const relayer = new RelayerClient(relayerURL(await fake.start()), domain, key, fast);
    return StorageClient.fromParts({ env: c.env(fast), key, relayer, close: () => relayer.close() });
  }

  it("uploads, deletes and lists through the relayer, and finds files at the layout", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = await relayed(c);
    const up = await sdk.upload(bytes(10));
    expect(up).toMatchObject({ fileId: 1n, dedup: false });
    expect((await sdk.listFiles()).files.map((f) => f.fileId)).toEqual([1n]);
    expect(await sdk.delete(up.dataHash)).toMatchObject({ fileId: 1n, deletedNow: true, deletedAt: new Date(1_790_000_000_000) });
    expect(fake.calls).toEqual(["begin", "part 0", "complete", "list", "delete"]);
    expect(fake.uploads[0]!.user).toBe(addressOf(key));
    await expect(sdk.fileStatus(up.dataHash)).rejects.toThrow(NoSuchFileError); // asked of the layout, which never saw it
    expect(c.calls).toEqual([]);
    await sdk.close();
  });

  it("throws the relayer's refusals as the direct path's classes", async () => {
    const sdk = await relayed(new FakeCluster([[1]]));
    fake.onPart = () => ({ store: 0, refuse: { status: 402, code: "FailedPrecondition", reason: "ACCOUNT", accountReason: "no_funds", consoleUrl: "https://console.example" } });
    await expect(sdk.upload(bytes(10))).rejects.toThrow(InsufficientBalanceError);
    await expect(sdk.delete("ab".repeat(32))).rejects.toThrow(NoSuchFileError);
    await sdk.close();
  });

  it("uploads an object's files through the relayer, cut at the largest file its /v1/info names", async () => {
    const sdk = await relayed(new FakeCluster([[1]]));
    fake.maxFileSize = 128n + 48n - 1n; // room for a 64-byte piece and its trailer, not a 128-byte one
    expect(await sdk.uploadObject(bytes(150))).toMatchObject({ size: 150n, pieces: 3 });
    expect(fake.uploads.map((u) => [u.user, u.status])).toEqual(Array(4).fill([addressOf(key), "AVAILABLE"]));
    expect(fake.calls.filter((c) => c === "begin" || c === "complete")).toEqual(["begin", "complete", "begin", "complete", "begin", "complete", "begin", "complete"]);
    await sdk.close();
  });

  it("downloads files through the relayer, to a stream and to a path; one that fails leaves nothing at the path", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = await relayed(c);
    const data = bytes(10);
    const up = await sdk.upload(data);
    const out = collector();
    await sdk.download(up.dataHash, out.w);
    expect(out.got()).toEqual(data);
    const dir = await mkdtemp(join(tmpdir(), "relayed-"));
    await sdk.download(up.dataHash, join(dir, "f"));
    expect(new Uint8Array(await readFile(join(dir, "f")))).toEqual(data);
    fake.onDownload = () => ({ body: bytes(10, 2) });
    await expect(sdk.download(up.dataHash, join(dir, "g"))).rejects.toThrow(IntegrityError);
    expect(await readdir(dir)).toEqual(["f"]);
    await expect(sdk.download("ab".repeat(32), collector().w)).rejects.toThrow(NoSuchFileError);
    expect(c.calls).toEqual([]);
    await sdk.close();
  });

  it("downloads an object through the relayer, its list and each piece", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = await relayed(c);
    const data = bytes(150);
    const up = await sdk.uploadObject(data, { pieceSize: 64n });
    fake.calls.length = 0;
    const out = collector();
    await sdk.downloadObject(up.objectId, out.w);
    expect(out.got()).toEqual(data);
    expect(fake.calls).toEqual(Array(4).fill(["info", "download"]).flat());
    expect(c.calls).toEqual([]);
    await sdk.close();
  });

  it("deletes an object's files through the relayer, its list read through it as every download is", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = await relayed(c);
    const up = await sdk.uploadObject(bytes(150), { pieceSize: 64n });
    fake.calls.length = 0;
    const d = await sdk.deleteObject(up.objectId);
    expect([d.list?.deletedNow, d.pieces.length]).toEqual([true, 3]);
    expect(fake.calls).toEqual(["info", "download", "delete", "delete", "delete", "delete"]);
    expect(fake.uploads.every((u) => u.deleted)).toBe(true);
    expect(c.calls).toEqual([]);
    await sdk.close();
  });

  it("fails naming the object's piece whose bytes changed after the hashing pass, before that piece is begun", async () => {
    const sdk = await relayed(new FakeCluster([[1]]));
    await expect(sdk.uploadObject(changingFile(bytes(150), 70), { pieceSize: 64n })).rejects.toThrow(/piece 1 of 3/);
    expect(fake.uploads).toHaveLength(2); // the list and piece 0
    await sdk.close();
  });

  it("deletes an object whose upload stopped part way: a piece never begun counts as gone", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = await relayed(c);
    const data = bytes(150);
    await expect(sdk.uploadObject(changingFile(data, 140), { pieceSize: 64n })).rejects.toThrow(IntegrityError);
    const h = await hashObject(await openSource(data), 4n, 64n);
    fake.calls.length = 0;
    const d = await sdk.deleteObject(h.id);
    expect([d.list?.deletedNow, d.pieces.map((p) => p?.deletedNow)]).toEqual([true, [true, true, undefined]]);
    expect(fake.calls).toEqual(["info", "download", "delete", "delete", "delete", "delete"]);
    await sdk.close();
  });

  it("downloads a file hot, on tickets signed by the user's key, to a stream and to a path; nothing is read through the relayer itself", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = await relayed(c);
    await fake.addHotNode(7n);
    const data = bytes(10);
    const up = await sdk.upload(data);
    fake.calls.length = 0;
    const out = collector();
    await sdk.download(up.dataHash, out.w, { hot: true });
    expect(out.got()).toEqual(data);
    const dir = await mkdtemp(join(tmpdir(), "hot-"));
    await sdk.download(up.dataHash, join(dir, "f"), { hot: true });
    expect(new Uint8Array(await readFile(join(dir, "f")))).toEqual(data);
    expect(fake.calls).toEqual(["ticket", "ticket"]);
    expect(fake.ticketAsks.map((a) => a.user)).toEqual([addressOf(key), addressOf(key)]);
    expect(c.calls).toEqual([]);
    await sdk.close();
  });

  it("downloads an object hot, its list and each piece on a ticket of its own", async () => {
    const sdk = await relayed(new FakeCluster([[1]]));
    await fake.addHotNode(7n);
    const data = bytes(150);
    const up = await sdk.uploadObject(data, { pieceSize: 64n });
    fake.calls.length = 0;
    const out = collector();
    await sdk.downloadObject(up.objectId, out.w, { hot: true });
    expect(out.got()).toEqual(data);
    expect(fake.calls).toEqual(Array(4).fill("ticket"));
    await sdk.close();
  });

  it("throws a refused hot download as the relayer's class, naming the free path, and leaves nothing at the path", async () => {
    const sdk = await relayed(new FakeCluster([[1]]));
    const up = await sdk.upload(bytes(10));
    const dir = await mkdtemp(join(tmpdir(), "hot-"));
    const none = await sdk.download(up.dataHash, join(dir, "f"), { hot: true }).catch((e) => e);
    expect(none).toBeInstanceOf(RefusedError);
    expect(none).toMatchObject({ reason: "NO_HOT_NODE", message: expect.stringContaining("without hot") });
    await fake.addHotNode(7n);
    fake.onTicket = () => ({ status: 402, code: "FailedPrecondition", reason: "ACCOUNT", accountReason: "account_budget", resetsAt: 1767225600, consoleUrl: "https://console.example" });
    const short = await sdk.download(up.dataHash, join(dir, "f"), { hot: true }).catch((e) => e);
    expect(short).toBeInstanceOf(InsufficientBalanceError);
    expect(short).toMatchObject({ accountReason: "account_budget", resetsAt: new Date(1767225600 * 1000), consoleUrl: "https://console.example" });
    expect(short.message).toContain("without hot");
    expect(await readdir(dir)).toEqual([]);
    expect(fake.calls).not.toContain("download");
    await sdk.close();
  });

  it("needs userKey and a relayer for a hot download, refused before anything is asked", async () => {
    const c = new FakeCluster([[1]]);
    fake = new FakeRelayer();
    const anonymous = new RelayerClient(relayerURL(await fake.start()), fake.domain, undefined, fast);
    const sdk = StorageClient.fromParts({ env: c.env(fast), key: undefined, relayer: anonymous, close: () => anonymous.close() });
    await expect(sdk.download("ab".repeat(32), collector().w, { hot: true })).rejects.toThrow(UsageError);
    await expect(sdk.downloadObject("ab".repeat(32), collector().w, { hot: true })).rejects.toThrow(UsageError);
    await expect(client(c).download("ab".repeat(32), collector().w, { hot: true })).rejects.toThrow(/relayer/);
    expect([fake.calls, c.calls]).toEqual([[], []]);
    await sdk.close();
  });

  it("signs under its own chain id and StoragePayouts alone: a relayer of another is refused before anything is signed", async () => {
    const sdk = await relayed(new FakeCluster([[1]]), { chainId: 1n, verifyingContract: "0x8A3366F6E2F44DaDa740Ea725C24F11a180CCEcD" });
    await expect(sdk.upload(bytes(10))).rejects.toThrow(UsageError);
    await expect(sdk.delete("ab".repeat(32))).rejects.toThrow(UsageError);
    expect([fake.uploads.length, fake.calls.length]).toEqual([0, 0]);
    await sdk.close();
  });
});

describe("objects", () => {
  it("stores, reads and deletes an object directly, a file at a time", async () => {
    const c = new FakeCluster([[1, 2, 3]]);
    const sdk = client(c);
    const data = bytes(150);
    const up = await sdk.uploadObject(data, { pieceSize: 64n }); // 16 chunks of 4 bytes
    expect(up).toMatchObject({ size: 150n, pieces: 3 });
    expect(up.objectId).toMatch(/^[0-9a-f]{64}$/);
    expect(c.files.map((f) => [f.user, f.status])).toEqual(Array(4).fill([addressOf(key), FileStatus.AVAILABLE]));
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    await sdk.downloadObject(up.objectId, join(dir, "out"));
    expect(new Uint8Array(await readFile(join(dir, "out")))).toEqual(data);
    const parts: Buffer[] = [];
    await sdk.downloadObject(up.objectId, new Writable({ write(chunk, _e, cb) { parts.push(chunk); cb(); } }));
    expect(new Uint8Array(Buffer.concat(parts))).toEqual(data);
    const d = await sdk.deleteObject(up.objectId);
    expect([d.list?.deletedNow, d.pieces.map((p) => p?.deletedNow)]).toEqual([true, [true, true, true]]);
    expect(c.files.every((f) => f.deletedAt !== undefined)).toBe(true);
    await expect(sdk.downloadObject(up.objectId, join(dir, "gone"))).rejects.toThrow(NoSuchFileError);
    expect(await readdir(dir)).toEqual(["out"]);
  });

  it("fails naming the piece whose bytes changed after the hashing pass, before that piece is submitted", async () => {
    const c = new FakeCluster([[1]]);
    await expect(client(c).uploadObject(changingFile(bytes(150), 70), { pieceSize: 64n })).rejects.toThrow(/piece 1 of 3/);
    expect(c.files).toHaveLength(2); // the list and piece 0
  });

  it("cuts an object at the largest piece the layout takes", async () => {
    const c = new FakeCluster([[1, 2, 3]]);
    c.layout = { ...c.layout, maxFileSize: 128n + 48n - 1n }; // room for a 64-byte piece and its trailer, not a 128-byte one
    expect(await client(c).uploadObject(bytes(150))).toMatchObject({ pieces: 3 });
  });

  it("needs userKey to upload or delete an object, not to download one", async () => {
    const c = new FakeCluster([[1]]);
    const up = await client(c).uploadObject(bytes(30), { pieceSize: 64n });
    const anon = client(c, true);
    await expect(anon.uploadObject(bytes(30))).rejects.toThrow(UsageError);
    await expect(anon.deleteObject(up.objectId)).rejects.toThrow(UsageError);
    const parts: Buffer[] = [];
    await anon.downloadObject(up.objectId, new Writable({ write(chunk, _e, cb) { parts.push(chunk); cb(); } }));
    expect(new Uint8Array(Buffer.concat(parts))).toEqual(bytes(30));
  });
});

describe("balance", () => {
  const closers: (() => Promise<void>)[] = [];
  afterEach(async () => { for (const c of closers.splice(0)) await c(); });

  const ids = {
    accountId: "0193a8f0-6c1e-7a00-8000-00000000000a",
    principalId: "0193a8f0-6c1e-7a00-8000-00000000000c",
    keyId: "0193a8f0-6c1e-7a00-8000-00000000000b",
  };

  // clientOverLayout is a client with key over the layout c, no relayer,
  // sending a stop for funds to opts.console.
  function clientOverLayout(c: FakeCluster, opts: { console?: string } = {}) {
    return StorageClient.fromParts({ env: c.env(fast), key, ...opts, close: async () => {} });
  }

  // clientOverRelayer is a client with k through the relayer fake, sending a
  // stop for funds to https://console.example.
  async function clientOverRelayer(fake: FakeRelayer, k: Uint8Array) {
    const relayer = new RelayerClient(relayerURL(await fake.start()), fake.domain, k, fast);
    closers.push(async () => { await relayer.close(); await fake.close(); });
    return StorageClient.fromParts({ env: new FakeCluster([[1]]).env(fast), key: k, relayer, console: "https://console.example", close: async () => {} });
  }

  it("is the standing, the prices and where to top up, from the layout", async () => {
    const c = new FakeCluster([[1]]);
    // No budget bounds the owner: allowanceMicros is unset, which is not 0.
    // The owner of an account that pays for itself reads its payer's figures.
    const payer = { payerId: ids.accountId, liveMicros: 0n, recurringMicros: 1_250_000n, runwaySecs: 0n, lasts: false };
    c.standing = create(GetStandingResponseSchema, { ...ids, verdict: "stop", reason: "no_funds", resetsAt: 0n, payer: create(PayerStandingSchema, payer) });
    c.prices = create(GetPricesResponseSchema, { windowStart: 1_800_057_600n, storageMicrosPerTibHour: 13_700n, hotMicrosPerGib: 50_000n, replicas: 3 });
    const b = await clientOverLayout(c, { console: "https://console.example" }).balance();
    expect(b).toEqual({
      ...ids, verdict: "stop", reason: "no_funds", payer,
      prices: { storageMicrosPerTiBHour: 13_700n, hotMicrosPerGiB: 50_000n, replicas: 3 }, topUp: "https://console.example",
    });
    expect("allowanceMicros" in b).toBe(false);
    expect(c.standingUsers).toEqual([addressOf(key)]);
    // Without a console there is nowhere to name.
    expect("topUp" in await clientOverLayout(c).balance()).toBe(false);
  });

  it("names the console only for a stop for funds, through the relayer too", async () => {
    const fake = new FakeRelayer();
    const sdk = await clientOverRelayer(fake, key);
    const standing = (reason: string) => fake.standings.set(addressOf(key).toLowerCase(), { ...ids, verdict: "stop", reason, resetsAt: 0 });
    standing("no_funds");
    expect(await sdk.balance()).toMatchObject({ verdict: "stop", reason: "no_funds", topUp: "https://console.example" });
    standing("key_budget");
    expect("topUp" in await sdk.balance()).toBe(false);
  });

  it("goes through the relayer when the client has one, with its prices; serving, there is nothing to top up", async () => {
    const fake = new FakeRelayer();
    fake.standings.set(addressOf(key).toLowerCase(), { ...ids, verdict: "serve", reason: "", resetsAt: 0, allowanceMicros: 4_200_000 });
    fake.prices = { storageMicrosPerTibHour: 13_700, hotMicrosPerGib: 50_000, replicas: 5 };
    const b = await (await clientOverRelayer(fake, key)).balance();
    expect(b).toMatchObject({ verdict: "serve", allowanceMicros: 4_200_000n,
      prices: { storageMicrosPerTiBHour: 13_700n, hotMicrosPerGiB: 50_000n, replicas: 5 } });
    expect("topUp" in b).toBe(false);
    // A member sees its allowance alone, never the payer's figures (S15).
    expect("payer" in b).toBe(false);
    // The two are asked together, in either order.
    expect([...fake.calls].sort()).toEqual(["prices", "standing"]);
  });

  it("fails when the prices cannot be read", async () => {
    const c = new FakeCluster([[1]]);
    c.standing = create(GetStandingResponseSchema, { ...ids, verdict: "serve" });
    c.prices = new ConnectError("no price recorded yet", Code.Unavailable);
    await expect(clientOverLayout(c).balance()).rejects.toThrow(/no price recorded yet/);
  });

  it("stops asking for the prices once the standing is refused", async () => {
    const c = new FakeCluster([[1]]);
    c.standing = new ConnectError("account: the account service knows no storage key at the signer's address", Code.Unauthenticated);
    c.prices = new ConnectError("no price recorded yet", Code.Unavailable);
    const tuning = { ...fast, controlPlaneWaitMs: 10_000, controlPlaneBackoffMs: 2, controlPlaneMaxBackoffMs: 2 };
    const sdk = StorageClient.fromParts({ env: c.env(tuning), key, close: async () => {} });
    await expect(sdk.balance()).rejects.toThrow(/knows no storage key/);
    const asked = c.calls.filter((x) => x === "GetPrices").length;
    await new Promise((r) => setTimeout(r, 100));
    // The prices read, transient, would retry for 10 s; the refusal ends it.
    expect(c.calls.filter((x) => x === "GetPrices").length).toBe(asked);
  });

  it("reads the standing through the relayer", async () => {
    const fake = new FakeRelayer();
    const relayer = new RelayerClient(relayerURL(await fake.start()), fake.domain, key, fast);
    closers.push(async () => { await relayer.close(); await fake.close(); });
    fake.standings.set(addressOf(key).toLowerCase(), { accountId: "acc", principalId: "pri", keyId: "key", verdict: "serve", reason: "", resetsAt: 0, allowanceMicros: 4_000_000 });
    const c = new FakeCluster([[1]]);
    const relayed = StorageClient.fromParts({ env: c.env(fast), key, relayer, close: async () => {} });
    const sent = vi.mocked(fetch);
    sent.mockClear();
    fake.prices = { storageMicrosPerTibHour: 13_700, hotMicrosPerGib: 50_000, replicas: 5 };
    expect(await relayed.balance()).toEqual({ accountId: "acc", principalId: "pri", keyId: "key", verdict: "serve", allowanceMicros: 4_000_000n,
      prices: { storageMicrosPerTiBHour: 13_700n, hotMicrosPerGiB: 50_000n, replicas: 5 } });
    expect([...fake.calls].sort()).toEqual(["prices", "standing"]);
    // The relayer client sends exactly its info, whose domain the signature
    // is checked against, before the standing, and the prices, asked
    // together with them; nothing reaches the layout or a chain.
    const urls = sent.mock.calls.map(([url, init]) => `${init?.method} ${String(url)}`);
    expect([...urls].sort()).toEqual([`GET ${fake.url}/v1/info`, `GET ${fake.url}/v1/prices`, `GET ${fake.url}/v1/standing`]);
    expect(urls.indexOf(`GET ${fake.url}/v1/info`)).toBeLessThan(urls.indexOf(`GET ${fake.url}/v1/standing`));

    await expect(client(c, true).balance()).rejects.toThrow(/userKey/);
    expect(sent.mock.calls).toHaveLength(3);
    expect(c.calls).toEqual([]);
  });

  it("fails with the relayer's refusal of the standing", async () => {
    const fake = new FakeRelayer();
    const relayer = new RelayerClient(relayerURL(await fake.start()), fake.domain, key, fast);
    closers.push(async () => { await relayer.close(); await fake.close(); });
    fake.standingRefusal = { status: 500, code: "Internal", reason: "" };
    const relayed = StorageClient.fromParts({ env: new FakeCluster([[1]]).env(fast), key, relayer, close: async () => {} });
    await expect(relayed.balance()).rejects.toThrow(/refused: Internal/);
  });
});

describe("StorageClient.connect", () => {
  it("reads userKey from a file", async () => {
    const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
    await writeFile(join(dir, "key"), "0x" + hex(key) + "\n", { mode: 0o600 });
    const sdk = await StorageClient.connect({ userKey: join(dir, "key"), layout: "127.0.0.1:1", serviceAddress: addressOf(key) });
    await sdk.close();
  });

  it("refuses a bad key, address or setting", async () => {
    await expect(StorageClient.connect({ userKey: "12" })).rejects.toThrow(UsageError);
    await expect(StorageClient.connect({ layout: "http://x" })).rejects.toThrow(UsageError);
    await expect(StorageClient.connect({ serviceAddress: "0x12", relayer: "" })).rejects.toThrow(UsageError);
    await expect(StorageClient.connect({ rpcTimeoutMs: 0 })).rejects.toThrow(UsageError);
    await expect(StorageClient.connect({ relayer: "http://relayer.example", storagePayouts: addressOf(key) })).rejects.toThrow(UsageError);
    await expect(StorageClient.connect({ relayer: "https://relayer.example", chainId: 0 })).rejects.toThrow(UsageError);
    await expect(StorageClient.connect({ relayer: "https://relayer.example", storagePayouts: "0x12" })).rejects.toThrow('storagePayouts "0x12" is not an address');
  });

  // The zero address names no deployment: a relayed client given it as
  // storagePayouts is refused, naming the option.
  it("refuses to relay with no StoragePayouts to sign under", async () => {
    await expect(StorageClient.connect({ relayer: "https://relayer.example", storagePayouts: ZeroAddress })).rejects.toThrow("no StoragePayouts address: pass storagePayouts");
    await expect(StorageClient.connect({ storagePayouts: ZeroAddress })).rejects.toThrow("no StoragePayouts address: pass storagePayouts");
  });

  // The testnet's StoragePayouts, account service and console are the
  // switched deployment's: a non-zero address in its EIP-55 form, and two
  // https URLs naming real hosts, none of them a placeholder.
  describe("TESTNET", () => {
    it("names the testnet's StoragePayouts, account service and console", () => {
      expect(isAddress(TESTNET.storagePayouts)).toBe(true);
      expect(getAddress(TESTNET.storagePayouts)).not.toBe(ZeroAddress);
      expect(TESTNET.storagePayouts).toBe(getAddress(TESTNET.storagePayouts));
      for (const raw of [TESTNET.accountService, TESTNET.console]) {
        const u = new URL(raw);
        expect(u.protocol).toBe("https:");
        expect(u.hostname).not.toMatch(/\.example$/);
      }
    });
  });

  it("reaches the testnet through its relayer, and another layout directly unless told of one, and signs on the testnet's chain", () => {
    expect(TESTNET).toMatchObject({ chainId: 16602, relayer: "https://galileo-storage-v2-relayer.0g.ai" });
    expect(relayerOf({})).toBe(TESTNET.relayer);
    expect(relayerOf({ relayer: "" })).toBe("");
    expect(relayerOf({ layout: "127.0.0.1:9100" })).toBe("");
    expect(relayerOf({ layout: "127.0.0.1:9100", relayer: "https://relayer.example" })).toBe("https://relayer.example");
  });

  it("sends a stop for funds to the console given, or the testnet's while the layout is the testnet's", async () => {
    const fake = new FakeRelayer();
    const url = await fake.start();
    fake.standings.set(addressOf(key).toLowerCase(), { accountId: "acc", principalId: "pri", keyId: "key", verdict: "stop", reason: "no_funds", resetsAt: 0 });
    const topUp = async (opts: ConnectOptions) => {
      const sdk = await StorageClient.connect({ userKey: hex(key), relayer: url, chainId: 16602, storagePayouts: fake.domain.verifyingContract, ...opts });
      try {
        return (await sdk.balance()).topUp;
      } finally {
        await sdk.close();
      }
    };
    try {
      expect(await topUp({})).toBe(TESTNET.console);
      expect(await topUp({ layout: "127.0.0.1:1", serviceAddress: addressOf(key) })).toBeUndefined();
      expect(await topUp({ layout: "127.0.0.1:1", serviceAddress: addressOf(key), console: "https://console.other.example" })).toBe("https://console.other.example");
    } finally {
      await fake.close();
    }
  });

  it("goes through a relayer at a loopback http URL", async () => {
    const fake = new FakeRelayer();
    const url = await fake.start();
    const sdk = await StorageClient.connect({ userKey: hex(key), layout: "127.0.0.1:1", serviceAddress: addressOf(key), relayer: url, chainId: 16602, storagePayouts: fake.domain.verifyingContract });
    try {
      await sdk.upload(bytes(10));
      expect(fake.uploads[0]!.user).toBe(addressOf(key));
    } finally {
      await sdk.close();
      await fake.close();
    }
  });
});

// The whole stack over real TLS: a layout and nodes served by the fake
// cluster behind gRPC servers presenting bound certificates.
describe("StorageClient over TLS", () => {
  let served: Served[] = [];
  afterEach(async () => {
    for (const s of served) await s.close();
    served = [];
  });

  it("uploads and downloads through verified connections", async () => {
    const c = new FakeCluster([[1, 2], [3, 4]]);
    for (const [id, n] of c.nodes) {
      const opKey = unhex(id.toString(16).padStart(2, "0").repeat(32));
      const s = await serveNode({
        write: async (req) => { await c.transport.write(n.ref, req, Date.now() + 1000); return create(WriteResponseSchema); },
        read: async (req) => create(ReadResponseSchema, await c.transport.read(n.ref, req, Date.now() + 1000)),
      }, mintIdentity(NODE_CERT_CONTEXT, id, opKey));
      served.push(s);
      for (const st of c.layout.segments[0]!.stripes) for (const r of st) if (r.providerId === id) { r.endpoint = s.endpoint; r.operatorAddress = addressOf(opKey); }
      n.ref.endpoint = s.endpoint;
      n.ref.operatorAddress = addressOf(opKey);
    }
    const layoutKey = unhex("77".repeat(32));
    const l = await serveLayout(c.api as never, mintIdentity(LAYOUT_CERT_CONTEXT, 0n, layoutKey));
    served.push(l);
    const sdk = await StorageClient.connect({ userKey: hex(key), layout: l.endpoint, serviceAddress: addressOf(layoutKey), rpcTimeoutMs: 2_000 });
    try {
      const data = bytes(9);
      const up = await sdk.upload(data);
      const dir = await mkdtemp(join(tmpdir(), "0g-test-"));
      await sdk.download(up.dataHash, join(dir, "out"));
      expect(new Uint8Array(await readFile(join(dir, "out")))).toEqual(data);
      expect(c.files[0]!.user).toBe(addressOf(key));
    } finally {
      await sdk.close();
    }
  });
});

// changingFile is a file handle over data whose byte at changeAt reads
// flipped once it has been read: a file changed after the hashing pass.
function changingFile(data: Uint8Array, changeAt: number): FileHandle {
  let read = false;
  return {
    fd: -1,
    stat: async () => ({ size: BigInt(data.length) }),
    read: async (buf: Uint8Array, off: number, len: number, pos: bigint) => {
      const p = Number(pos);
      const n = Math.max(0, Math.min(len, data.length - p));
      buf.set(data.subarray(p, p + n), off);
      if (changeAt >= p && changeAt < p + n) {
        if (read) buf[off + changeAt - p]! ^= 0xff;
        read = true;
      }
      return { bytesRead: n, buffer: buf };
    },
  } as unknown as FileHandle;
}

