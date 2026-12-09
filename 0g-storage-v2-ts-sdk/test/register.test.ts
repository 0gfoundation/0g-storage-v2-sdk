import { mkdtemp, readFile, rm, stat, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Wallet } from "ethers";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { UsageError } from "../src/errors.js";
import { AccountServiceError, registerKey, type RegisterOptions } from "../src/register.js";
import { FakeAccounts } from "./support/accounts.js";

const CREATE = "POST /v1/accounts/{id}/keys";
const ADA = "ada@example.com";

describe("registerKey", () => {
  let fake: FakeAccounts;
  let dir: string;
  let opts: RegisterOptions;
  let keyFile: string;
  // code answers the code the fake mailed, recording the address it was asked with.
  const asked: string[] = [];
  const code = async (address: string) => (asked.push(address), fake.codeFor(address));
  const bodies = (r: string) => fake.seen.filter((s) => `${s.method} ${s.url}`.replace(/accounts\/[^/]+\/keys/, "accounts/{id}/keys") === r);

  beforeEach(async () => {
    fake = await FakeAccounts.start({ domain: "console.example" });
    dir = await mkdtemp(join(tmpdir(), "register-"));
    keyFile = join(dir, "user.key");
    opts = { accountService: fake.url, console: "https://console.example", chainId: 16602, backoffMs: 1 };
    asked.length = 0;
  });
  afterEach(async () => {
    await fake.close();
    await rm(dir, { recursive: true, force: true });
  });

  it("registers by email and saves the key first", async () => {
    const got = await registerKey({ email: ADA, code }, { ...opts, keyFile });
    expect(asked).toEqual([ADA]);
    expect(got.accountId).toBe(fake.personal(ADA));
    expect(got.principalId).toBe(fake.userAccount(ADA).principal_id);
    expect(got.key).toMatch(/^0x[0-9a-f]{64}$/);
    expect(got.address).toBe(new Wallet(got.key).address);
    expect((await stat(keyFile)).mode & 0o777).toBe(0o600);
    expect(await readFile(keyFile, "utf8")).toBe(`${got.key.toLowerCase()}\n`);
    const [create] = bodies(CREATE);
    expect(JSON.parse(create!.body.toString())).toEqual({
      type: "signed", principal_id: got.principalId, purpose: "product", name: "0g-storage-v2-ts-sdk", products: ["storage"], expires_at: 0,
      address: got.address, nonce: expect.stringMatching(/^[0-9a-f]{32}$/), signature: expect.stringMatching(/^0x[0-9a-f]{130}$/),
    });
  });

  it("signs in by wallet under the console's domain, the wallet a key only when asked, with a warning", async () => {
    const warn = vi.spyOn(process, "emitWarning").mockImplementation(() => {});
    onTestFinished(() => warn.mockRestore());
    const wallet = Wallet.createRandom();
    const got = await registerKey({ walletKey: wallet.privateKey }, { ...opts, keyFile });
    expect(warn).not.toHaveBeenCalled();
    expect(got.address).not.toBe(wallet.address);
    expect(fake.signInMessages[0]).toMatch(/^console\.example wants you to sign in with your Ethereum account:\n/);
    expect(got.accountId).toBe(fake.personal(wallet.address));

    const other = Wallet.createRandom();
    const walletFile = join(dir, "wallet.key");
    await writeFile(walletFile, other.privateKey + "\n", { mode: 0o600 });
    const own = await registerKey({ walletKey: walletFile }, { ...opts, walletAsKey: true });
    expect(own.address).toBe(other.address);
    expect(own.address).toBe(fake.lastWalletAddress);
    expect(own.key).toBe(other.privateKey);
    expect(warn.mock.calls).toEqual([["the wallet you sign in with is now also a storage key of the account: " +
      "anyone holding it can use and spend the account, and removing the wallet from your user revokes the key"]]);

    await expect(registerKey({ walletKey: other.privateKey }, { ...opts, walletAsKey: true, keyFile: join(dir, "no.key") })).rejects.toThrow(UsageError);
  });

  it("registers with a management key, which names its account and principal", async () => {
    const mk = fake.mgmtKey(ADA);
    await expect(registerKey({ mgmtKey: mk.token }, { ...opts, keyFile, account: mk.account })).rejects.toThrow(UsageError);
    expect(fake.calls("POST /v1/keys/nonce")).toBe(0);
    const got = await registerKey({ mgmtKey: mk.token }, { ...opts, keyFile, account: mk.account, principal: mk.principal });
    expect(got.principalId).toBe(mk.principal);
    expect(got.accountId).toBe(mk.account);
    expect(bodies(CREATE)[0]!.headers.authorization).toBe(`Bearer ${mk.token}`);
  });

  it("picks the personal account, another by name, never as a billing manager", async () => {
    const admin = fake.join(ADA, "admin");
    const billing = fake.join(ADA, "billing");
    const file = (n: string) => ({ ...opts, keyFile: join(dir, `${n}.key`) });
    expect((await registerKey({ email: ADA, code }, file("a"))).accountId).toBe(fake.personal(ADA));
    const inAdmin = await registerKey({ email: ADA, code }, { ...file("b"), account: admin });
    expect([inAdmin.accountId, inAdmin.principalId]).toEqual([admin, fake.userAccount(ADA, admin).principal_id]);
    await expect(registerKey({ email: ADA, code }, { ...file("c"), account: billing })).rejects.toThrow(/billing manager/);
    await expect(registerKey({ email: ADA, code }, { ...file("d"), account: "0193a8f0-6c1e-7a00-8000-0000000000ff" })).rejects.toThrow(/\(personal, owner\)/);
    expect(fake.calls("POST /v1/keys/nonce")).toBe(2);
  });

  it("retries what is safe, under one Idempotency-Key, and never a sign-in", async () => {
    fake.fail("POST /v1/keys/nonce", 503, "unavailable", 2);
    fake.fail(CREATE, 502, "bad_gateway", 2);
    const got = await registerKey({ email: ADA, code }, { ...opts, keyFile });
    expect(got.accountId).toBe(fake.personal(ADA));
    const creations = bodies(CREATE);
    expect(creations).toHaveLength(3);
    expect(new Set(creations.map((c) => c.headers["idempotency-key"]))).toEqual(new Set([expect.stringMatching(/^[0-9a-f]{32}$/)]));
    expect(new Set(creations.map((c) => c.body.toString())).size).toBe(1);

    const verifies = fake.calls("POST /v1/auth/email/verify");
    fake.fail("POST /v1/auth/email/verify", 503, "unavailable");
    await expect(registerKey({ email: ADA, code }, { ...opts, keyFile: join(dir, "b.key") })).rejects.toMatchObject({ status: 503, outcomeUnknown: false });
    expect(fake.calls("POST /v1/auth/email/verify")).toBe(verifies + 1);
  });

  it("keeps the key when the outcome is unknown, removes it after a refusal", async () => {
    fake.cut(CREATE, 3);
    await expect(registerKey({ email: ADA, code }, { ...opts, keyFile })).rejects.toMatchObject({ status: 0, outcomeUnknown: true });
    expect(await readFile(keyFile, "utf8")).toMatch(/^0x[0-9a-f]{64}\n$/);

    fake.fail(CREATE, 502, "bad_gateway");
    fake.fail(CREATE, 409, "key_taken");
    const taken = join(dir, "taken.key");
    await expect(registerKey({ email: ADA, code }, { ...opts, keyFile: taken })).rejects.toMatchObject({ outcomeUnknown: true, reason: "key_taken" });
    await expect(stat(taken)).resolves.toBeDefined();

    fake.fail(CREATE, 503, "unavailable", 3);
    const busy = join(dir, "busy.key");
    await expect(registerKey({ email: ADA, code }, { ...opts, keyFile: busy })).rejects.toMatchObject({ status: 503, outcomeUnknown: true });
    await expect(stat(busy)).resolves.toBeDefined();

    const mk = fake.mgmtKey(ADA);
    fake.fail(CREATE, 403, "forbidden");
    const refused = join(dir, "refused.key");
    const err = await registerKey({ mgmtKey: mk.token }, { ...opts, keyFile: refused, account: mk.account, principal: mk.principal }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(AccountServiceError);
    expect(err).toMatchObject({ status: 403, reason: "forbidden", outcomeUnknown: false });
    await expect(stat(refused)).rejects.toThrow(/ENOENT/);
    const part = mk.token.slice(3, 13);
    expect(String(err)).not.toContain(part);
    expect(JSON.stringify(err)).not.toContain(part);
  });

  it("never writes over a key file, and asks nothing first", async () => {
    await writeFile(keyFile, "x");
    await expect(registerKey({ email: ADA, code }, { ...opts, keyFile })).rejects.toThrow(UsageError);
    expect(fake.seen).toEqual([]);
    expect(await readFile(keyFile, "utf8")).toBe("x");
    await expect(registerKey({ email: ADA, code }, opts)).rejects.toThrow(/keyFile is required/);
    expect(fake.seen).toEqual([]);
  });
});
