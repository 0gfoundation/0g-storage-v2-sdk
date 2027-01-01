import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import type { Sink } from "../src/sink.js";
import { Code, IntegrityError, NoSuchFileError, OwnerCannotPayError, RefusedError, RelayerError, StorageError, publicError } from "../src/errors.js";
import { downloadHot } from "../src/hot.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import type { Tuning } from "../src/tuning.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer, type DownloadPlan, type Refusal } from "./support/relayer.js";
import { hex, unhex } from "./support/vectors.js";

const key = unhex("66".repeat(32));
const GRANT = "G".repeat(152);
const OWNER = "11111111-2222-4333-8444-555555555555";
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
    expect(fake.ticketAsks).toEqual([expect.objectContaining({ user: addressOf(key), anonymous: false, avoid: [] })]);
    expect(fake.hotGets).toEqual([{ provider: 7n }]);
    expect(fake.calls).toEqual(["ticket"]);

    fake.onHotGet = () => ({ body: bytes(10, 2) });
    await expect(down()).rejects.toThrow(IntegrityError);
  });

  it("resumes a download the node cuts on the same ticket URL, from the byte it reached, against the first answer's ETag", async () => {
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
    ["dies mid-download", [{ cutAt: 7 }, { hangUp: true }]],
    ["is at capacity", [refuse(503, "AT_CAPACITY")]],
    ["is at the downloader's download cap past the hot wait", [{ refuse: { status: 429, code: "ResourceExhausted", reason: "RATE_LIMITED", retry: true } }]],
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
    // A 429 is waited out on the one ticket until fast's hotWaitMs ends.
    if (name.includes("download cap")) expect(fake.hotGets.filter((g) => g.provider === 7n).length).toBeGreaterThan(1);
    // Once an answer named its ETag, every later request is made against it.
    const want = { "dies mid-download": { provider: 8n, range: expect.stringMatching(/^bytes=[1-7]-$/), ifMatch: etag }, "answers its headers, then nothing": { provider: 8n, ifMatch: etag } };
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

  it.each([[undefined, [7n, 8n, 9n]], [2, [7n, 8n]]])("tries at most hotProviders (%s) nodes, then fails naming the last failure and no other path", async (hotProviders, tried) => {
    const { fake, down } = await hot(bytes(10), [7n, 8n, 9n, 10n], hotProviders === undefined ? {} : { hotProviders });
    fake.onHotGet = () => refuse(503, "AT_CAPACITY");
    const err = await down().catch((e) => e);
    expect(err).toMatchObject({ status: 503, answer: { reason: "AT_CAPACITY" } });
    expect(err.message).toContain(`hot node failures: ${tried.length}`);
    expect(err.message).not.toContain("without hot");
    expect(err.message).not.toContain("free");
    expect(fake.hotGets.map((g) => g.provider)).toEqual(tried);
    expect(fake.ticketAsks).toHaveLength(tried.length);
  });

  it("is refused for a verdict's stop (402), or no hot node to try, naming no other path, and reads nothing in its place", async () => {
    for (const r of [{ status: 402, code: "FailedPrecondition", reason: "ACCOUNT", accountReason: "no_funds" }, { status: 402, code: "FailedPrecondition", reason: "ACCOUNT", accountReason: "account_budget" }] satisfies Refusal[]) {
      const { fake, down } = await hot(bytes(10), [7n]);
      fake.onTicket = () => r;
      const err = await down().catch((e) => e);
      expect(err).toBeInstanceOf(RelayerError);
      expect(err).toMatchObject({ status: 402, answer: { reason: r.reason, accountReason: r.accountReason } });
      expect(err.message).not.toContain("without hot");
      expect(err.message).not.toContain("free");
      expect(fake.ticketAsks).toHaveLength(1);
    }
    const none = await hot(bytes(10), []);
    const noNode = await none.down().catch((e) => e);
    expect(noNode.message).toMatch(/NO_HOT_NODE/);
    expect(noNode.message).not.toContain("without hot");

    const last = await hot(bytes(10), [7n]);
    last.fake.onHotGet = () => ({ hangUp: true });
    const err = await last.down().catch((e) => e);
    expect(err).toMatchObject({ status: 503, answer: { reason: "NO_HOT_NODE" } });
    expect(err.message).not.toContain("without hot");
  });

  it("renews a ticket with the same grant, owner and list, avoiding the node that failed", async () => {
    const data = bytes(10);
    const { fake, r, t, u } = await hot(data, [7n, 8n]);
    fake.onHotGet = (p) => (p === 7n ? { hangUp: true } : undefined);
    const ask = { grant: GRANT, owner: OWNER, objectList: Uint8Array.of(1, 2, 3) };
    const c = collector();
    await downloadHot(r, u.dataHash, c.sink, t, {}, undefined, ask);
    expect(c.got()).toEqual(data);
    expect(fake.ticketAsks).toEqual([
      expect.objectContaining({ anonymous: false, avoid: [], ...ask }),
      expect.objectContaining({ anonymous: false, avoid: [7n], ...ask }),
    ]);
  });

  it("reads anonymously without a key, every ask unsigned and carrying the grant", async () => {
    const data = bytes(10);
    const { fake, t, u } = await hot(data, [7n]);
    const anon = new RelayerClient(relayerURL(fake.url), fake.domain, undefined, t);
    closers.push(() => anon.close());
    const c = collector();
    await downloadHot(anon, u.dataHash, c.sink, t, {}, undefined, { grant: GRANT });
    expect(c.got()).toEqual(data);
    expect(fake.ticketAsks).toEqual([expect.objectContaining({ anonymous: true, avoid: [], grant: GRANT })]);
    expect(fake.calls).toEqual(["ticket"]);
  });

  it("checks an anonymous whole download against the data hash: other bytes are an IntegrityError", async () => {
    const data = bytes(64 << 10);
    const { fake, t, u } = await hot(data, [7n]);
    const anon = new RelayerClient(relayerURL(fake.url), fake.domain, undefined, t);
    closers.push(() => anon.close());
    const altered = data.slice();
    altered[3 * 4096 + 5]! ^= 1;
    fake.onHotGet = () => ({ body: altered });
    await expect(downloadHot(anon, u.dataHash, collector().sink, t, {}, undefined, { grant: GRANT })).rejects.toThrow(IntegrityError);
    expect(fake.ticketAsks.every((a) => a.anonymous)).toBe(true);
  });

  it("maps an owner who cannot pay and a grant refused as invalid, naming no other path", async () => {
    const { fake, r, t, u } = await hot(bytes(10), [7n]);
    fake.onTicket = () => ({ status: 402, code: "FailedPrecondition", reason: "OWNER_CANNOT_PAY" });
    const owner = await downloadHot(r, u.dataHash, collector().sink, t).catch((e) => e);
    expect(owner).toMatchObject({ status: 402, answer: { reason: "OWNER_CANNOT_PAY" } });
    expect(owner.message).toBe("refused: OWNER_CANNOT_PAY");
    expect(publicError(owner, "download")).toBeInstanceOf(OwnerCannotPayError);

    fake.onTicket = () => ({ status: 401, code: "PermissionDenied", reason: "READ_GRANT_INVALID" });
    const bad = await downloadHot(r, u.dataHash, collector().sink, t, {}, undefined, { grant: GRANT }).catch((e) => e);
    expect(bad).toMatchObject({ status: 401, answer: { reason: "READ_GRANT_INVALID" } });
    expect(bad.message).toContain("[read] grant_max_secs");
    expect(bad.message).not.toContain(GRANT);
  });

  // Signed, the same read is charged to its signer (paid-by-design.md §2).
  it("takes an unsigned read of a file whose readers pay as refused, asking once", async () => {
    const { fake, t, u } = await hot(bytes(10), [7n]);
    const anon = new RelayerClient(relayerURL(fake.url), fake.domain, undefined, t);
    closers.push(() => anon.close());
    fake.onTicket = () => ({ status: 401, code: "Unauthenticated", reason: "READER_PAYS" });
    const err = publicError(await downloadHot(anon, u.dataHash, collector().sink, t).catch((e) => e), "download");
    expect(err).toBeInstanceOf(RefusedError);
    expect(err).toMatchObject({ code: Code.Unauthenticated, reason: "READER_PAYS", retry: false });
    expect(fake.ticketAsks).toHaveLength(1);
  });

  it("waits for a live hot node on its first ticket within hotWaitMs, backing off, and gives up naming NO_HOT_NODE", async () => {
    const noNode: Refusal = { status: 503, code: "Unavailable", reason: "NO_HOT_NODE", retry: true };
    const data = bytes(10);
    const a = await hot(data, [7n], { hotWaitMs: 5_000 });
    a.fake.onTicket = () => (a.fake.ticketAsks.length <= 2 ? noNode : undefined);
    const c = collector();
    await a.down(c.sink);
    expect(c.got()).toEqual(data);
    expect(a.fake.ticketAsks.map((t) => t.avoid)).toEqual([[], [], []]);

    const b = await hot(data, [7n], { controlPlaneBackoffMs: 50, controlPlaneMaxBackoffMs: 100, hotWaitMs: 300 });
    b.fake.onTicket = () => noNode;
    const start = Date.now();
    const err = await b.down().catch((e) => e);
    const took = Date.now() - start;
    expect(err).toMatchObject({ status: 503, answer: { reason: "NO_HOT_NODE" } });
    expect(b.fake.ticketAsks.length).toBeGreaterThanOrEqual(2);
    expect(took).toBeGreaterThanOrEqual(150);
    expect(took).toBeLessThan(1_000);

    // A pause past the hot wait (the fake's Retry-After of 1 s, beyond
    // 300 ms) gives up at once.
    const c2 = await hot(data, [], { hotWaitMs: 300 });
    await expect(c2.down()).rejects.toMatchObject({ answer: { reason: "NO_HOT_NODE" } });
    expect(c2.fake.ticketAsks).toHaveLength(1);
  });

  // §12.1: the relayer has no node left to offer, so the hot wait does not
  // hold the download.
  it("ends at once when a renewal avoiding a provider is answered NO_HOT_NODE, however long hotWaitMs", async () => {
    const { fake, down } = await hot(bytes(10), [7n], { hotWaitMs: 5_000 });
    fake.onHotGet = () => ({ hangUp: true });
    fake.onTicket = (ask) => (ask.avoid.length > 0 ? { status: 503, code: "Unavailable", reason: "NO_HOT_NODE", retry: true, retryAfter: 0 } : undefined);
    const start = Date.now();
    const err = await down().catch((e) => e);
    expect(err).toMatchObject({ status: 503, answer: { reason: "NO_HOT_NODE" } });
    expect(fake.ticketAsks).toHaveLength(2);
    expect(Date.now() - start).toBeLessThan(1_000);
  });

  // An outside reader's asks ignore avoid (private-reads-design.md §8.1):
  // the relayer names its dead home node until the node's live_secs pass
  // (1.2 s here, time scaled 1/100, backoff 2 ms to 20 ms).
  it("waits out a dead node the relayer keeps naming, without counting it, and resumes on the next", async () => {
    const data = bytes(4096);
    const { fake, down } = await hot(data, [7n, 8n], { controlPlaneBackoffMs: 2, controlPlaneMaxBackoffMs: 20, hotWaitMs: 3_000 });
    const start = Date.now();
    fake.onPick = (_ask, now) => (now - start > 1_200 ? 8n : 7n);
    fake.onHotGet = (p) => (p === 7n ? { hangUp: true } : undefined);
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.hotGets.at(-1)).toEqual({ provider: 8n });
    const before8 = fake.ticketAsks.filter((a) => a.at - start <= 1_200).length;
    expect(before8).toBeGreaterThan(3);
    expect(before8).toBeLessThanOrEqual(Math.ceil(1_200 / 20) + 4 + 3);
  });

  it("waits for its ranked node that comes back, never failing for hotProviders", async () => {
    const data = bytes(10);
    const { fake, down } = await hot(data, [7n, 8n], { controlPlaneMaxBackoffMs: 50, hotWaitMs: 5_000 });
    const back = Date.now() + 1_000;
    fake.onPick = () => 7n;
    fake.onHotGet = () => (Date.now() < back ? { hangUp: true } : undefined);
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.hotGets.map((g) => g.provider)).not.toContain(8n);
  });

  it("gives up the dead-node wait once hotWaitMs ends, naming the node", async () => {
    const { fake, down } = await hot(bytes(10), [7n, 8n], { hotWaitMs: 500 });
    fake.onPick = () => 7n;
    fake.onHotGet = () => ({ hangUp: true });
    const start = Date.now();
    const err = await down().catch((e) => e);
    const took = Date.now() - start;
    expect(err.message).toMatch(/hot node 7 named again past the 500 ms hot wait/);
    expect(took).toBeGreaterThanOrEqual(400);
    expect(took).toBeLessThan(1_000);
  });

  it("counts each refusal of a node that answers, named again, and avoids it once: at most hotProviders tickets", async () => {
    const { fake, down } = await hot(bytes(10), [7n, 8n]);
    fake.onPick = () => 7n;
    fake.onHotGet = () => refuse(503, "AT_CAPACITY");
    const err = await down().catch((e) => e);
    expect(err).toMatchObject({ status: 503, answer: { reason: "AT_CAPACITY" } });
    expect(fake.ticketAsks.map((a) => a.avoid)).toEqual([[], [7n], [7n]]);
  });

  it("waits out a hot node's 429 for its Retry-After on the same ticket, asking no new one", async () => {
    const data = bytes(10);
    const { fake, down } = await hot(data, [7n, 8n], { hotWaitMs: 5_000 });
    const at: number[] = [];
    fake.onHotGet = () => (at.push(Date.now()) === 1 ? { refuse: { status: 429, code: "ResourceExhausted", reason: "RATE_LIMITED", retry: true, retryAfter: 1 } } : undefined);
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.hotGets.map((g) => g.provider)).toEqual([7n, 7n]);
    expect(at[1]! - at[0]!).toBeGreaterThanOrEqual(1_000);
    expect(fake.ticketAsks).toHaveLength(1);
  });

  it("restarts the hot wait once bytes come between two 429s, so only 429s in a row share it", async () => {
    const data = bytes(10);
    const { fake, down } = await hot(data, [7n, 8n], { hotWaitMs: 1_500 });
    const busy: DownloadPlan = { refuse: { status: 429, code: "ResourceExhausted", reason: "RATE_LIMITED", retry: true, retryAfter: 1 } };
    const plans: (DownloadPlan | undefined)[] = [busy, { cutAt: 5 }, busy];
    fake.onHotGet = (_p, n) => plans[n];
    const c = collector();
    await down(c.sink);
    expect(c.got()).toEqual(data);
    expect(fake.hotGets.map((g) => g.provider)).toEqual([7n, 7n, 7n, 7n]);
    expect(fake.ticketAsks.map((a) => a.avoid)).toEqual([[]]);
  });

  it("rides out HOT_BUSY for its Retry-After within controlPlaneWaitMs, then fails naming it", async () => {
    const busy: Refusal = { status: 503, code: "Unavailable", reason: "HOT_BUSY", retry: true, retryAfter: 1 };
    const data = bytes(10);
    const a = await hot(data, [7n], { controlPlaneWaitMs: 5_000 });
    a.fake.onTicket = () => (a.fake.ticketAsks.length === 1 ? busy : undefined);
    const start = Date.now();
    const c = collector();
    await a.down(c.sink);
    expect(c.got()).toEqual(data);
    expect(Date.now() - start).toBeGreaterThanOrEqual(1_000);
    expect(a.fake.ticketAsks.map((t) => t.avoid)).toEqual([[], []]);

    const b = await hot(data, [7n], { controlPlaneWaitMs: 500 });
    b.fake.onTicket = () => busy;
    await expect(b.down()).rejects.toMatchObject({ status: 503, answer: { reason: "HOT_BUSY" } });
    expect(b.fake.ticketAsks).toHaveLength(1);
  });

  it("never shows the grant in an error", async () => {
    const refusals: Refusal[] = [
      { status: 401, code: "PermissionDenied", reason: "READ_GRANT_INVALID" },
      { status: 404, code: "NotFound", reason: "" },
      { status: 402, code: "FailedPrecondition", reason: "OWNER_CANNOT_PAY" },
    ];
    for (const refusal of refusals) {
      const { fake, r, t, u } = await hot(bytes(10), [7n]);
      fake.onTicket = () => refusal;
      const err = await downloadHot(r, u.dataHash, collector().sink, t, {}, undefined, { grant: GRANT }).catch((e) => e);
      expect(err, refusal.reason).toBeInstanceOf(Error);
      expect(err.message, refusal.reason).not.toContain(GRANT);
    }
  });

  it("is a NoSuchFileError for a file the relayer does not serve, and fails a new ticket for another size as malformed", async () => {
    const { fake, r, t, down } = await hot(bytes(10), [7n, 8n]);
    const missing = await downloadHot(r, unhex("ab".repeat(32)), collector().sink, t).catch((e) => e);
    expect(missing).toBeInstanceOf(NoSuchFileError);
    // The key reads only its own account's files: a file another account
    // holds answers as one nobody holds.
    expect(missing.message).toContain("not found, or not readable with this key or grant (userKey, grant)");
    fake.onHotGet = (p) => (p === 7n ? refuse(503, "AT_CAPACITY") : undefined);
    fake.onTicketed = (tk) => { if (fake.ticketAsks.length > 1) tk.fileSize = 11; };
    await expect(down()).rejects.toThrow(StorageError);
  });

  it("says a deployment that runs no hot storage (501) serves no downloads, naming no other path", async () => {
    const { fake, down } = await hot(bytes(10), [7n]);
    fake.onTicket = () => ({ status: 501, code: "Unimplemented", reason: "" });
    const err = await down().catch((e) => e);
    expect(err).toBeInstanceOf(RelayerError);
    expect(err).toMatchObject({ status: 501 });
    expect(err.message).toMatch(/^this deployment serves no downloads: /);
    expect(err.message).not.toContain("free");
    expect(fake.ticketAsks).toHaveLength(1);
    expect(fake.hotGets).toEqual([]);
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
