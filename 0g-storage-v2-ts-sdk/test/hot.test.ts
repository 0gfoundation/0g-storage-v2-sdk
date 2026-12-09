import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import type { Sink } from "../src/download.js";
import { IntegrityError, NoSuchFileError, RelayerError, StorageError } from "../src/errors.js";
import { downloadHot } from "../src/hot.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import type { Tuning } from "../src/tuning.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer, type DownloadPlan, type Refusal } from "./support/relayer.js";
import { hex, unhex } from "./support/vectors.js";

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

// hot is a fake relayer handing tickets for hot nodes of providers, serving
// data, and a hot download of it signed with the test key.
async function hot(data: Uint8Array, providers: bigint[], tuning: Partial<Tuning> = {}) {
  const fake = new FakeRelayer();
  await fake.start();
  for (const p of providers) await fake.addHotNode(p);
  const t: Tuning = { ...fast, ...tuning };
  const r = new RelayerClient(relayerURL(fake.url), fake.domain, key, t);
  closers.push(async () => { await r.close(); await fake.close(); });
  const u = fake.serve(data);
  const etag = `"${hex(u.dataHash)}"`;
  const down = async (sink: Sink = collector().sink, sized?: (size: bigint) => void) => downloadHot(r, u.dataHash, sink, t, {}, sized);
  return { fake, u, r, t, etag, down };
}

describe("downloadHot", () => {
  it("reads a file whole from the ticket's node, the ticket signed as the user's HotDownload, the bytes checked against the data hash", async () => {
    const data = bytes(10);
    const { fake, down } = await hot(data, [7n]);
    const c = collector();
    const sizes: bigint[] = [];
    await down(c.sink, (s) => sizes.push(s));
    expect([c.got(), sizes]).toEqual([data, [10n]]);
    expect(fake.ticketAsks).toEqual([{ user: addressOf(key), avoid: [] }]);
    expect(fake.hotGets).toEqual([{ provider: 7n }]);
    expect(fake.calls).toEqual(["ticket"]);

    fake.onHotGet = () => ({ body: bytes(10, 2) });
    await expect(down()).rejects.toThrow(IntegrityError);
  });

  it("resumes a stream the node cuts on the same ticket URL, from the byte it reached, against the first answer's ETag", async () => {
    const data = bytes(10);
    const { fake, etag, down } = await hot(data, [7n, 8n]);
    fake.onHotGet = (_p, n) => (n === 0 ? { cutAt: 7 } : undefined);
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.hotGets).toEqual([{ provider: 7n }, { provider: 7n, range: expect.stringMatching(/^bytes=[1-7]-$/), ifMatch: etag }]);
    expect(fake.ticketAsks).toHaveLength(1);
  });

  const refuse = (status: number, reason: string, code = "Unavailable"): DownloadPlan => ({ refuse: { status, code, reason } });

  it.each<[string, DownloadPlan[]]>([
    ["dies mid-stream", [{ cutAt: 7 }, { hangUp: true }]],
    ["is at capacity", [refuse(503, "AT_CAPACITY")]],
    ["holds the downloader's streams", [{ refuse: { status: 429, code: "ResourceExhausted", reason: "RATE_LIMITED", retry: true } }]],
    ["refuses the ticket", [refuse(401, "TICKET_INVALID", "PermissionDenied")]],
    ["answers its headers, then nothing", [{ stallAt: 0 }]],
  ])("leaves a node that %s for the next in rank, on a new ticket avoiding it, and resumes there", async (name, first) => {
    const data = bytes(10);
    const { fake, etag, down } = await hot(data, [7n, 8n], { relayerBodyIdleMs: 100 });
    let gets = 0;
    fake.onHotGet = (p) => (p === 7n ? first[Math.min(++gets, first.length) - 1] : undefined);
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.ticketAsks.map((a) => a.avoid)).toEqual([[], [7n]]);
    // Once an answer named its ETag, every later request is made against it.
    const want = { "dies mid-stream": { provider: 8n, range: expect.stringMatching(/^bytes=[1-7]-$/), ifMatch: etag }, "answers its headers, then nothing": { provider: 8n, ifMatch: etag } };
    expect(fake.hotGets.at(-1)).toEqual(want[name as keyof typeof want] ?? { provider: 8n });
  });

  it("renews a ticket that expires once it brought bytes, or past its expiry by the client's clock, for the same node, not counted as failing; one expired before a byte is the node's failure", async () => {
    const data = bytes(10);
    const expired = refuse(401, "TICKET_EXPIRED", "PermissionDenied");
    const a = await hot(data, [7n, 8n]);
    const plans: (DownloadPlan | undefined)[] = [{ cutAt: 7 }, expired];
    a.fake.onHotGet = () => plans.shift();
    await a.down();
    expect([a.fake.ticketAsks.map((t) => t.avoid), a.fake.hotGets.map((g) => g.provider)]).toEqual([[[], []], [7n, 7n, 7n]]);

    const b = await hot(data, [7n, 8n]);
    b.fake.onHotGet = (p) => (p === 7n ? expired : undefined);
    await b.down();
    expect(b.fake.hotGets.map((g) => g.provider)).toEqual([7n, 8n]);

    // A ticket asked for, then used once the client's own clock has passed
    // its expiry: the wait was the caller's, not the node's.
    const c = await hot(data, [7n, 8n]);
    let later = 0;
    const r = new RelayerClient(relayerURL(c.fake.url), c.fake.domain, key, c.t, () => Date.now() + later);
    closers.push(() => r.close());
    const late: (DownloadPlan | undefined)[] = [expired];
    c.fake.onHotGet = () => late.shift();
    await downloadHot(r, c.u.dataHash, collector().sink, c.t, {}, () => { later = 2 * 3_600_000; });
    expect([c.fake.ticketAsks.map((t) => t.avoid), c.fake.hotGets.map((g) => g.provider)]).toEqual([[[], []], [7n, 7n]]);
  });

  it("renews a ticket refused as spent once it brought bytes, for the same node, not counted as failing; a fresh one refused so is the node's failure; a ticket capped below its file is malformed", async () => {
    const data = bytes(10);
    const spent = refuse(416, "TICKET_EXHAUSTED", "ResourceExhausted");
    const a = await hot(data, [7n, 8n]);
    const plans: (DownloadPlan | undefined)[] = [{ cutAt: 7 }, spent];
    a.fake.onHotGet = () => plans.shift();
    await a.down();
    expect([a.fake.ticketAsks.map((t) => t.avoid), a.fake.hotGets.map((g) => g.provider)]).toEqual([[[], []], [7n, 7n, 7n]]);

    const b = await hot(data, [7n, 8n]);
    b.fake.onHotGet = (p) => (p === 7n ? spent : undefined);
    await b.down();
    expect(b.fake.hotGets.map((g) => g.provider)).toEqual([7n, 8n]);

    const c = await hot(data, [7n]);
    c.fake.onTicketed = (t) => { t.maxBytes = Number(t.fileSize) - 1; };
    await expect(c.down()).rejects.toThrow(/malformed/);
  });

  it.each([[undefined, [7n, 8n, 9n]], [2, [7n, 8n]]])("tries at most hotProviders (%s) nodes, then fails naming the last failure and the free path", async (hotProviders, tried) => {
    const { fake, down } = await hot(bytes(10), [7n, 8n, 9n, 10n], hotProviders === undefined ? {} : { hotProviders });
    fake.onHotGet = () => refuse(503, "AT_CAPACITY");
    const err = await down().catch((e) => e);
    expect(err).toMatchObject({ status: 503, answer: { reason: "AT_CAPACITY" } });
    expect(err.message).toContain(`hot nodes tried: ${tried.length}`);
    expect(err.message).toContain("without hot");
    expect(fake.hotGets.map((g) => g.provider)).toEqual(tried);
    expect(fake.ticketAsks).toHaveLength(tried.length);
  });

  it("is refused for a verdict's stop (402), or no hot node to try, naming the free path, and reads nothing in its place", async () => {
    for (const r of [{ status: 402, code: "FailedPrecondition", reason: "ACCOUNT", accountReason: "no_funds" }, { status: 402, code: "FailedPrecondition", reason: "ACCOUNT", accountReason: "account_budget" }] satisfies Refusal[]) {
      const { fake, down } = await hot(bytes(10), [7n]);
      fake.onTicket = () => r;
      const err = await down().catch((e) => e);
      expect(err).toBeInstanceOf(RelayerError);
      expect(err).toMatchObject({ status: 402, answer: { reason: r.reason, accountReason: r.accountReason } });
      expect(err.message).toContain("without hot");
      expect(fake.ticketAsks).toHaveLength(1);
    }
    const none = await hot(bytes(10), []);
    await expect(none.down()).rejects.toThrow(/NO_HOT_NODE.*without hot/);

    const last = await hot(bytes(10), [7n]);
    last.fake.onHotGet = () => ({ hangUp: true });
    const err = await last.down().catch((e) => e);
    expect(err).toMatchObject({ status: 503, answer: { reason: "NO_HOT_NODE" } });
    expect(err.message).toContain("without hot");
    expect(last.fake.calls).not.toContain("download");
  });

  it("is a NoSuchFileError for a file the relayer does not serve, and fails a new ticket for another size as malformed", async () => {
    const { fake, r, t, down } = await hot(bytes(10), [7n, 8n]);
    await expect(downloadHot(r, unhex("ab".repeat(32)), collector().sink, t)).rejects.toThrow(NoSuchFileError);
    fake.onHotGet = (p) => (p === 7n ? refuse(503, "AT_CAPACITY") : undefined);
    fake.onTicketed = (tk) => { if (fake.ticketAsks.length > 1) tk.fileSize = 11; };
    await expect(down()).rejects.toThrow(StorageError);
  });

  it("leaves a node that never answers its headers for the next once hotHeaderTimeoutMs passes, not the relayer's timeout", async () => {
    const data = bytes(10);
    const { fake, down } = await hot(data, [7n, 8n], { hotHeaderTimeoutMs: 200, relayerTimeoutMs: 3_600_000 });
    fake.onHotGet = (p) => (p === 7n ? { mute: true } : undefined);
    const c = collector();
    const start = Date.now();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(Date.now() - start).toBeLessThan(3_000);
    expect(fake.hotGets.map((g) => g.provider)).toEqual([7n, 8n]);
  });
});
