import * as http from "node:http";
import type { AddressInfo } from "node:net";
import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import { RelayerError, StorageError, UsageError, isRelayerTransient } from "../src/errors.js";
import { MAX_CHUNK_SIZE } from "../src/layout.js";
import { OWNER_PAYS, READERS_PAY, digest, type Domain, type Statement } from "../src/relayauth.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import { fast } from "./support/fakes.js";
import { serveHttp, type Answer, type Seen } from "./support/servers.js";
import { recoverSigner } from "./support/sigs.js";
import { unhex } from "./support/vectors.js";

const key = unhex("66".repeat(32));
const domain: Domain = { chainId: 16602n, verifyingContract: "0x8A3366F6E2F44DaDa740Ea725C24F11a180CCEcD" };
const hash = "ab".repeat(32);

// signerOf is who signed the request seen, as s says what was signed, and
// when it says it was signed.
function signerOf(req: Seen, s: (signedAt: bigint) => Statement): { signer: string | undefined; signedAt: bigint } {
  const signedAt = BigInt(req.headers["x-0g-signed-at"] as string);
  const sig = unhex((req.headers["x-0g-signature"] as string).replace(/^0x/, ""));
  return { signer: recoverSigner(digest(domain, s(signedAt)), sig), signedAt };
}
const deleteOf = (signedAt: bigint): Statement => ({ kind: "Delete", dataHash: unhex(hash), signedAt });
const content = { dataHash: unhex(hash), fileSize: 10n };
const uploadOf = (signedAt: bigint): Statement => ({ kind: "Upload", dataHash: unhex(hash), fileSize: 10n, signedAt });

const deletion = { fileId: "18446744073709551615", deletedAt: 1_790_000_000, deletedNow: true, erasing: 3 };
// domainOf is the domain /v1/info names on chainId, the test's
// StoragePayouts.
const domainOf = (chainId: number) => ({ name: "0G Storage", version: "1", chainId, verifyingContract: domain.verifyingContract });
// infoOf is /v1/info's answer of a relayer on chainId.
const infoOf = (chainId: number) => ({ chunkSize: 4, maxFileSize: 1024, maxChunksPerFile: 58254, maxPartBytes: 64, replicas: 3, domain: domainOf(chainId) });
const refusal = (status: number, code: string, reason: string, retry = false, headers: Record<string, string> = {}): Answer =>
  ({ status, headers, body: { code, reason, message: `refused: ${reason}`, retry } });

const closers: (() => Promise<void>)[] = [];
afterEach(async () => { for (const c of closers.splice(0)) await c(); });

// relayer is a client of a server answering as answer says, and the requests
// it took. GET /v1/info, which the client asks before its first begin or
// delete, is answered on the client's own domain and not recorded, unless
// opts.info hands it to answer too.
async function relayer(answer: (req: Seen) => Answer | Promise<Answer>, opts: { now?: () => number; tuning?: typeof fast; info?: boolean; keyless?: boolean } = {}) {
  const seen: Seen[] = [];
  const srv = await serveHttp((req) => {
    if (req.url === "/v1/info" && !opts.info) return { status: 200, body: infoOf(16602) };
    seen.push(req);
    return answer(req);
  });
  const r = new RelayerClient(relayerURL(srv.url), domain, opts.keyless ? undefined : key, opts.tuning ?? fast, opts.now);
  closers.push(async () => { await r.close(); await srv.close(); });
  return { r, seen };
}

describe("relayerURL", () => {
  it("takes https, and http for a loopback host alone", () => {
    expect(relayerURL("https://relayer.example").href).toBe("https://relayer.example/");
    expect(relayerURL("https://relayer.example/prefix").href).toBe("https://relayer.example/prefix/");
    for (const ok of ["http://127.0.0.1:8080", "http://localhost:8080", "http://[::1]:8080"]) expect(() => relayerURL(ok)).not.toThrow();
    for (const bad of ["http://relayer.example", "http://10.0.0.11:8080", "ftp://relayer.example", "relayer.example", ""]) {
      expect(() => relayerURL(bad), bad).toThrow(UsageError);
    }
  });
});

describe("RelayerClient", () => {
  it("reads the chunk size, the largest file and part, and the signing domain from /v1/info", async () => {
    const { r, seen } = await relayer(() => ({
      status: 200,
      body: { chunkSize: 1024, maxFileSize: 10737418240, maxChunksPerFile: 58254, maxPartBytes: 268435456, replicas: 5, domain: domainOf(1) },
    }), { info: true });
    expect(await r.info()).toEqual({
      chunkSize: 1024n, maxFileSize: 10737418240n, maxPartBytes: 268435456,
      domain: { name: "0G Storage", version: "1", chainId: 1n, verifyingContract: domain.verifyingContract },
    });
    expect(seen.map((s) => `${s.method} ${s.url}`)).toEqual(["GET /v1/info"]);
  });

  it("refuses a relayer naming another signing domain before its first begin or delete, naming both, and asks once", async () => {
    const other = await relayer((req) => (req.url === "/v1/info" ? { status: 200, body: infoOf(1) } : { status: 200, body: deletion }), { info: true });
    const err = await other.r.delete(unhex(hash)).catch((e) => e);
    expect(err).toBeInstanceOf(UsageError);
    expect(err.message).toContain(`chain 1, StoragePayouts ${domain.verifyingContract}`);
    expect(err.message).toContain("chain 16602,");
    await expect(other.r.begin(content, new Uint8Array(96), false, new Map())).rejects.toThrow(UsageError);
    expect(other.seen.map((s) => s.url)).toEqual(["/v1/info"]);
    const same = await relayer((req) => (req.url === "/v1/info" ? { status: 200, body: infoOf(16602) } : { status: 200, body: deletion }), { info: true });
    await same.r.delete(unhex(hash));
    await same.r.delete(unhex(hash));
    expect(same.seen.map((s) => s.method)).toEqual(["GET", "DELETE", "DELETE"]);
  });

  it("deletes the signer's file, signed as a Delete of its hash at the clock", async () => {
    const { r, seen } = await relayer(() => ({ status: 200, body: deletion }));
    expect(await r.delete(unhex(hash))).toEqual({ fileId: 2n ** 64n - 1n, deletedAt: new Date(1_790_000_000_000), deletedNow: true, erasing: 3n });
    expect(seen[0]).toMatchObject({ method: "DELETE", url: `/v1/files/${hash}` });
    const { signer, signedAt } = signerOf(seen[0]!, deleteOf);
    expect(signer).toBe(addressOf(key));
    expect(Number(signedAt)).toBeCloseTo(Date.now() / 1000, -1);
  });

  // LB-32: the label rides in the query, as lower-case hex, and is signed;
  // the expected file id rides beside it, unsigned.
  it("deletes with label and expectedFileId", async () => {
    const { r, seen } = await relayer(() => ({ status: 200, body: deletion }));
    const label = new TextEncoder().encode("zg-kv");
    await r.delete(unhex(hash), { label, expectedFileId: 42n });
    expect(seen[0]).toMatchObject({ method: "DELETE", url: `/v1/files/${hash}?label=7a672d6b76&expectedFileId=42` });
    expect(signerOf(seen[0]!, (signedAt) => ({ kind: "Delete", label, dataHash: unhex(hash), signedAt })).signer).toBe(addressOf(key));
  });

  it("throws a refusal with its status, answer, Retry-After and Date", async () => {
    const { r } = await relayer(() => ({
      status: 409,
      headers: { "retry-after": "7", date: "Sun, 01 Nov 2026 00:00:00 GMT" },
      body: { code: "FailedPrecondition", reason: "CHUNK_MISMATCH", message: "chunk 3", retry: false, stored: [[0, 3]], moved: [[1, "9007199254740993"]] },
    }));
    const err = await r.delete(unhex(hash)).catch((e) => e);
    expect(err).toBeInstanceOf(RelayerError);
    expect(err).toMatchObject({ status: 409, retryAfterMs: 7000, date: Date.parse("Sun, 01 Nov 2026 00:00:00 GMT") });
    expect(err.answer).toEqual({ code: "FailedPrecondition", reason: "CHUNK_MISMATCH", message: "chunk 3", retry: false, stored: [[0, 3]], moved: new Map([[1, 9007199254740993n]]) });
  });

  it.each([
    ["no chunk size", 0],
    ["a chunk past the protocol's largest", MAX_CHUNK_SIZE + 1],
  ])("takes /v1/info naming %s as the relayer's malformed answer", async (_name, chunkSize) => {
    const { r } = await relayer(() => ({ status: 200, body: { ...infoOf(16602), chunkSize } }), { info: true });
    const err = await r.info().catch((e) => e);
    expect(err).toBeInstanceOf(StorageError);
    expect(err.message).toMatch(/malformed/);
  });

  it("takes a success answer of another shape as the relayer's fault, made once", async () => {
    const { r, seen } = await relayer(() => ({ status: 200, body: { ...deletion, fileId: 9 } })); // a number, not a decimal string
    const err = await r.delete(unhex(hash)).catch((e) => e);
    expect(err).toBeInstanceOf(StorageError);
    expect(err.message).toMatch(/malformed/);
    expect(seen).toHaveLength(1);
  });

  it("takes an answer that is not the API's JSON, a proxy's 502, as one that may pass", async () => {
    const { r } = await relayer(() => ({ status: 502, body: "<html>Bad Gateway</html>" }), { info: true });
    const err = await r.info().catch((e) => e);
    expect(err).toMatchObject({ status: 502, answer: { code: "Unavailable", reason: "", retry: true } });
  });

  it("refuses a redirect rather than follow it with the signature and the permission", async () => {
    const target = await serveHttp(() => ({ status: 200, body: { stored: [[0, 2]], moved: [] } }));
    closers.push(target.close);
    const { r, seen } = await relayer((req) => ({ status: 307, headers: { location: target.url + req.url } }));
    const err = await r.part(content, 12n, 0, new TextEncoder().encode("cap"), new Uint8Array(8)).catch((e) => e);
    expect(err).toBeInstanceOf(RelayerError);
    expect(err).toMatchObject({ status: 307, answer: { retry: false } });
    expect(err.message).toContain(target.url);
    expect(isRelayerTransient(err)).toBe(false);
    expect([seen.length, target.seen.length]).toEqual([1, 0]);
  });

  it("throws a request no answer came back to as status 0", async () => {
    const r = new RelayerClient(relayerURL("http://127.0.0.1:1"), domain, key, { ...fast, controlPlaneWaitMs: 0 });
    const err = await r.info().catch((e) => e);
    await r.close();
    expect(err).toMatchObject({ status: 0, answer: { code: "Unavailable", retry: true } });
  });

  // A part answers only once written, past the 300 s Node's own fetch waits
  // for headers: the client's dispatcher waits relayerTimeoutMs, for the
  // headers and between the body's bytes alike, and no longer.
  it("gives up on a relayer that never answers, or stalls its answer, at relayerTimeoutMs", async () => {
    const stalls = http.createServer((req, res) => {
      req.resume();
      req.on("end", () => {
        res.writeHead(200, { "content-type": "application/json" });
        res.write('{"stored":'); // and nothing more
      });
    });
    await new Promise<void>((resolve) => stalls.listen(0, "127.0.0.1", resolve));
    closers.push(() => new Promise<void>((resolve) => { stalls.closeAllConnections(); stalls.close(() => resolve()); }));
    const silent = await serveHttp(() => new Promise<Answer>(() => {})); // never answers
    closers.push(silent.close);
    for (const url of [silent.url, `http://127.0.0.1:${(stalls.address() as AddressInfo).port}`]) {
      const r = new RelayerClient(relayerURL(url), domain, key, { ...fast, relayerTimeoutMs: 300 });
      closers.push(() => r.close());
      const start = Date.now();
      const err = await r.part(content, 12n, 0, new Uint8Array(3), new Uint8Array(8), AbortSignal.timeout(5_000)).catch((e) => e);
      expect(err, url).toMatchObject({ status: 0, answer: { retry: true } });
      expect(Date.now() - start, url).toBeGreaterThanOrEqual(250);
      expect(Date.now() - start, url).toBeLessThan(3_000);
    }
  });

  it("ends a request when its signal fires, with the signal's reason", async () => {
    const { r } = await relayer(() => new Promise<Answer>(() => {})); // never answers
    const ac = new AbortController();
    const reason = new Error("stopped");
    setTimeout(() => ac.abort(reason), 20);
    await expect(r.delete(unhex(hash), {}, ac.signal)).rejects.toBe(reason);
  });

  it("corrects its clock from a stale statement's Date, and signs again once", async () => {
    const ahead = Date.now() + 3_600_000; // the relayer's clock, an hour ahead
    const { r, seen } = await relayer((req) => {
      const { signedAt } = signerOf(req, deleteOf);
      return Math.abs(Number(signedAt) * 1000 - ahead) > 900_000
        ? refusal(401, "PermissionDenied", "AUTHORIZATION_EXPIRED", false, { date: new Date(ahead).toUTCString() })
        : { status: 200, body: deletion };
    });
    await r.delete(unhex(hash));
    expect(seen).toHaveLength(2);
    expect(Number(signerOf(seen[1]!, deleteOf).signedAt)).toBeCloseTo(ahead / 1000, -1);
    await r.delete(unhex(hash)); // the corrected clock signs the next request fresh
    expect(seen).toHaveLength(3);
  });

  it("signs a stale statement again only once, and only when the correction changes it", async () => {
    let refusals = 0;
    const { r, seen } = await relayer(() => {
      refusals++;
      return refusal(401, "PermissionDenied", "AUTHORIZATION_EXPIRED", false, { date: new Date(Date.now() + 3_600_000 * refusals).toUTCString() });
    });
    await expect(r.delete(unhex(hash))).rejects.toMatchObject({ answer: { reason: "AUTHORIZATION_EXPIRED" } });
    expect(seen).toHaveLength(2);
    const now = new Date().toUTCString();
    const { r: r2, seen: seen2 } = await relayer(() => refusal(401, "PermissionDenied", "AUTHORIZATION_EXPIRED", false, { date: now }));
    await expect(r2.delete(unhex(hash))).rejects.toThrow(RelayerError);
    expect(seen2).toHaveLength(1); // its clock was right: signing again would not help
  });

  it("signs a delete again at the corrected clock when it lags behind its file", async () => {
    const ahead = Date.now() + 5_000;
    const { r, seen } = await relayer((req) => (Number(signerOf(req, deleteOf).signedAt) * 1000 < ahead - 1_000
      ? refusal(401, "PermissionDenied", "AUTHORIZATION_MISMATCH", false, { date: new Date(ahead).toUTCString() })
      : { status: 200, body: deletion }));
    await r.delete(unhex(hash));
    expect(seen).toHaveLength(2);
  });

  it("retries what may pass, after its Retry-After, until the wait is spent", async () => {
    let n = 0;
    const { r } = await relayer(() => (++n === 1 ? refusal(429, "ResourceExhausted", "RATE_LIMITED", false, { "retry-after": "1" }) : { status: 200, body: deletion }),
      { tuning: { ...fast, controlPlaneWaitMs: 5_000 } });
    const start = Date.now();
    await r.delete(unhex(hash));
    expect(Date.now() - start).toBeGreaterThanOrEqual(1_000);
    let m = 0;
    const { r: r2 } = await relayer(() => { m++; return { status: 503, body: "busy" }; });
    await expect(r2.delete(unhex(hash))).rejects.toMatchObject({ status: 503 });
    expect(m).toBeGreaterThan(2);
    const { r: r3, seen } = await relayer(() => refusal(409, "FailedPrecondition", "CAPABILITY_STALE"));
    await expect(r3.delete(unhex(hash))).rejects.toThrow(RelayerError);
    expect(seen).toHaveLength(1);
  });
});

describe("RelayerClient's upload calls", () => {
  it("begins an upload, signed over its content, with the chunk hashes, resume and the moved map", async () => {
    const { r, seen } = await relayer(() => ({
      status: 200,
      body: { fileId: "9007199254740993", startPos: "40", chunkSize: 4, chunks: 3, dedup: false, completed: false, capability: Buffer.from("cap").toString("base64"), missing: [[0, 1], [2, 3]] },
    }));
    const leaves = new Uint8Array(96).fill(7);
    expect(await r.begin(content, leaves, true, new Map([[2, 77n], [0, 70n]]))).toEqual({
      fileId: 9007199254740993n, startPos: 40n, chunkSize: 4n, chunks: 3, dedup: false, completed: false, capability: new TextEncoder().encode("cap"), missing: [[0, 1], [2, 3]],
    });
    expect(seen[0]).toMatchObject({ method: "POST", url: "/v1/uploads" });
    expect(JSON.parse(seen[0]!.body.toString())).toEqual({
      fileSize: 10, dataHash: hash, chunkHashes: Buffer.from(leaves).toString("base64"), resume: true, moved: [[0, "70"], [2, "77"]],
    });
    expect(signerOf(seen[0]!, uploadOf).signer).toBe(addressOf(key));
  });

  it("begins afresh without resume or moved, and reads a dedup's missing capability as none", async () => {
    const { r, seen } = await relayer(() => ({ status: 200, body: { fileId: "5", startPos: "0", chunkSize: 4, chunks: 3, dedup: true, missing: [] } }));
    expect(await r.begin(content, new Uint8Array(96), false, new Map())).toMatchObject({ fileId: 5n, dedup: true, capability: new Uint8Array(), missing: [] });
    expect(Object.keys(JSON.parse(seen[0]!.body.toString()))).toEqual(["fileSize", "dataHash", "chunkHashes"]);
  });

  // LB-32: the owner and the label are in the begin's body, the label as
  // lower-case hex, and in the Upload statement of the begin, every part and
  // the completion.
  it("uploads with owner and label: named in the begin, signed on every call", async () => {
    const owner = "0193a8f0-6c1e-7a00-8000-00000000000a";
    const label = new TextEncoder().encode("zg-kv");
    const named = { ...content, owner, label };
    const { r, seen } = await relayer((req) => ({
      status: 200,
      body: req.url === "/v1/uploads"
        ? { fileId: "12", startPos: "0", chunkSize: 4, chunks: 3, dedup: false, completed: false, capability: "Y2Fw", missing: [[0, 3]] }
        : req.method === "PUT" ? { stored: [[0, 3]], moved: [] } : { fileId: "12", dataHash: hash },
    }));
    await r.begin(named, new Uint8Array(96), false, new Map());
    await r.part(named, 12n, 0, new TextEncoder().encode("cap"), new Uint8Array(10));
    await r.complete(named, 12n, new Map());
    expect(JSON.parse(seen[0]!.body.toString())).toMatchObject({ owner, label: "7a672d6b76" });
    const signed = (signedAt: bigint): Statement => ({ kind: "Upload", owner, label, dataHash: unhex(hash), fileSize: 10n, signedAt });
    for (const s of seen) expect(signerOf(s, signed).signer, `${s.method} ${s.url}`).toBe(addressOf(key));
  });

  it("sends a part's bytes with the permission, signed over the upload's content", async () => {
    const { r, seen } = await relayer(() => ({ status: 200, body: { stored: [[2, 4]], moved: [[3, "99"]] } }));
    const bytes = Uint8Array.from({ length: 8 }, (_, i) => i);
    expect(await r.part(content, 12n, 2, new TextEncoder().encode("cap"), bytes)).toEqual({ stored: [[2, 4]], moved: new Map([[3, 99n]]) });
    expect(seen[0]).toMatchObject({ method: "PUT", url: "/v1/uploads/12/chunks/2", body: Buffer.from(bytes) });
    expect(seen[0]!.headers).toMatchObject({ "x-0g-capability": Buffer.from("cap").toString("base64"), "content-type": "application/octet-stream", "content-length": "8" });
    expect(signerOf(seen[0]!, uploadOf).signer).toBe(addressOf(key));
  });

  it("ends a part when its signal fires, with the signal's reason", async () => {
    const { r } = await relayer(() => new Promise<Answer>(() => {})); // never answers
    const ac = new AbortController();
    const reason = new Error("stopped");
    setTimeout(() => ac.abort(reason), 20);
    await expect(r.part(content, 12n, 0, new Uint8Array(3), new Uint8Array(8), ac.signal)).rejects.toBe(reason);
  });

  it("completes an upload with the moved map, signed over its content", async () => {
    const { r, seen } = await relayer(() => ({ status: 200, body: { fileId: "12", dataHash: hash } }));
    await r.complete(content, 12n, new Map([[1, 5n]]));
    expect(seen[0]).toMatchObject({ method: "POST", url: "/v1/uploads/12/complete" });
    expect(JSON.parse(seen[0]!.body.toString())).toEqual({ moved: [[1, "5"]] });
    expect(signerOf(seen[0]!, uploadOf).signer).toBe(addressOf(key));
  });

  it("lists the key's account's files a page at a time, signed as a List", async () => {
    const page = { files: [{ fileId: "9007199254740993", dataHash: hash, fileSize: 10, availableAt: 1_790_000_000, public: true, object: false, paidBy: "acct" }], next: "9007199254740993" };
    const { r, seen } = await relayer((req) => ({ status: 200, body: req.url.includes("before") ? { files: [] } : page }));
    expect(await r.listFiles(1)).toEqual({
      files: [{ fileId: 9007199254740993n, dataHash: hash, size: 10n, availableAt: new Date(1_790_000_000_000), public: true, object: false, paidBy: "acct" }], next: 9007199254740993n,
    });
    expect(await r.listFiles(undefined, 9007199254740993n)).toEqual({ files: [] });
    const lists = seen.filter((x) => x.url.startsWith("/v1/files"));
    expect(lists.map((x) => x.url)).toEqual(["/v1/files?limit=1", "/v1/files?before=9007199254740993"]);
    for (const x of lists) expect(signerOf(x, (signedAt) => ({ kind: "List", signedAt })).signer).toBe(addressOf(key));
  });

  it("refuses a listed file without its public and object bits, or its payer, as malformed", async () => {
    const file = { fileId: "9", dataHash: hash, fileSize: 10, availableAt: 1_790_000_000, public: true };
    for (const bad of [file, { ...file, object: false }]) {
      const { r } = await relayer(() => ({ status: 200, body: { files: [bad] } }));
      await expect(r.listFiles()).rejects.toThrow(/malformed.*public and object.*paidBy/);
    }
  });

  // paid-by-design.md §3: the body names who pays, and the signature covers it.
  it("names a publish's payer in its body, and sends no body when readers pay", async () => {
    const file = unhex(hash);
    const { r, seen } = await relayer(() => ({ status: 200, body: { fileId: "9", public: true, object: false, accountId: "acct", paidBy: "acct" } }));
    expect(await r.publish(file, false, OWNER_PAYS)).toEqual({ fileId: 9n, public: true, object: false, accountId: "acct", paidBy: "acct" });
    await r.publish(file, true, READERS_PAY);
    const [paid, readers] = seen.filter((x) => x.method === "PUT");
    expect(paid).toMatchObject({ url: `/v1/files/${hash}/public`, headers: { "content-type": "application/json" } });
    expect(JSON.parse(paid!.body.toString())).toEqual({ paidBy: "owner" });
    expect(signerOf(paid!, (signedAt) => ({ kind: "Publish", dataHash: file, paidBy: "owner", signedAt })).signer).toBe(addressOf(key));
    expect(readers).toMatchObject({ url: `/v1/files/${hash}/public?object=true` });
    expect(readers!.body).toHaveLength(0);
    expect(signerOf(readers!, (signedAt) => ({ kind: "PublishObject", dataHash: file, paidBy: "", signedAt })).signer).toBe(addressOf(key));
  });

  // §4: another account's agreement goes in the body beside its id, which
  // the publish's own signature covers.
  it("carries another account's agreement in a publish's body", async () => {
    const file = unhex(hash);
    const account = "0193a8f0-6c1e-7a00-8000-00000000000b";
    const { r, seen } = await relayer(() => ({ status: 200, body: { fileId: "9", public: true, object: false, accountId: "acct", paidBy: account } }));
    await r.publish(file, false, { account, signedAt: 1_800_000_000n, signature: new Uint8Array(65).fill(0xab) });
    const put = seen.find((x) => x.method === "PUT")!;
    expect(JSON.parse(put.body.toString())).toEqual({ paidBy: account, payerSignedAt: 1_800_000_000, payerSignature: "0x" + "ab".repeat(65) });
    expect(signerOf(put, (signedAt) => ({ kind: "Publish", dataHash: file, paidBy: account, signedAt })).signer).toBe(addressOf(key));
  });

  it("stops paying by a DELETE of the file's payer, signed over its owner, and refuses an answer without stopped", async () => {
    const file = unhex(hash);
    const owner = "0193a8f0-6c1e-7a00-8000-00000000000a";
    let body: object = { stopped: true };
    const { r, seen } = await relayer(() => ({ status: 200, body }));
    expect(await r.stopPaying(owner, file)).toBe(true);
    const stop = seen.find((x) => x.method === "DELETE")!;
    expect(stop.url).toBe(`/v1/files/${hash}/payer?owner=${owner}`);
    expect(signerOf(stop, (signedAt) => ({ kind: "StopPaying", owner, dataHash: file, signedAt })).signer).toBe(addressOf(key));
    body = {};
    await expect(r.stopPaying(owner, file)).rejects.toThrow(/malformed.*stopped/);
  });

  it("refuses a visibility answer without who pays as malformed", async () => {
    const { r } = await relayer(() => ({ status: 200, body: { fileId: "9", public: true, object: false, accountId: "acct" } }));
    await expect(r.publish(unhex(hash), false, READERS_PAY)).rejects.toThrow(/malformed.*accountId and paidBy/);
  });
});

describe("RelayerClient's hot calls", () => {
  // A hot node that fails is left for another, so its GET is made once,
  // and a silent one is given up on at hotHeaderTimeoutMs, not the
  // relayerTimeoutMs a part needs.
  it("GETs a ticket's URL once, from a byte against an ETag, giving up on silence at hotHeaderTimeoutMs", async () => {
    const node = await serveHttp((req) => (req.url.startsWith("/busy") ? refusal(503, "Unavailable", "AT_CAPACITY", true) : { status: 206, body: "rest" }));
    closers.push(node.close);
    const { r } = await relayer(() => ({ status: 500 }), { tuning: { ...fast, controlPlaneWaitMs: 5_000, hotHeaderTimeoutMs: 300 } });
    const res = await r.hotStream(`${node.url}/v1/files/${hash}?ticket=t-1`, 4n, '"etag"');
    expect([res.status, await res.text()]).toEqual([206, "rest"]);
    expect(node.seen[0]).toMatchObject({ method: "GET", url: `/v1/files/${hash}?ticket=t-1`, headers: { range: "bytes=4-", "if-match": '"etag"' } });
    const err = await r.hotStream(`${node.url}/busy?ticket=t-1`, 0n, undefined).catch((e) => e);
    expect(err).toMatchObject({ status: 503, answer: { reason: "AT_CAPACITY" } });
    expect(node.seen).toHaveLength(2);

    const silent = await serveHttp(() => new Promise<Answer>(() => {}));
    closers.push(silent.close);
    const start = Date.now();
    const quiet = await r.hotStream(`${silent.url}/v1/files/${hash}?ticket=t-1`, 0n, undefined).catch((e) => e);
    expect(quiet).toMatchObject({ status: 0, answer: { retry: true } });
    expect(Date.now() - start).toBeLessThan(3_000);
    expect(silent.seen).toHaveLength(1);
  });

  it("names a failing hot node by its host, never by the URL, whose ticket bills the user", async () => {
    const node = await serveHttp(() => refusal(401, "PermissionDenied", "TICKET_EXPIRED"));
    closers.push(node.close);
    const { r } = await relayer(() => ({ status: 500 }));
    for (const url of [`${node.url}/v1/files/${hash}?ticket=secret-ticket`, `http://127.0.0.1:1/v1/files/${hash}?ticket=secret-ticket`]) {
      const err = await r.hotStream(url, 0n, undefined).catch((e) => e);
      expect(err.message, url).toContain(`hot node ${new URL(url).host}`);
      expect(err.message, url).not.toContain("secret-ticket");
      expect(err.message, url).not.toContain("relayer");
    }
  });
});

describe("RelayerClient's tickets and standing", () => {
  const hotOf = (signedAt: bigint): Statement => ({ kind: "HotDownload", dataHash: unhex(hash), signedAt });
  const ticket = { url: `https://hot.example/v1/files/${hash}?ticket=t-1`, ticket: "t-1", providerId: "18446744073709551615", fileSize: 10, maxBytes: 20, chunkSize: 4, expiresAt: 1_790_000_000 };

  it("asks for a hot ticket signed as the user's HotDownload, avoiding the providers given", async () => {
    const { r, seen } = await relayer(() => ({ status: 200, body: ticket }));
    expect(await r.hotTicket(unhex(hash), { avoid: [7n, 8n] })).toEqual({ url: ticket.url, providerId: 2n ** 64n - 1n, fileSize: 10n, maxBytes: 20n, chunkSize: 4n, expiresAt: new Date(1_790_000_000_000) });
    expect(seen[0]).toMatchObject({ method: "POST", url: `/v1/hot/${hash}`, headers: { "content-type": "application/json" } });
    expect(JSON.parse(seen[0]!.body.toString())).toEqual({ avoid: ["7", "8"] });
    expect(signerOf(seen[0]!, hotOf).signer).toBe(addressOf(key));
    await r.hotTicket(unhex(hash), { avoid: [] });
    expect(JSON.parse(seen[1]!.body.toString())).toEqual({});
  });

  it.each([
    ["capped at its file's bytes (ticket_reads 1)", { maxBytes: 10 }, 10n, 10n],
    ["for a 0-byte file capped at 0", { fileSize: 0, maxBytes: 0 }, 0n, 0n],
  ])("takes a ticket %s", async (_name, change, fileSize, maxBytes) => {
    const { r } = await relayer(() => ({ status: 200, body: { ...ticket, ...change } }));
    expect(await r.hotTicket(unhex(hash), { avoid: [] })).toMatchObject({ fileSize, maxBytes });
  });

  it.each([
    ["no chunk size", { chunkSize: 0 }],
    ["a chunk past the protocol's largest", { chunkSize: MAX_CHUNK_SIZE + 1 }],
    ["a negative size", { fileSize: -1 }],
    ["a cap below its file", { maxBytes: 9 }],
    ["no cap", { maxBytes: undefined }],
    ["a URL in the clear", { url: "http://hot.example/v1/files/x?ticket=t-1" }],
    ["no URL", { url: "/v1/files/x?ticket=t-1" }],
  ])("takes a ticket with %s as the relayer's malformed answer, never showing it", async (_name, change) => {
    const { r } = await relayer(() => ({ status: 200, body: { ...ticket, ...change } }));
    const err = await r.hotTicket(unhex(hash), { avoid: [] }).catch((e) => e);
    expect(err).toBeInstanceOf(StorageError);
    expect(err.message).toMatch(/malformed/);
    expect(err.message).not.toContain("t-1");
  });

  // NO_HOT_NODE says retry, yet the relayer has no node left to offer:
  // the user hears of it at once.
  it("throws NO_HOT_NODE and a 402 at once; rides out what may pass", async () => {
    for (const [status, code, reason, retry] of [[503, "Unavailable", "NO_HOT_NODE", true], [402, "FailedPrecondition", "ACCOUNT", false]] as const) {
      const { r, seen } = await relayer(() => refusal(status, code, reason, retry), { tuning: { ...fast, controlPlaneWaitMs: 5_000 } });
      await expect(r.hotTicket(unhex(hash), { avoid: [] })).rejects.toMatchObject({ status, answer: { reason } });
      expect(seen, reason).toHaveLength(1);
    }
    let n = 0;
    const { r } = await relayer(() => (++n === 1 ? refusal(429, "ResourceExhausted", "RATE_LIMITED") : { status: 200, body: ticket }), { tuning: { ...fast, controlPlaneWaitMs: 5_000 } });
    await expect(r.hotTicket(unhex(hash), { avoid: [] })).resolves.toMatchObject({ providerId: 2n ** 64n - 1n });
  });

  it("has no fileInfo or stream: every download reads hot nodes on tickets", () => {
    const r = new RelayerClient(relayerURL("http://127.0.0.1:1"), domain, undefined, fast);
    closers.push(() => r.close());
    expect("fileInfo" in r).toBe(false);
    expect("stream" in r).toBe(false);
  });

  it("asks for a ticket anonymously without a key, the body carrying the grant, owner and list as given", async () => {
    const { r, seen } = await relayer(() => ({ status: 200, body: ticket }), { keyless: true });
    const objectList = Uint8Array.of(9, 8, 7);
    const grant = "G".repeat(152);
    const owner = "11111111-2222-4333-8444-555555555555";
    await r.hotTicket(unhex(hash), { avoid: [7n], grant, owner, objectList });
    expect(seen.map((s) => s.url)).toEqual([`/v1/hot/${hash}`]);
    expect(Object.keys(seen[0]!.headers).filter((h) => h.startsWith("x-0g-"))).toEqual([]);
    expect(JSON.parse(seen[0]!.body.toString())).toEqual({ avoid: ["7"], grant, objectList: Buffer.from(objectList).toString("base64"), owner });
  });

  it("signs a ticket with a key, and sends a grant beside the signature", async () => {
    const { r, seen } = await relayer(() => ({ status: 200, body: ticket }));
    await r.hotTicket(unhex(hash), { avoid: [], grant: "G".repeat(152) });
    expect(signerOf(seen[0]!, hotOf).signer).toBe(addressOf(key));
    expect(JSON.parse(seen[0]!.body.toString())).toEqual({ grant: "G".repeat(152) });
  });

  it("signs standing() with a Standing statement", async () => {
    const standing = { accountId: "acc", principalId: "pri", keyId: "key", verdict: "serve", reason: "", resetsAt: 0, unpaidSince: 0, reclaimAt: 0, emailBound: true, allowanceMicros: 4_000_000 };
    const now = 1_790_000_000_500;
    const { r, seen } = await relayer(() => ({ status: 200, body: standing }), { now: () => now });
    expect(await r.standing()).toEqual({ accountId: "acc", principalId: "pri", keyId: "key", verdict: "serve", allowanceMicros: 4_000_000n, emailBound: true });
    const get = seen.find((s) => s.url === "/v1/standing")!;
    expect(get).toMatchObject({ method: "GET", headers: { "x-0g-signed-at": "1790000000" } });
    expect(signerOf(get, (signedAt) => ({ kind: "Standing", signedAt }))).toEqual({ signer: addressOf(key), signedAt: 1_790_000_000n });

    const unbounded = { accountId: "acc", principalId: "pri", keyId: "key", verdict: "stop", reason: "key_budget", resetsAt: 1_767_225_600, unpaidSince: 0, reclaimAt: 0, emailBound: true };
    const { r: r2 } = await relayer(() => ({ status: 200, body: unbounded }));
    const s = await r2.standing();
    expect("allowanceMicros" in s).toBe(false);
    expect(s).toEqual({ accountId: "acc", principalId: "pri", keyId: "key", verdict: "stop", reason: "key_budget", resetsAt: new Date(1_767_225_600_000), emailBound: true });

    for (const bad of [{ verdict: "maybe" }, { accountId: 5 }, { allowanceMicros: -1 }, { allowanceMicros: "5" }, { resetsAt: "0" }]) {
      const { r: r3 } = await relayer(() => ({ status: 200, body: { ...standing, ...bad } }));
      await expect(r3.standing(), JSON.stringify(bad)).rejects.toThrow(/malformed/);
    }
  });

  it("needs userKey for a standing", async () => {
    const r = new RelayerClient(relayerURL("http://127.0.0.1:1"), domain, undefined, fast);
    closers.push(() => r.close());
    await expect(r.standing()).rejects.toThrow(UsageError);
  });
});
