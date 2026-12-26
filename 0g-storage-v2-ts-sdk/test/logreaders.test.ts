import { mkdtemp, readFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import { StorageClient } from "../src/client.js";
import { Code, RefusedError, StorageError, UsageError } from "../src/errors.js";
import { RefusalReason as LayoutReason } from "../src/gen/layout/v1/layout_pb.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import { FakeCluster } from "./support/cluster.js";
import { fast, layoutRefused } from "./support/fakes.js";
import { FakeRelayer } from "./support/relayer.js";
import { unhex } from "./support/vectors.js";

// LG-21, LG-22: grantLogReader, revokeLogReader and listLogReaders, relayed
// and direct, asking and answering as the Go client does; a download naming
// one file by id; NOT_A_LOG_READER as a RefusedError on both paths.

const key = unhex("55".repeat(32));
const r1 = "0193a8f0-6c1e-7a00-8000-00000000000b";
const r2 = "0193a8f0-6c1e-7a00-8000-00000000000c";
const owner = "11111111-2222-4333-8444-555555555555";
const zgkv = new TextEncoder().encode("zg-kv");
const app = new TextEncoder().encode("app");

describe("log readers", () => {
  let fake: FakeRelayer;
  afterEach(async () => { await fake?.close(); });

  // relayed is a client whose calls go through a fake relayer.
  async function relayed(c = new FakeCluster([[1]])) {
    fake = new FakeRelayer();
    const relayer = new RelayerClient(relayerURL(await fake.start()), fake.domain, key, fast);
    return StorageClient.fromParts({ env: c.env(fast), key, relayer, close: () => relayer.close() });
  }

  it("grants, revokes and lists log readers over the relayer", async () => {
    const sdk = await relayed();
    expect(await sdk.grantLogReader(r1, { label: "zg-kv" })).toEqual({ reader: r1, label: zgkv, createdAt: new Date(1_790_000_000_000) });
    await sdk.grantLogReader(r2, { label: app });
    // The fake recovers each signer from the statement over the request's
    // reader and label: the key's address means both were signed.
    expect(fake.logReaderAsks).toEqual([
      { user: addressOf(key), method: "PUT", reader: r1, query: "label=7a672d6b76" },
      { user: addressOf(key), method: "PUT", reader: r2, query: "label=617070" },
    ]);
    expect(await sdk.listLogReaders()).toEqual([
      { reader: r1, label: zgkv, createdAt: new Date(1_790_000_000_000) },
      { reader: r2, label: app, createdAt: new Date(1_790_000_001_000) },
    ]);
    expect(await sdk.revokeLogReader(r1, { label: zgkv })).toBe(true);
    expect(await sdk.revokeLogReader(r1, { label: zgkv })).toBe(false);
    expect((await sdk.listLogReaders()).map((x) => x.reader)).toEqual([r2]);
    expect(fake.calls).toEqual(["grant log reader", "grant log reader", "log readers", "revoke log reader", "revoke log reader", "log readers"]);
    await sdk.close();
  });

  it("grants, revokes and lists log readers direct", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = StorageClient.fromParts({ env: c.env(fast), key, close: async () => {} });
    expect(await sdk.grantLogReader(r1, { label: zgkv })).toEqual({ reader: r1, label: zgkv, createdAt: new Date(1_700_000_000_000) });
    await sdk.grantLogReader(r2, { label: "app" });
    expect(await sdk.listLogReaders()).toEqual([
      { reader: r1, label: zgkv, createdAt: new Date(1_700_000_000_000) },
      { reader: r2, label: app, createdAt: new Date(1_700_000_001_000) },
    ]);
    expect(await sdk.revokeLogReader(r1, { label: "zg-kv" })).toBe(true);
    expect(await sdk.revokeLogReader(r1, { label: "zg-kv" })).toBe(false);
    const user = addressOf(key);
    expect(c.logReaderCalls).toEqual([
      { call: "GrantLogReader", user, reader: r1, label: zgkv },
      { call: "GrantLogReader", user, reader: r2, label: app },
      { call: "ListLogReaders", user, reader: "", label: new Uint8Array() },
      { call: "RevokeLogReader", user, reader: r1, label: zgkv },
      { call: "RevokeLogReader", user, reader: r1, label: zgkv },
    ]);
  });

  it("listLogReaders walks every page", async () => {
    const readers = [r1, r2, "0193a8f0-6c1e-7a00-8000-00000000000d"];
    const listed = readers.flatMap((r) => [[r, "app"], [r, "zg-kv"]]);
    const c = new FakeCluster([[1]]);
    c.logReadersPageSize = 2;
    const direct = StorageClient.fromParts({ env: c.env(fast), key, close: async () => {} });
    for (const r of readers) for (const label of ["app", "zg-kv"]) await direct.grantLogReader(r, { label });
    expect((await direct.listLogReaders()).map((x) => [x.reader, new TextDecoder().decode(x.label)])).toEqual(listed);
    expect(c.logReaderCalls.filter((x) => x.call === "ListLogReaders").map((x) => [x.reader, new TextDecoder().decode(x.label)]))
      .toEqual([["", ""], [r1, "zg-kv"], [r2, "zg-kv"]]);

    const sdk = await relayed();
    fake.logReadersPageSize = 2;
    for (const r of readers) for (const label of ["app", "zg-kv"]) await sdk.grantLogReader(r, { label });
    expect((await sdk.listLogReaders()).map((x) => [x.reader, new TextDecoder().decode(x.label)])).toEqual(listed);
    expect(fake.listLogReaderAsks).toEqual(["", `afterReader=${r1}&afterLabel=7a672d6b76`, `afterReader=${r2}&afterLabel=7a672d6b76`]);
    // A page that says more follow and names none is the relayer's fault.
    fake.onLogReadersPage = (a) => { a.readers = []; a.more = true; };
    await expect(sdk.listLogReaders()).rejects.toThrow(StorageError);
    await sdk.close();
  });

  it("refuses bad arguments and a client without userKey, before sending anything", async () => {
    const c = new FakeCluster([[1]]);
    const sdk = await relayed(c);
    await expect(sdk.grantLogReader(r1, { label: "" })).rejects.toThrow(UsageError);
    await expect(sdk.grantLogReader(r1, { label: "k".repeat(33) })).rejects.toThrow(UsageError);
    await expect(sdk.revokeLogReader(r1, { label: new Uint8Array() })).rejects.toThrow(UsageError);
    const anon = StorageClient.fromParts({ env: c.env(fast), key: undefined, close: async () => {} });
    await expect(anon.grantLogReader(r1, { label: zgkv })).rejects.toThrow(new UsageError("grantLogReader needs userKey"));
    await expect(anon.revokeLogReader(r1, { label: zgkv })).rejects.toThrow(UsageError);
    await expect(anon.listLogReaders()).rejects.toThrow(UsageError);
    expect([c.calls, fake.calls]).toEqual([[], []]);
    await sdk.close();
  });

  it("downloads one file by id, the owner and the id on every ask", async () => {
    const sdk = await relayed();
    await fake.addHotNode(7n);
    const data = new Uint8Array(10).fill(3);
    const u = fake.serve(data);
    const out = join(await mkdtemp(join(tmpdir(), "logreader-")), "out");
    await sdk.download(u.dataHash, out, { owner, fileId: 42n });
    expect(new Uint8Array(await readFile(out))).toEqual(data);
    expect(fake.ticketAsks).toEqual([expect.objectContaining({ anonymous: false, owner, fileId: 42n })]);
    await sdk.close();
  });

  it("answers NOT_A_LOG_READER as a RefusedError, relayed and direct", async () => {
    const sdk = await relayed();
    fake.uploadsRefusal = { status: 403, code: "PermissionDenied", reason: "NOT_A_LOG_READER", retry: false };
    const relayedErr = await sdk.listUploads({ label: zgkv }).catch((e) => e);
    expect(relayedErr).toBeInstanceOf(RefusedError);
    expect(relayedErr).toMatchObject({ code: Code.PermissionDenied, reason: "NOT_A_LOG_READER", retry: false });
    expect(fake.calls).toEqual(["list uploads"]);
    await sdk.close();

    const c = new FakeCluster([[1]]);
    c.listUploadsError = layoutRefused(LayoutReason.NOT_A_LOG_READER, false, Code.PermissionDenied);
    const direct = StorageClient.fromParts({ env: c.env(fast), key, close: async () => {} });
    const directErr = await direct.listUploads({ label: zgkv, owner }).catch((e) => e);
    expect(directErr).toBeInstanceOf(RefusedError);
    expect(directErr).toMatchObject({ code: Code.PermissionDenied, reason: "NOT_A_LOG_READER", retry: false });
  });
});
