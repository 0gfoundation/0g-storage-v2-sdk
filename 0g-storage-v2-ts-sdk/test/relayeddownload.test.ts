import { afterEach, describe, expect, it } from "vitest";
import { IntegrityError, NoSuchFileError, StorageError } from "../src/errors.js";
import type { Sink } from "../src/download.js";
import { downloadRelayed } from "../src/relayeddownload.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import type { Tuning } from "../src/tuning.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer } from "./support/relayer.js";
import { unhex } from "./support/vectors.js";

const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);

const closers: (() => Promise<void>)[] = [];
afterEach(async () => { for (const c of closers.splice(0)) await c(); });

// collector is a sink keeping what it is given.
function collector() {
  const parts: Uint8Array[] = [];
  const sink: Sink = { write: async (b) => { parts.push(b.slice()); } };
  return { sink, got: () => new Uint8Array(Buffer.concat(parts)) };
}

// relayed is a fake relayer serving data, and a download of it through the
// relayer.
async function relayed(data: Uint8Array, tuning: Partial<Tuning> = {}) {
  const fake = new FakeRelayer();
  await fake.start();
  const t: Tuning = { ...fast, ...tuning };
  const r = new RelayerClient(relayerURL(fake.url), fake.domain, undefined, t);
  closers.push(async () => { await r.close(); await fake.close(); });
  const u = fake.serve(data);
  const down = async (sink: Sink = collector().sink, sized?: (size: bigint) => void) => downloadRelayed(r, u.dataHash, sink, t, {}, sized);
  return { fake, u, r, t, down };
}

describe("downloadRelayed", () => {
  it("writes what the relayer streams once it hashes to the data hash; other bytes are an IntegrityError", async () => {
    const data = bytes(10);
    const { fake, down } = await relayed(data);
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.calls).toEqual(["info", "download"]);

    fake.onDownload = () => ({ body: bytes(10, 2) });
    await expect(down()).rejects.toThrow(IntegrityError);
  });

  it("resumes a cut stream with Range and If-Match naming the first answer's ETag", async () => {
    const data = bytes(10);
    const { fake, down } = await relayed(data);
    fake.onDownload = (n) => (n === 0 ? { cutAt: 7 } : undefined);
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    const etag = `"${Buffer.from(fake.uploads[0]!.dataHash).toString("hex")}"`;
    // Resumed from the byte it was cut at, the 7th unless the cut lost some.
    expect(fake.downloads).toEqual([{}, { range: expect.stringMatching(/^bytes=[1-7]-$/), ifMatch: etag }]);
  });

  it("fails a resume finding other content, whether the relayer refuses its If-Match or answers another ETag", async () => {
    const { fake, down } = await relayed(bytes(10));
    fake.onDownload = (n) => (n === 0 ? { cutAt: 7, etag: '"first"' } : undefined);
    await expect(down()).rejects.toThrow(IntegrityError);
    expect(fake.downloads).toHaveLength(2);

    fake.downloads.length = 0;
    fake.onDownload = (n) => (n === 0 ? { cutAt: 7 } : { etag: '"other"', ignoreIfMatch: true });
    await expect(down()).rejects.toThrow(/other content/);
    expect(fake.downloads).toHaveLength(2);
  });

  it("resumes a stream silent for relayerBodyIdleMs, long before the relayer would let it go", async () => {
    const data = bytes(10);
    const { fake, down } = await relayed(data, { relayerBodyIdleMs: 100 });
    fake.onDownload = (n) => (n === 0 ? { stallAt: 5 } : undefined);
    const c = collector();
    const start = Date.now();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(Date.now() - start).toBeLessThan(2_000);
    expect(fake.downloads[1]).toMatchObject({ range: "bytes=5-" });
  });

  it("never reads past the file: an answer declaring more is refused before it is read, one without a length once it runs past; neither is resumed", async () => {
    const { fake, down } = await relayed(bytes(10));
    fake.onDownload = () => ({ length: 11, body: bytes(11) });
    const c = collector();
    await expect(down(c.sink)).rejects.toThrow(StorageError);
    expect(c.got()).toHaveLength(0);
    expect(fake.downloads).toHaveLength(1);

    fake.downloads.length = 0;
    fake.onDownload = () => ({ length: -1, body: bytes(12) });
    const d = collector();
    await expect(down(d.sink)).rejects.toThrow(/past/);
    expect(d.got().length).toBeLessThanOrEqual(10);
    expect(fake.downloads).toHaveLength(1);
  });

  it("ends at once when its sink fails: no cut, and asking the relayer again could not mend it", async () => {
    const { fake, down } = await relayed(bytes(10));
    const full = new Error("no space left on device");
    await expect(down({ write: async () => { throw full; } })).rejects.toBe(full);
    expect(fake.downloads).toHaveLength(1);
  });

  it("gives up once resumes have brought no byte for controlPlaneWaitMs", async () => {
    const { fake, down } = await relayed(bytes(10));
    fake.onDownload = () => ({ cutAt: 0 });
    const err = await down().catch((e) => e);
    expect(err).toBeInstanceOf(StorageError);
    expect(err.message).toMatch(/at byte 0 of 10/);
    expect(fake.downloads.length).toBeGreaterThan(1);
  });

  it("shows sized the file's size before any byte is asked for, and stops when it refuses it", async () => {
    const { fake, down } = await relayed(bytes(10));
    const sizes: bigint[] = [];
    await down(collector().sink, (s) => sizes.push(s));
    expect(sizes).toEqual([10n]);
    const tooBig = new Error("too big");
    fake.downloads.length = 0;
    await expect(down(collector().sink, () => { throw tooBig; })).rejects.toBe(tooBig);
    expect(fake.downloads).toHaveLength(0);
  });

  it("is a NoSuchFileError for a file the relayer does not serve", async () => {
    const { r, t } = await relayed(bytes(10));
    await expect(downloadRelayed(r, unhex("ab".repeat(32)), collector().sink, t)).rejects.toThrow(NoSuchFileError);
  });

  it("reads an empty file", async () => {
    const { down } = await relayed(new Uint8Array());
    const c = collector();
    await down(c.sink);
    expect(c.got()).toHaveLength(0);
  });

  it("reports progress once per chunk, as the direct path does, and none for an empty file", async () => {
    const { fake, u, r, t } = await relayed(bytes(10)); // 3 chunks of 4 bytes
    fake.onDownload = () => ({ split: [1, 1, 1, 1, 1, 1, 1] });
    const seen: number[] = [];
    await downloadRelayed(r, u.dataHash, collector().sink, t, { onProgress: (p) => seen.push(p.chunksDone) });
    expect(seen).toEqual([1, 2, 3]);
    const empty = fake.serve(new Uint8Array());
    fake.onDownload = undefined;
    const none: number[] = [];
    await downloadRelayed(r, empty.dataHash, collector().sink, t, { onProgress: (p) => none.push(p.chunksDone) });
    expect(none).toEqual([]);
  });

  it("finishes a stream cut after its last byte, without asking for the bytes after it", async () => {
    const data = bytes(10);
    const { fake, down } = await relayed(data);
    fake.onDownload = () => ({ length: -1, cutAt: 10 });
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.downloads).toHaveLength(1);
  });

  it("is a NoSuchFileError for a file deleted between its info and its stream", async () => {
    const { fake, down } = await relayed(bytes(10));
    fake.onDownload = () => ({ gone: true });
    await expect(down()).rejects.toThrow(NoSuchFileError);
  });

  it("does not resume a stream whose answer named no ETag: a resume could not ask for the same content", async () => {
    const { fake, down } = await relayed(bytes(10));
    fake.onDownload = () => ({ cutAt: 7, noEtag: true });
    await expect(down()).rejects.toThrow(/cut/);
    expect(fake.downloads).toHaveLength(1);
  });

  it("stops at once when the caller aborts mid-stream, with the caller's reason, and asks nothing more", async () => {
    const { fake, u, r, t } = await relayed(bytes(10), { relayerBodyIdleMs: 10_000 });
    fake.onDownload = () => ({ stallAt: 5 });
    const ac = new AbortController();
    const why = new Error("the caller gave up");
    setTimeout(() => ac.abort(why), 50);
    const start = Date.now();
    await expect(downloadRelayed(r, u.dataHash, collector().sink, t, { signal: ac.signal })).rejects.toBe(why);
    expect(Date.now() - start).toBeLessThan(2_000);
    expect(fake.downloads).toHaveLength(1);
  });
});
