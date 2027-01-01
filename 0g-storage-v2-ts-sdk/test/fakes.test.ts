import { afterEach, describe, expect, it } from "vitest";
import { Code, ConnectError } from "@connectrpc/connect";
import { addressOf } from "../src/auth/binding.js";
import { FileStatus } from "../src/gen/layout/v1/layout_pb.js";
import { agree, sign, type Payer, type Statement } from "../src/relayauth.js";
import { FakeCluster } from "./support/cluster.js";
import { FakeRelayer, accountId, type FakeUpload } from "./support/relayer.js";
import { hex, unhex } from "./support/vectors.js";

const closers: (() => Promise<void>)[] = [];
afterEach(async () => { for (const c of closers.splice(0)) await c(); });

async function relayer() {
  const fake = new FakeRelayer();
  await fake.start();
  closers.push(() => fake.close());
  return fake;
}

const OWNER = "11111111-2222-4333-8444-555555555555";
const json = { "content-type": "application/json" };
const key = unhex("66".repeat(32));

// owned stores bytes of seed on fake as the test key's available file.
function owned(fake: FakeRelayer, seed = 1): FakeUpload {
  const u = fake.serve(new Uint8Array(10).fill(seed));
  u.user = addressOf(key);
  return u;
}

type Kind = "Publish" | "PublishObject" | "Unpublish" | "EndReadGrants";
const ROUTES: Record<Kind, [string, string]> = {
  Publish: ["PUT", "public"], PublishObject: ["PUT", "public?object=true"], Unpublish: ["DELETE", "public"], EndReadGrants: ["DELETE", "grants"],
};

// ask sends u's kind statement, signed by the test key at signedAt, a
// publish's naming paidBy, with that account's agreement when given one, and
// answers its status and body.
async function ask(fake: FakeRelayer, u: FakeUpload, kind: Kind, signedAt: bigint, paidBy = "", agreed?: Payer): Promise<[number, Record<string, unknown>]> {
  const [method, tail] = ROUTES[kind];
  const s: Statement = kind === "Publish" || kind === "PublishObject"
    ? { kind, dataHash: u.dataHash, paidBy, signedAt }
    : { kind, dataHash: u.dataHash, signedAt };
  const res = await fetch(`${fake.url}/v1/files/${hex(u.dataHash)}/${tail}`, {
    method, headers: { "x-0g-signature": "0x" + hex(sign(fake.domain, s, key)), "x-0g-signed-at": signedAt.toString(), ...(paidBy && json) },
    ...(paidBy && { body: JSON.stringify({ paidBy, ...(agreed && { payerSignedAt: Number(agreed.signedAt), payerSignature: "0x" + hex(agreed.signature) }) }) }),
  });
  return [res.status, (await res.json()) as Record<string, unknown>];
}

const nowSecs = () => BigInt(Math.floor(Date.now() / 1000));

describe("the fake relayer", () => {
  it("serves an unsigned ticket ask as anonymous and records its grant, owner and list", async () => {
    const fake = await relayer();
    await fake.addHotNode(7n);
    const u = fake.serve(new Uint8Array(10).fill(1));
    const objectList = Uint8Array.of(1, 2, 3);
    const res = await fetch(`${fake.url}/v1/hot/${hex(u.dataHash)}`, {
      method: "POST", headers: json,
      body: JSON.stringify({ avoid: ["8"], grant: "A".repeat(152), owner: OWNER, objectList: Buffer.from(objectList).toString("base64") }),
    });
    expect(res.status).toBe(200);
    expect(fake.ticketAsks).toEqual([expect.objectContaining({ anonymous: true, avoid: [8n], grant: "A".repeat(152), owner: OWNER, objectList })]);
    expect(fake.ticketAsks[0]!.user).toBeUndefined();
  });

  it("refuses x-0g-signed-at without a signature with 401 AUTHORIZATION_MISSING", async () => {
    const fake = await relayer();
    await fake.addHotNode(7n);
    const u = fake.serve(new Uint8Array(10).fill(1));
    const res = await fetch(`${fake.url}/v1/hot/${hex(u.dataHash)}`, { method: "POST", headers: { ...json, "x-0g-signed-at": "1" }, body: "{}" });
    expect([res.status, ((await res.json()) as { reason: string }).reason]).toEqual([401, "AUTHORIZATION_MISSING"]);
    expect(fake.ticketAsks).toEqual([]);
  });

  it("names the node onPick picks, even one the ask avoids, and a refusal carries changedAt", async () => {
    const fake = await relayer();
    await fake.addHotNode(7n);
    await fake.addHotNode(8n);
    const u = fake.serve(new Uint8Array(10).fill(1));
    const seen: number[] = [];
    fake.onPick = (_ask, now) => { seen.push(now); return 7n; };
    const res = await fetch(`${fake.url}/v1/hot/${hex(u.dataHash)}`, { method: "POST", headers: json, body: JSON.stringify({ avoid: ["7"] }) });
    expect(((await res.json()) as { providerId: string }).providerId).toBe("7");
    expect(seen).toEqual([fake.ticketAsks[0]!.at]);

    fake.onTicket = () => ({ status: 401, code: "PermissionDenied", reason: "AUTHORIZATION_MISMATCH", changedAt: 1_790_000_123 });
    const refused = await fetch(`${fake.url}/v1/hot/${hex(u.dataHash)}`, { method: "POST", headers: json, body: "{}" });
    expect(await refused.json()).toMatchObject({ reason: "AUTHORIZATION_MISMATCH", changedAt: 1_790_000_123 });
  });

  it("orders visibility statements per file: a change at or before changedAt is AUTHORIZATION_MISMATCH carrying it; the current state writes nothing", async () => {
    const fake = await relayer();
    const u = owned(fake);
    const t = nowSecs();
    expect(await ask(fake, u, "Publish", t)).toEqual([200, { fileId: String(u.fileId), public: true, object: false, accountId: accountId(addressOf(key)), paidBy: "" }]);
    expect(fake.visibility.get(u.fileId)).toMatchObject({ public: true, object: false, changedAt: Number(t) });
    expect(await ask(fake, u, "Unpublish", t)).toEqual([401, expect.objectContaining({ reason: "AUTHORIZATION_MISMATCH", changedAt: Number(t) })]);
    expect(await ask(fake, u, "Publish", t - 5n)).toEqual([200, expect.objectContaining({ public: true })]);
    expect(fake.visibility.get(u.fileId)!.changedAt).toBe(Number(t));
    expect(await ask(fake, u, "PublishObject", t + 1n)).toEqual([200, expect.objectContaining({ public: true, object: true })]);
    expect(await ask(fake, u, "Unpublish", t + 2n)).toEqual([200, expect.objectContaining({ public: false, object: false })]);
    expect(fake.visibilityAsks.map((a) => [a.kind, a.signedAt])).toEqual([
      ["Publish", t], ["Unpublish", t], ["Publish", t - 5n], ["PublishObject", t + 1n], ["Unpublish", t + 2n],
    ]);
    expect(fake.calls).toEqual(["publish", "unpublish", "publish", "publish", "unpublish"]);
  });

  // Who pays is part of the state a publish sets (paid-by-design.md §3).
  it("keeps the payer a publish names, owner as the account's id, ordered as its other changes, and none once private", async () => {
    const fake = await relayer();
    const u = owned(fake);
    const t = nowSecs();
    const who = accountId(addressOf(key));
    expect(await ask(fake, u, "Publish", t, "owner")).toEqual([200, expect.objectContaining({ public: true, paidBy: who })]);
    expect(await ask(fake, u, "Publish", t)).toEqual([401, expect.objectContaining({ reason: "AUTHORIZATION_MISMATCH", changedAt: Number(t) })]);
    expect(await ask(fake, u, "Publish", t - 1n, "owner")).toEqual([200, expect.objectContaining({ paidBy: who })]);
    expect(await ask(fake, u, "Publish", t + 1n)).toEqual([200, expect.objectContaining({ public: true, paidBy: "" })]);
    expect(await ask(fake, u, "PublishObject", t + 2n, who)).toEqual([200, expect.objectContaining({ object: true, paidBy: who })]);
    expect(await ask(fake, u, "Unpublish", t + 3n)).toEqual([200, expect.objectContaining({ public: false, paidBy: "" })]);
    expect(fake.visibilityAsks.map((a) => a.paidBy)).toEqual(["owner", "", "owner", "", who, undefined]);
  });

  // Another account pays by its agreement alone (§4): over the file's own
  // account, the file and the kind of publish, and signed after the last.
  it("holds another account to its agreement, taken once", async () => {
    const fake = await relayer();
    const u = owned(fake);
    const t = nowSecs();
    const payerKey = unhex("77".repeat(32));
    const [owner, payer] = [accountId(addressOf(key)), accountId(addressOf(payerKey))];
    const over = { kind: "PayForDownloads", owner, dataHash: u.dataHash, object: false, signedAt: t } as const;
    const good = agree(fake.domain, payer, over, payerKey);
    const refused = [401, expect.objectContaining({ reason: "PAYER_SIGNATURE_INVALID" })];
    expect(await ask(fake, u, "Publish", t, payer)).toEqual(refused);
    expect(await ask(fake, u, "Publish", t, OWNER, good)).toEqual(refused);
    expect(await ask(fake, u, "PublishObject", t, payer, good)).toEqual(refused);
    expect(await ask(fake, u, "Publish", t, payer, agree(fake.domain, payer, { ...over, owner: OWNER }, payerKey))).toEqual(refused);
    expect(await ask(fake, u, "Publish", t, payer, agree(fake.domain, payer, over, key))).toEqual(refused);
    expect(fake.visibility.get(u.fileId)).toMatchObject({ public: false, paidBy: "" });
    expect(await ask(fake, u, "Publish", t, payer, good)).toEqual([200, expect.objectContaining({ public: true, paidBy: payer })]);
    expect(await ask(fake, u, "Publish", t - 1n, payer, good)).toEqual([200, expect.objectContaining({ paidBy: payer })]); // the same again
    expect(await ask(fake, u, "Publish", t + 1n)).toEqual([200, expect.objectContaining({ paidBy: "" })]);
    expect(await ask(fake, u, "Publish", t + 2n, payer, good)).toEqual(refused);
  });

  it("answers another user's file as not found, and names the account accountOf gives", async () => {
    const fake = await relayer();
    const theirs = fake.serve(new Uint8Array(10).fill(3));
    expect((await ask(fake, theirs, "Publish", nowSecs()))[0]).toBe(404);
    const u = owned(fake);
    fake.accountOf = () => OWNER;
    expect((await ask(fake, u, "Publish", nowSecs()))[1]).toMatchObject({ accountId: OWNER });
  });

  it("ends a file's grants at its signedAt capped at its clock, never moving the cutoff back", async () => {
    const fake = await relayer();
    const u = owned(fake);
    const t = nowSecs();
    expect(await ask(fake, u, "EndReadGrants", t - 10n)).toEqual([200, { fileId: String(u.fileId), grantsCutoff: Number(t - 10n) }]);
    expect((await ask(fake, u, "EndReadGrants", t - 20n))[1]).toMatchObject({ grantsCutoff: Number(t - 10n) });
    const [, ahead] = await ask(fake, u, "EndReadGrants", t + 600n);
    expect(ahead.grantsCutoff).toBeLessThan(Number(t) + 600);
    expect(fake.visibility.get(u.fileId)!.grantsCutoff).toBe(ahead.grantsCutoff);
  });

  it("applies a change and then refuses it when onVisibility says applied, and refuses alone otherwise", async () => {
    const fake = await relayer();
    const u = owned(fake);
    const lost = { status: 503, code: "Unavailable", reason: "", retry: true };
    fake.onVisibility = () => ({ refuse: lost, applied: true });
    expect((await ask(fake, u, "Publish", nowSecs()))[0]).toBe(503);
    expect(fake.visibility.get(u.fileId)!.public).toBe(true);
    fake.onVisibility = (kind) => (kind === "Unpublish" ? { refuse: lost } : undefined);
    expect((await ask(fake, u, "Unpublish", nowSecs() + 1n))[0]).toBe(503);
    expect(fake.visibility.get(u.fileId)!.public).toBe(true);
  });

  it("lists each file's public, object and payer", async () => {
    const fake = await relayer();
    const a = owned(fake, 1);
    const b = owned(fake, 2);
    fake.visibility.set(b.fileId, { public: true, object: true, paidBy: OWNER, changedAt: 1, grantsCutoff: 0 });
    const t = nowSecs();
    const s: Statement = { kind: "List", signedAt: t };
    const res = await fetch(`${fake.url}/v1/files`, { headers: { "x-0g-signature": "0x" + hex(sign(fake.domain, s, key)), "x-0g-signed-at": t.toString() } });
    const files = ((await res.json()) as { files: Record<string, unknown>[] }).files;
    expect(files.map((f) => [f.fileId, f.public, f.object, f.paidBy])).toEqual([[String(b.fileId), true, true, OWNER], [String(a.fileId), false, false, ""]]);
  });
});

describe("the fake layout", () => {
  const user = addressOf(key);
  // available stores a file of user's with data hash h of seed, available.
  function available(c: FakeCluster, seed: number) {
    const fileId = BigInt(c.files.length + 1);
    const dataHash = new Uint8Array(32).fill(seed);
    c.files.push({ fileId, user, owner: "", label: new Uint8Array(), size: 4n, dataHash, leaves: [], startPos: 0n, positions: [], status: FileStatus.AVAILABLE, submittedAt: 1n, availableAt: 2n });
    return { fileId, dataHash };
  }

  it("sets a file's visibility at max(now, changedAt + 1), answering the account, and refuses object without public", async () => {
    const c = new FakeCluster([[1]]);
    const f = available(c, 1);
    const before = Math.floor(Date.now() / 1000);
    expect(await c.api.setFileVisibility({ user, dataHash: f.dataHash, public: true, object: true, paidBy: "owner" }))
      .toMatchObject({ fileId: f.fileId, public: true, object: true, accountId: user, paidBy: user });
    const changed = c.files[0]!.changedAt;
    expect(Number(changed)).toBeGreaterThanOrEqual(before);
    await c.api.setFileVisibility({ user, dataHash: f.dataHash, public: false, object: false, paidBy: "" });
    expect(c.files[0]!.changedAt).toBeGreaterThan(changed!);
    expect(c.visibilityCalls).toEqual([
      { user, dataHash: hex(f.dataHash), public: true, object: true, paidBy: "owner" }, { user, dataHash: hex(f.dataHash), public: false, object: false, paidBy: "" },
    ]);
    await expect(c.api.setFileVisibility({ user, dataHash: f.dataHash, public: false, object: true })).rejects.toMatchObject({ code: Code.InvalidArgument });
    await expect(c.api.setFileVisibility({ user, dataHash: new Uint8Array(32).fill(9), public: true })).rejects.toMatchObject({ code: Code.NotFound });
    c.onVisibility = () => new ConnectError("down", Code.Unavailable);
    await expect(c.api.setFileVisibility({ user, dataHash: f.dataHash, public: true })).rejects.toMatchObject({ code: Code.Unavailable });
  });

  it("ends a file's grants at now, never back; an unknown hash is NotFound", async () => {
    const c = new FakeCluster([[1]]);
    const f = available(c, 1);
    c.files[0]!.grantsCutoff = 4_000_000_000n;
    expect(await c.api.endReadGrants({ user, dataHash: f.dataHash })).toMatchObject({ fileId: f.fileId, grantsCutoff: 4_000_000_000n });
    c.files[0]!.grantsCutoff = 0n;
    const r = await c.api.endReadGrants({ user, dataHash: f.dataHash });
    expect(Math.abs(Number(r.grantsCutoff) - Date.now() / 1000)).toBeLessThan(5);
    await expect(c.api.endReadGrants({ user, dataHash: new Uint8Array(32).fill(9) })).rejects.toMatchObject({ code: Code.NotFound });
  });

  it("lists public, object and who pays", async () => {
    const c = new FakeCluster([[1]]);
    available(c, 1);
    const b = available(c, 2);
    await c.api.setFileVisibility({ user, dataHash: b.dataHash, public: true, object: false, paidBy: "owner" });
    const l = await c.api.listFiles({ user, limit: 10, beforeFileId: 0n });
    expect(l.files.map((x) => [x.fileId, x.public, x.object, x.paidBy])).toEqual([[2n, true, false, user], [1n, false, false, ""]]);
  });
});
