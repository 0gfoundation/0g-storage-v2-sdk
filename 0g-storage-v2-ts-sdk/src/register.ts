import { randomBytes } from "node:crypto";
import { open, readFile, rm } from "node:fs/promises";
import { secp256k1 } from "@noble/curves/secp256k1.js";
import { Wallet } from "ethers";
import { fetch } from "undici";
import { addressOf, parseUserKey } from "./auth/binding.js";
import { TESTNET } from "./client.js";
import { StorageError, UsageError } from "./errors.js";
import { sleep } from "./retry.js";
import { registrationMessage, signInMessage } from "./signin.js";

// SignIn is how registerKey gets its credential: an emailed code (code is
// asked, with the address, once the service has mailed it), a wallet (hex,
// or the path of a file holding it), or a console management key, "mk-…".
export type SignIn =
  | { email: string; code: (address: string) => Promise<string> }
  | { walletKey: string }
  | { mgmtKey: string };

export interface RegisterOptions {
  accountService?: string; // default TESTNET.accountService
  console?: string; // default TESTNET.console: a wallet sign-in names its host as the domain, the URL as the URI
  chainId?: number; // default TESTNET.chainId
  account?: string; // default the personal account; required with mgmtKey
  principal?: string; // default the signed-in user's own; required with mgmtKey
  name?: string; // default "0g-storage-v2-ts-sdk"
  keyFile?: string; // where the new key is saved first: 0600, never over an existing file; required but with walletAsKey
  // walletAsKey registers the sign-in wallet itself (walletKey only, no
  // keyFile), and warns: anyone holding the wallet can then use and spend the
  // account, and removing the wallet from the user revokes the key.
  walletAsKey?: boolean;
  attempts?: number; // default 3
  backoffMs?: number; // default 500
  timeoutMs?: number; // default 30000, a call
  signal?: AbortSignal;
  now?: () => Date;
}

// RegisteredKey is the key registered: key "0x" + 64 lowercase hex, address EIP-55.
export interface RegisteredKey { key: string; address: string; keyId: string; accountId: string; principalId: string }

// AccountServiceError is a call to the account service that failed: status
// 0 when no answer came, reason the service's error code ("" for none), and
// outcomeUnknown when the key may be registered all the same: the keyFile,
// if given, is then kept. It never carries a key, a token or a session.
export class AccountServiceError extends StorageError {
  readonly status: number;
  readonly reason: string;
  readonly outcomeUnknown: boolean;
  constructor(message: string, status: number, reason: string, outcomeUnknown = false, cause?: unknown) {
    super(outcomeUnknown ? `the key may or may not be registered: ${message}` : message, { cause });
    this.status = status;
    this.reason = reason;
    this.outcomeUnknown = outcomeUnknown;
  }
}

// WALLET_AS_KEY_WARNING is emitted once walletAsKey registered the wallet itself.
const WALLET_AS_KEY_WARNING = "the wallet you sign in with is now also a storage key of the account: " +
  "anyone holding it can use and spend the account, and removing the wallet from your user revokes the key";

const MGMT_KEY = /^mk-[A-Za-z0-9_-]{43}$/;
const NONCE = /^[0-9a-f]{32}$/;
const MAX_ANSWER_BYTES = 64 << 10;

// registerKey registers a storage key with the 0G account service
// (storage-accounts-design.md §15): a new key, saved at keyFile before it is
// registered, or with walletAsKey the sign-in wallet itself, which it warns
// of through process.emitWarning once registered. It signs in as
// signIn says, picks the account and principal, asks for a nonce, has the key
// sign the registration message over it and registers the key's address.
// After a definite refusal keyFile is removed; when the outcome is unknown
// (AccountServiceError.outcomeUnknown) it is kept.
export async function registerKey(signIn: SignIn, opts: RegisterOptions = {}): Promise<RegisteredKey> {
  const cfg = check(signIn, opts);
  const key = "walletKey" in signIn ? await readWalletKey(signIn.walletKey) : undefined;
  const secret = opts.walletAsKey ? key! : secp256k1.utils.randomSecretKey();
  if (opts.keyFile !== undefined) await writeKeyFile(opts.keyFile, secret);
  try {
    const got = await new Service(cfg).register(signIn, key, secret);
    if (opts.walletAsKey) process.emitWarning(WALLET_AS_KEY_WARNING);
    return got;
  } catch (e) {
    if (opts.keyFile !== undefined && !(e instanceof AccountServiceError && e.outcomeUnknown)) await rm(opts.keyFile, { force: true });
    throw e;
  }
}

type Config = Required<Omit<RegisterOptions, "account" | "principal" | "keyFile" | "walletAsKey" | "signal">> &
  { account: string | undefined; principal: string | undefined; signal: AbortSignal | undefined };

// check refuses what registerKey cannot act on before anything is written or
// sent, never echoing a value: a key or a token may be among them.
function check(signIn: SignIn, opts: RegisterOptions): Config {
  const forms = ["email", "walletKey", "mgmtKey"].filter((f) => f in signIn).length;
  if (forms !== 1) throw new UsageError("sign in by exactly one of email, walletKey or mgmtKey");
  if ("mgmtKey" in signIn) {
    if (!MGMT_KEY.test(signIn.mgmtKey)) throw new UsageError("mgmtKey is not mk- and 43 base64url characters, as the console shows it");
    if (!opts.account || !opts.principal) {
      throw new UsageError("a management key names no account or principal: pass account and principal, as the console shows them beside the key");
    }
  }
  if ("email" in signIn && (!signIn.email || typeof signIn.code !== "function")) throw new UsageError("an email sign-in needs the address and a code function");
  if (opts.walletAsKey && !("walletKey" in signIn)) throw new UsageError("walletAsKey registers the wallet you sign in with: pass walletKey");
  if (opts.walletAsKey && opts.keyFile !== undefined) throw new UsageError("walletAsKey registers the wallet itself and saves no key: drop keyFile");
  if (!opts.walletAsKey && !opts.keyFile) throw new UsageError("keyFile is required: the new storage key is saved there before it is registered");
  const cfg: Config = {
    accountService: (opts.accountService ?? TESTNET.accountService).replace(/\/$/, ""),
    console: opts.console ?? TESTNET.console,
    chainId: opts.chainId ?? TESTNET.chainId,
    name: opts.name ?? "0g-storage-v2-ts-sdk",
    attempts: opts.attempts ?? 3,
    backoffMs: opts.backoffMs ?? 500,
    timeoutMs: opts.timeoutMs ?? 30_000,
    now: opts.now ?? (() => new Date()),
    account: opts.account,
    principal: opts.principal,
    signal: opts.signal,
  };
  checkService(cfg.accountService);
  if ("walletKey" in signIn) {
    let host = "";
    try { host = new URL(cfg.console).host; } catch { /* refused below */ }
    if (!host) throw new UsageError(`console ${JSON.stringify(cfg.console)} is not scheme://host[:port]`);
    if (!(Number.isSafeInteger(cfg.chainId) && cfg.chainId > 0)) throw new UsageError(`chainId must be a positive whole number, got ${cfg.chainId}`);
  }
  if (!(Number.isSafeInteger(cfg.attempts) && cfg.attempts > 0)) throw new UsageError(`attempts must be a positive whole number, got ${cfg.attempts}`);
  return cfg;
}

// checkService refuses an account service URL that is not https://host[:port],
// or http:// on a loopback host, with no path, query or fragment.
function checkService(s: string): void {
  let u: URL;
  try { u = new URL(s); } catch { throw new UsageError(`accountService ${JSON.stringify(s)} is not scheme://host[:port]`); }
  const loopback = u.hostname === "localhost" || u.hostname === "[::1]" || /^127\.\d+\.\d+\.\d+$/.test(u.hostname);
  if (u.protocol !== "https:" && !(u.protocol === "http:" && loopback)) throw new UsageError("accountService must be https://, or http:// for a loopback host");
  if (u.username || u.password || u.pathname !== "/" || u.search || u.hash) throw new UsageError("accountService takes no path, query or fragment");
}

// readWalletKey reads a wallet key: hex itself, or the path of a file holding it.
async function readWalletKey(walletKey: string): Promise<Uint8Array> {
  if (/^(0x)?[0-9a-fA-F]{64}$/.test(walletKey.trim())) return parseKey(walletKey);
  let text: string;
  try {
    text = await readFile(walletKey, "utf8");
  } catch {
    throw new UsageError("walletKey is neither a hex private key nor a readable file holding one");
  }
  return parseKey(text);
}

const parseKey = (hex: string): Uint8Array => {
  try { return parseUserKey(hex); } catch { throw new UsageError("walletKey holds no hex secp256k1 private key"); }
};

// writeKeyFile saves key at path for its owner alone: created, never over an
// existing file, mode 0600, "0x", 64 lowercase hex and "\n", synced. A file it
// created but could not fill is removed.
async function writeKeyFile(path: string, key: Uint8Array): Promise<void> {
  let f;
  try {
    f = await open(path, "wx", 0o600);
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code === "EEXIST") throw new UsageError(`keyFile ${path} exists: registerKey saves a new key and never overwrites one`);
    throw new StorageError(`save the key at ${path}: ${(e as Error).message}`, { cause: e });
  }
  try {
    await f.writeFile(hexKey(key) + "\n");
    await f.sync();
    await f.close();
  } catch (e) {
    await f.close().catch(() => undefined);
    await rm(path, { force: true });
    throw new StorageError(`save the key at ${path}: ${(e as Error).message}`, { cause: e });
  }
}

const hexKey = (key: Uint8Array) => "0x" + Buffer.from(key).toString("hex");

// Answered is an answer of the account service, its body read whole.
interface Answered { status: number; text: string }

// Tried is what a call's attempts came to: the last answer, or failed (the
// last failure to get one), and unsure, whether any attempt got no answer, a
// 5xx or 409 idempotency_in_progress: one that may have been done.
interface Tried { answer: Answered | undefined; failed: unknown; unsure: boolean }

// Service is the account service, called with a bearer token once there is one.
class Service {
  private token = "";
  constructor(private readonly cfg: Config) {}

  async register(signIn: SignIn, wallet: Uint8Array | undefined, secret: Uint8Array): Promise<RegisteredKey> {
    let account: string, principal: string;
    if ("mgmtKey" in signIn) {
      this.token = signIn.mgmtKey;
      [account, principal] = [this.cfg.account!, this.cfg.principal!];
    } else {
      const session = await this.signIn(signIn, wallet);
      if (typeof session.session !== "string" || !session.session) throw malformed(200, "the sign-in answers no session");
      this.token = session.session;
      [account, principal] = await this.pick();
    }
    const n = await this.call<{ nonce?: unknown }>("POST", "/v1/keys/nonce", undefined, this.cfg.attempts);
    if (typeof n.nonce !== "string" || !NONCE.test(n.nonce)) throw malformed(200, "the nonce is not 32 lowercase hex");
    const key = new Wallet(hexKey(secret));
    const body = JSON.stringify({
      type: "signed", principal_id: principal, purpose: "product", name: this.cfg.name, products: ["storage"], expires_at: 0,
      address: key.address, nonce: n.nonce, signature: key.signMessageSync(registrationMessage(account, principal, n.nonce)),
    });
    const path = `/v1/accounts/${encodeURIComponent(account)}/keys`;
    const tried = await this.attempt("POST", path, body, randomBytes(16).toString("hex"), this.cfg.attempts);
    const k = decode<{ id?: unknown; address?: unknown; account_id?: unknown; principal_id?: unknown; products?: unknown }>("POST", path, tried, true);
    const wrong = typeof k.id !== "string" || !k.id ? "the key has no id"
      : String(k.address).toLowerCase() !== key.address.toLowerCase() ? "it names another address"
        : k.account_id !== account ? "it names another account"
          : k.principal_id !== principal ? "it names another principal"
            : JSON.stringify(k.products) !== '["storage"]' ? "the key is not a storage key" : "";
    if (wrong) throw malformed(tried.answer!.status, `the registration's answer: ${wrong}`, true);
    return { key: hexKey(secret), address: key.address, keyId: k.id as string, accountId: account, principalId: principal };
  }

  // signIn signs in by an emailed code or by a wallet, each call tried once:
  // a retry would mail another code or spend another nonce.
  private async signIn(signIn: SignIn, wallet: Uint8Array | undefined): Promise<{ session?: unknown }> {
    if ("email" in signIn) {
      await this.call("POST", "/v1/auth/email/start", JSON.stringify({ address: signIn.email }), 1, false);
      let code: string;
      try {
        code = await signIn.code(signIn.email);
      } catch (e) {
        throw new StorageError(`the mailed code: ${(e as Error).message}`, { cause: e });
      }
      return this.call("POST", "/v1/auth/email/verify", JSON.stringify({ address: signIn.email, code }), 1);
    }
    const n = await this.call<{ nonce?: unknown }>("POST", "/v1/auth/wallet/nonce", undefined, 1);
    if (typeof n.nonce !== "string" || !NONCE.test(n.nonce)) throw malformed(200, "the sign-in nonce is not 32 lowercase hex");
    const message = signInMessage(new URL(this.cfg.console).host, addressOf(wallet!), this.cfg.console, this.cfg.chainId, n.nonce, this.cfg.now());
    const signature = new Wallet(hexKey(wallet!)).signMessageSync(message);
    return this.call("POST", "/v1/auth/wallet/verify", JSON.stringify({ message, signature }), 1);
  }

  // pick is the account and principal the signed-in user registers in:
  // account when set, else the personal one; principal when set, else the
  // user's own there. One the user is not in, or manages billing of, is a
  // UsageError naming the user's accounts.
  private async pick(): Promise<[string, string]> {
    const list = await this.call<{ accounts?: unknown }>("GET", "/v1/accounts", undefined, this.cfg.attempts);
    if (!Array.isArray(list.accounts)) throw malformed(200, "GET /v1/accounts answers no accounts");
    const rows = list.accounts as { id?: string; kind?: string; role?: string; principal_id?: string }[];
    const yours = rows.length ? rows.map((a) => `${a.id} (${a.kind}, ${a.role})`).join(", ") : "none";
    const a = rows.find((r) => (this.cfg.account ? r.id === this.cfg.account : r.kind === "personal"));
    if (!a) throw new UsageError(`${this.cfg.account ? `you are in no account ${this.cfg.account}` : "you have no personal account"}; yours: ${yours}`);
    if (a.role === "billing") throw new UsageError(`a billing manager holds no storage keys: pass another account; yours: ${yours}`);
    if (this.cfg.principal) return [a.id!, this.cfg.principal];
    if (!a.principal_id) throw malformed(200, "the account names no principal of yours");
    return [a.id!, a.principal_id];
  }

  // call sends method path, tried up to attempts times, and answers a 2xx
  // answer's JSON, unread when read is false; anything else is an
  // AccountServiceError.
  private async call<T>(method: string, path: string, body: string | undefined, attempts: number, read = true): Promise<T> {
    return decode<T>(method, path, await this.attempt(method, path, body, "", attempts), false, read);
  }

  // attempt sends a request up to attempts times, backoffMs apart, while it
  // gets no answer, 429, a 5xx or 409 idempotency_in_progress.
  private async attempt(method: string, path: string, body: string | undefined, idem: string, attempts: number): Promise<Tried> {
    const tried: Tried = { answer: undefined, failed: undefined, unsure: false };
    for (let i = 0; i < attempts; i++) {
      if (i > 0) {
        try {
          await sleep(this.cfg.backoffMs, this.cfg.signal);
        } catch {
          break;
        }
      }
      try {
        tried.answer = await this.send(method, path, body, idem);
        tried.failed = undefined;
      } catch (e) {
        tried.answer = undefined;
        tried.failed = e;
      }
      const a = tried.answer;
      if (a && a.status !== 429 && a.status < 500 && !(a.status === 409 && errorOf(a.text).code === "idempotency_in_progress")) break;
      tried.unsure ||= a?.status !== 429;
    }
    return tried;
  }

  // send sends one request and reads its answer whole: one cut short is none.
  private async send(method: string, path: string, body: string | undefined, idem: string): Promise<Answered> {
    const headers: Record<string, string> = {};
    if (this.token) headers.authorization = `Bearer ${this.token}`;
    if (body !== undefined) headers["content-type"] = "application/json";
    if (idem) headers["idempotency-key"] = idem;
    const timeout = AbortSignal.timeout(this.cfg.timeoutMs);
    const signal = this.cfg.signal ? AbortSignal.any([this.cfg.signal, timeout]) : timeout;
    const res = await fetch(this.cfg.accountService + path, { method, headers, body: body ?? null, signal });
    const raw = Buffer.from(await res.arrayBuffer());
    return { status: res.status, text: raw.subarray(0, MAX_ANSWER_BYTES + 1).toString() };
  }
}

// errorOf is an error answer's code and message, {"error":{"code","message"}}.
function errorOf(text: string): { code: string; message: string } {
  try {
    const e = (JSON.parse(text) as { error?: { code?: unknown; message?: unknown } }).error;
    if (e && typeof e.code === "string" && e.code) return { code: e.code, message: typeof e.message === "string" ? e.message : "" };
  } catch { /* not the service's error form */ }
  return { code: "", message: text.slice(0, 256) };
}

// unknown says whether a creation that came to tried may have registered the
// key without the caller knowing: an attempt may have been done (unsure) and
// the last answer does not say it was not, being none, one attempts go on
// after (429, a 5xx, 409 idempotency_in_progress), or 409 key_taken or 400
// bad_nonce, which an earlier attempt's own registration would cause.
function unknown(tried: Tried): boolean {
  const a = tried.answer;
  if (!tried.unsure) return false;
  if (!a || a.status === 429 || a.status >= 500) return true;
  return ["idempotency_in_progress", "key_taken", "bad_nonce"].includes(errorOf(a.text).code);
}

// decode is a 2xx answer's JSON object ({} when read is false). No answer, a
// refusal or a malformed answer is an AccountServiceError; for a creation its
// outcome is unknown as unknown says, and after a malformed 2xx answer, which
// says it was done.
function decode<T>(method: string, path: string, tried: Tried, creation: boolean, read = true): T {
  const a = tried.answer;
  const route = `${method} ${path.replace(/^\/v1\/accounts\/[^/]+/, "/v1/accounts/{id}")}`;
  if (!a) {
    const f = tried.failed;
    const why = f instanceof Error ? (f.cause instanceof Error ? f.cause.message : f.message) : "aborted";
    throw new AccountServiceError(`account service: ${route}: no answer (${why})`, 0, "", creation && unknown(tried), f);
  }
  if (Math.floor(a.status / 100) !== 2) {
    const e = errorOf(a.text);
    const msg = `account service: ${a.status}${e.code ? ` ${e.code}` : ""}${e.message ? `: ${e.message}` : ""}`;
    throw new AccountServiceError(msg, a.status, e.code, creation && unknown(tried));
  }
  if (!read) return {} as T;
  let v: unknown;
  try {
    v = a.text.length > MAX_ANSWER_BYTES ? undefined : JSON.parse(a.text);
  } catch { /* malformed below */ }
  if (v === null || typeof v !== "object") throw malformed(a.status, `${route} is not answered with its JSON`, creation);
  return v as T;
}

const malformed = (status: number, why: string, outcomeUnknown = false) =>
  new AccountServiceError(`the account service's answer is malformed: ${why}`, status, "", outcomeUnknown);
