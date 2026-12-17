import { afterEach, describe, expect, it } from "vitest";
import { IntegrityError, StorageError } from "../src/errors.js";
import type { Sink } from "../src/sink.js";
import { downloadHot } from "../src/hot.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import type { Tuning } from "../src/tuning.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer } from "./support/relayer.js";
import { unhex } from "./support/vectors.js";

const key = unhex("66".repeat(32));
const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);

const closers: (() => Promise<void>)[] = [];
afterEach(async () => { for (const c of closers.splice(0)) await c(); });

// collector is a sink keeping what it is given.
function collector() {
  const parts: Uint8Array[] = [];
  const sink: Sink = { write: async (b) => { parts.push(b.slice()); } };
  return { sink, got: () => new Uint8Array(Buffer.concat(parts)) };
}

// hot is a fake relayer serving data from hot node 7, and a hot download
// of it, its tickets signed with key: a RelayedDownload, whose rules these
// tests pin, over hot nodes.
async function hot(data: Uint8Array, tuning: Partial<Tuning> = {}) {
  const fake = new FakeRelayer();
  await fake.start();
  await fake.addHotNode(7n);
  const t: Tuning = { ...fast, ...tuning };
  const r = new RelayerClient(relayerURL(fake.url), fake.domain, key, t);
  closers.push(async () => { await r.close(); await fake.close(); });
  const u = fake.serve(data);
  const down = async (sink: Sink = collector().sink, sized?: (size: bigint) => void) => downloadHot(r, u.dataHash, sink, t, {}, sized);
  return { fake, u, r, t, down };
}

describe("RelayedDownload over hot nodes", () => {
  it("writes what the relayer streams once it hashes to the data hash; other bytes are an IntegrityError", async () => {
    const data = bytes(10);
    const { fake, down } = await hot(data);
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.calls).toEqual(["ticket"]);

    fake.onHotGet = () => ({ body: bytes(10, 2) });
    await expect(down()).rejects.toThrow(IntegrityError);
  });

  it("resumes a cut stream with Range and If-Match naming the first answer's ETag", async () => {
    const data = bytes(10);
    const { fake, down } = await hot(data);
    fake.onHotGet = (_p, n) => (n === 0 ? { cutAt: 7 } : undefined);
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    const etag = `"${Buffer.from(fake.uploads[0]!.dataHash).toString("hex")}"`;
    // Resumed from the byte it was cut at, the 7th unless the cut lost some.
    expect(fake.hotGets).toEqual([{ provider: 7n }, { provider: 7n, range: expect.stringMatching(/^bytes=[1-7]-$/), ifMatch: etag }]);
  });

  it("fails a resume finding other content, whether the relayer refuses its If-Match or answers another ETag", async () => {
    const { fake, down } = await hot(bytes(10));
    fake.onHotGet = (_p, n) => (n === 0 ? { cutAt: 7, etag: '"first"' } : undefined);
    await expect(down()).rejects.toThrow(IntegrityError);
    expect(fake.hotGets).toHaveLength(2);

    fake.hotGets.length = 0;
    fake.onHotGet = (_p, n) => (n === 0 ? { cutAt: 7 } : { etag: '"other"', ignoreIfMatch: true });
    await expect(down()).rejects.toThrow(/other content/);
    expect(fake.hotGets).toHaveLength(2);
  });

  it("resumes a stream silent for relayerBodyIdleMs, long before the relayer would let it go", async () => {
    const data = bytes(10);
    const { fake, down } = await hot(data, { relayerBodyIdleMs: 100 });
    fake.onHotGet = (_p, n) => (n === 0 ? { stallAt: 5 } : undefined);
    const c = collector();
    const start = Date.now();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(Date.now() - start).toBeLessThan(2_000);
    expect(fake.hotGets[1]).toMatchObject({ range: "bytes=5-" });
  });

  it("never reads past the file: an answer declaring more is refused before it is read, one without a length once it runs past; neither is resumed", async () => {
    const { fake, down } = await hot(bytes(10));
    fake.onHotGet = () => ({ length: 11, body: bytes(11) });
    const c = collector();
    await expect(down(c.sink)).rejects.toThrow(StorageError);
    expect(c.got()).toHaveLength(0);
    expect(fake.hotGets).toHaveLength(1);

    fake.hotGets.length = 0;
    fake.onHotGet = () => ({ length: -1, body: bytes(12) });
    const d = collector();
    await expect(down(d.sink)).rejects.toThrow(/past/);
    expect(d.got().length).toBeLessThanOrEqual(10);
    expect(fake.hotGets).toHaveLength(1);
  });

  it("ends at once when its sink fails: no cut, and asking the relayer again could not mend it", async () => {
    const { fake, down } = await hot(bytes(10));
    const full = new Error("no space left on device");
    await expect(down({ write: async () => { throw full; } })).rejects.toBe(full);
    expect(fake.hotGets).toHaveLength(1);
  });

  it("shows sized the file's size before any byte is asked for, and stops when it refuses it", async () => {
    const { fake, down } = await hot(bytes(10));
    const sizes: bigint[] = [];
    await down(collector().sink, (s) => sizes.push(s));
    expect(sizes).toEqual([10n]);
    const tooBig = new Error("too big");
    fake.hotGets.length = 0;
    await expect(down(collector().sink, () => { throw tooBig; })).rejects.toBe(tooBig);
    expect(fake.hotGets).toHaveLength(0);
  });

  it("reads an empty file", async () => {
    const { down } = await hot(new Uint8Array());
    const c = collector();
    await down(c.sink);
    expect(c.got()).toHaveLength(0);
  });

  it("reports progress once per chunk, and none for an empty file", async () => {
    const { fake, u, r, t } = await hot(bytes(10)); // 3 chunks of 4 bytes
    fake.onHotGet = () => ({ split: [1, 1, 1, 1, 1, 1, 1] });
    const seen: number[] = [];
    await downloadHot(r, u.dataHash, collector().sink, t, { onProgress: (p) => seen.push(p.chunksDone) });
    expect(seen).toEqual([1, 2, 3]);
    const empty = fake.serve(new Uint8Array());
    fake.onHotGet = undefined;
    const none: number[] = [];
    await downloadHot(r, empty.dataHash, collector().sink, t, { onProgress: (p) => none.push(p.chunksDone) });
    expect(none).toEqual([]);
  });

  it("finishes a stream cut after its last byte, without asking for the bytes after it", async () => {
    const data = bytes(10);
    const { fake, down } = await hot(data);
    fake.onHotGet = () => ({ length: -1, cutAt: 10 });
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.hotGets).toHaveLength(1);
  });

  it("does not resume a stream whose answer named no ETag: a resume could not ask for the same content", async () => {
    const { fake, down } = await hot(bytes(10));
    fake.onHotGet = () => ({ cutAt: 7, noEtag: true });
    await expect(down()).rejects.toThrow(/cut/);
    expect(fake.hotGets).toHaveLength(1);
  });

  it("stops at once when the caller aborts mid-stream, with the caller's reason, and asks nothing more", async () => {
    const { fake, u, r, t } = await hot(bytes(10), { relayerBodyIdleMs: 10_000 });
    fake.onHotGet = () => ({ stallAt: 5 });
    const ac = new AbortController();
    const why = new Error("the caller gave up");
    setTimeout(() => ac.abort(why), 50);
    const start = Date.now();
    await expect(downloadHot(r, u.dataHash, collector().sink, t, { signal: ac.signal })).rejects.toBe(why);
    expect(Date.now() - start).toBeLessThan(2_000);
    expect(fake.hotGets).toHaveLength(1);
  });
});
