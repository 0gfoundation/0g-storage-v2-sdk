import { readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { vector } from "./support/vectors.js";

// The README is pinned to the account model: a key registered with
// registerKey, balance() as the account's standing and the account's
// refusals; the allowance names a sponsorship's cap among its bounds.
describe("the README", () => {
  // Apps install the release they read about: the install line names the
  // package's own version, which ts-publish checks the release tag against.
  it("installs the package's own version", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    const pkg = JSON.parse(await readFile(fileURLToPath(new URL("../package.json", import.meta.url)), "utf8")) as { name: string; version: string };
    expect(guide).toContain(`npm install ${pkg.name}@${pkg.version}\n`);
  });

  // The signing check spells out the relay vector it uses, domain and all,
  // and links to no file of the private source repository, which a reader
  // on npm cannot open.
  it("spells out its signing vector, linking into no private file", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    const upload = vector<{ cases: { name: string; verifying_contract: string; digest: string; signature: string }[] }>("testdata/conformance/relay.json").cases.find((c) => c.name === "upload");
    expect(upload).toBeDefined();
    for (const want of [upload!.verifying_contract, upload!.digest, upload!.signature]) {
      expect(guide).toContain(want);
    }
    expect(guide).not.toContain("0gfoundation/0g-storage-v2/");
  });

  it("teaches registerKey and the account's standing", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    for (const want of ["registerKey(", "balance()", "allowanceMicros", "absent when no cap or budget is set", "InsufficientBalanceError", "resetsAt", "consoleUrl", "no_funds", "sponsorship's cap", "reclaimAt", "emailBound", "TICKET_EXHAUSTED"]) {
      expect(guide).toContain(want);
    }
    // process.env gives string | undefined, which mgmtKey (a string) refuses
    // under strict type-checking: the example reads it into a checked const.
    expect(guide).not.toContain("mgmtKey: process.env");
  });

  // Files are private to their account until published or shared, every
  // download reads hot nodes, an object delete reads its list as a billed
  // download, and the operators still hold the bytes in plaintext. Nothing
  // teaches files public by default, a free download or the relayer's
  // removed routes.
  it("teaches private reads", async () => {
    const guide = (await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8")).split(/\s+/).join(" ");
    for (const want of ["Files are private to their account", "not found, or not readable with this key", "hold the bytes in plaintext", "sees every file that is downloaded", "billed as a download", "NO_HOT_NODE"]) {
      expect(guide).toContain(want);
    }
    expect(guide).not.toMatch(/Files are public|served free|Anyone reads a file|downloads are open|hot: true|\/v1\/objects/);
  });

  // A download reads with a key, a grant or neither (a public file, owner
  // naming who pays); a listed file says whether it is public; an outside
  // reader's refusals and the hot wait are named.
  it("teaches downloads with a key, a grant or neither", async () => {
    const guide = (await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8")).split(/\s+/).join(" ");
    for (const want of ["download(dataHash, \"photo.jpg\", { grant })", "download(dataHash, \"photo.jpg\", { owner })", "downloadObject(objectId, \"disk.img\", { grant })", "without a `userKey`", "public, object", "OwnerCannotPayError", "OWNER_CANNOT_PAY", "HOT_BUSY", "up to 3 minutes", "Retry-After", "gives no answer and is named again", "not found, or not readable with this key or grant"]) {
      expect(guide).toContain(want);
    }
  });

  // Sharing and publishing: each call, its answer and its bounds, the
  // exports that go with them, another account's agreement to pay and its
  // stop, what outside readers cost the account, and that an app sharing its
  // users' uploads never shares them as objects.
  it("teaches sharing and publishing", async () => {
    const guide = (await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8")).split(/\s+/).join(" ");
    for (const want of ["## Sharing and publishing", "client.share(dataHash", "client.shareObject(objectId", "client.endLinks(dataHash)", "client.setPublic(dataHash, true)", "client.setPublic(dataHash, true, { paidBy: \"owner\" })", "client.publishObject(objectId, { paidBy: \"owner\" })", "{ public: true, paidBy: \"owner\" }", "`PublishOptions`", "READER_PAYS", "each reader pays", "expiresInSecs", "604800", "shareExpiresInSecs", "DEFAULT_SHARE_EXPIRES_IN_SECS", "MAX_GRANT_LIFE_SECS", "decodeGrant", "`Grant`", "`Link`", "`Published`", "`LinksEnded`", "stored and private", "clock is behind", "never `shareObject`", "### Another account pays", "payer.payForDownloads({ owner, dataHash })", "client.setPublic(dataHash, true, { paidBy: agreement })", "payer.stopPaying({ owner, dataHash })", "`object: true`", "PAYER_SIGNATURE_INVALID", "within 15 minutes", "storage.publish", "whose member is the account's own id", "set an account budget", "unverified"]) {
      expect(guide).toContain(want);
    }
  });

  // Labels and upload grants: an upload for another account under a label,
  // the label on lookups and deletes with the file id expected, the grant
  // calls an owner or admin makes, the listing of a label's uploads, and the
  // two grant refusals.
  it("teaches owner, label and upload grants", async () => {
    const guide = (await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8")).split(/\s+/).join(" ");
    for (const want of ["## Labels and upload grants", "client.grantUpload(writerAccountId, { label: \"inbox\", dailyByteCap: 1n << 30n })", "client.revokeUpload(writerAccountId, { label: \"inbox\" })", "client.listUploadGrants()", "writer.upload(\"report.pdf\", { owner: ownerAccountId, label: \"inbox\" })", "client.listUploads({ label: \"inbox\" })", "client.fileStatus(dataHash, { label: \"inbox\" })", "client.delete(dataHash, { label: \"inbox\", expectedFileId: fileId })", "unlabelled files only", "an owner or admin", "NO_UPLOAD_GRANT", "UPLOAD_GRANT_CAP", "completeThrough"]) {
      expect(guide).toContain(want);
    }
  });

  // A page plays a file by setting an element's src to a link, a share
  // link or a public file's: it signs nothing and renews nothing, since the
  // relayer answers each GET with a 307 to a fresh ticket.
  it("plays a file in a <video> from a link, signing and renewing nothing", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    const start = guide.indexOf("function linkOf(");
    expect(start).toBeGreaterThan(0);
    const snippet = guide.slice(start, guide.indexOf("```", start));
    const AsyncFunction = Object.getPrototypeOf(async () => {}).constructor as new (...args: string[]) => (...args: unknown[]) => Promise<unknown>;
    const video = { src: "" };
    const grant = "g".repeat(152);
    const run = (tail: string) => new AsyncFunction("document", "RELAYER", "dataHash", "grant", snippet + tail)({ querySelector: () => video }, "https://relayer.example", "ab", grant);
    await run("");
    expect(video.src).toBe(`https://relayer.example/v1/files/ab?grant=${grant}`);
    expect(await run("\nreturn linkOf(dataHash, { owner: \"acc\" });")).toBe("https://relayer.example/v1/files/ab?owner=acc");
    expect(guide).toContain("/v1/files/${dataHash}?owner=${accountId}");
    expect(guide).not.toContain('addEventListener("error"');
  });

  // A page asks for a ticket itself signed with a key, or anonymously with
  // a grant or an owner: no signature header then, the grant in the body.
  it("asks for a ticket anonymously with a grant, sending no signature", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    const start = guide.indexOf("async function hotTicket(");
    expect(start).toBeGreaterThan(0);
    const snippet = guide.slice(start, guide.indexOf("```", start));
    const asked: { path: string; headers: Record<string, string>; body: string }[] = [];
    const call = async (_method: string, path: string, opts: { headers: Record<string, string>; body: string }) => {
      asked.push({ path, ...opts });
      return { url: "https://hot.example/t" };
    };
    const signed = async () => ({ "X-0G-Signature": "0x00", "X-0G-Signed-At": "1" });
    const fetched: string[] = [];
    const fetch = async (url: string) => { fetched.push(url); return {}; };
    const AsyncFunction = Object.getPrototypeOf(async () => {}).constructor as new (...args: string[]) => (...args: unknown[]) => Promise<unknown>;
    await new AsyncFunction("call", "signed", "fetch", "dataHash", "grant", snippet)(call, signed, fetch, "ab", "g".repeat(152));
    expect(asked).toHaveLength(1);
    const [ask] = asked;
    expect(ask!.path).toBe("/v1/hot/ab");
    expect(Object.keys(ask!.headers)).not.toContain("X-0G-Signature");
    expect(JSON.parse(ask!.body)).toMatchObject({ avoid: [], grant: "g".repeat(152) });
    expect(fetched).toEqual(["https://hot.example/t"]);
  });

  // DK-02: an owner's log readers: the three calls, what a reader's keys
  // may do, billed to the owner, a listing naming the owner, and the
  // refusal a reader not granted meets.
  it("teaches log readers", async () => {
    const guide = (await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8")).split(/\s+/).join(" ");
    for (const want of ["client.grantLogReader(readerAccountId, { label: \"inbox\" })", "client.revokeLogReader(readerAccountId, { label: \"inbox\" })", "client.listLogReaders()", "reader.listUploads({ owner: ownerAccountId, label: \"inbox\" })", "billed to the owner", "NOT_A_LOG_READER"]) {
      expect(guide).toContain(want);
    }
  });

  // TS-24: the KV section teaches the client of a KV node: connect, direct
  // writes through storage, the re-send budget, cleanup, the label, a wait
  // ended pending and the signal ending it. None of the old client's names.
  it("teaches the KV client", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    const start = guide.indexOf("\n## KV\n");
    expect(start).toBeGreaterThan(0);
    const end = guide.indexOf("\n## ", start + 1);
    const kv = guide.slice(start, end < 0 ? undefined : end);
    // DK-02: the node's account, which the owner makes its log reader; K8:
    // status' wait, why the node waits on the owner.
    for (const want of ["KvClient.connect(", "storage:", "maxResends", "cleanup(", "KV_LABEL", "KvPendingError", "signal", "kv.account", "grantLogReader(kv.account, { label: KV_LABEL })", "`wait`", "not_a_log_reader", "owner_cannot_pay"]) {
      expect(kv).toContain(want);
    }
    const pkg = JSON.parse(await readFile(fileURLToPath(new URL("../package.json", import.meta.url)), "utf8")) as { description: string };
    expect(pkg.description).toContain("a client of a KV node");
    for (const old of ["KvClient.dial(", "runTxn", "KvAbortError", "KvUnknownOutcomeError", "controlAttempts"]) {
      expect(guide).not.toContain(old);
    }
  });

  // The browser section signs the visibility statements, naming who pays,
  // calls their routes, reads a listed file's visibility and payer and the
  // changedAt of a refused change, and gives the relayer's ticket and link
  // rates per client.
  it("publishes, unpublishes and ends links over HTTP", async () => {
    const guide = (await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8")).split(/\s+/).join(" ");
    for (const want of ["Publish: [{ name: \"dataHash\", type: \"bytes32\" }, { name: \"paidBy\", type: \"string\" }, { name: \"signedAt\", type: \"uint64\" }]", "body: JSON.stringify({ paidBy: \"owner\" })", "`paidBy: \"\"`", "PublishObject: [", "Unpublish: [", "EndReadGrants: [", "`/v1/files/${dataHash}/public`", "`/v1/files/${dataHash}/public?object=true`", "`/v1/files/${dataHash}/grants`", "PayForDownloads: [", "StopPaying: [", "payerSignedAt", "payerSignature", "`/v1/files/${dataHash}/payer?owner=${owner}`", "`{ stopped }`", "{ fileId, public, object, accountId, paidBy }", "{ fileId, grantsCutoff }", "availableAt, public, object, paidBy", "changedAt", "`publish`", "10 unsigned hot ticket requests", "20 link requests", "256 ticket requests in flight"]) {
      expect(guide).toContain(want);
    }
    expect(guide).not.toContain("2 unsigned hot ticket requests");
  });
});
