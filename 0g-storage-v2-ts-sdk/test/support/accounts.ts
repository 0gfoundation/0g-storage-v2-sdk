import { createHash, randomBytes, randomUUID } from "node:crypto";
import * as http from "node:http";
import type { AddressInfo } from "node:net";
import { getAddress, isAddress, verifyMessage } from "ethers";
import { registrationMessage } from "../../src/signin.js";
import type { Answer, Seen } from "./servers.js";

// Row is an account as GET /v1/accounts answers it to a member.
export interface Row { id: string; kind: string; name: string; status: string; role: string; principal_id: string }
// Step is what the next call of a route meets instead of the service: a
// scripted answer, or "cut" (the call is served, then its socket destroyed).
type Step = Answer | "cut";
interface Actor { user?: string; account?: string; principal?: string; scopes?: string[] }

const hex = (n: number) => randomBytes(n).toString("hex");
const err = (status: number, code: string): Answer => ({ status, body: { error: { code, message: code.replaceAll("_", " ") } } });
// route is a request's route, an account id written {id}.
const route = (method: string, url: string) => `${method} ${url.replace(/^\/v1\/accounts\/[^/]+\/keys$/, "/v1/accounts/{id}/keys")}`;

// FakeAccounts is a scripted account service on 127.0.0.1, serving the
// sign-in, accounts and keys routes of the service at 49551b2f with the
// checks a registration meets (storage-accounts-10-clients, Global
// Constraints), and Idempotency-Key replays.
export class FakeAccounts {
  readonly seen: Seen[] = [];
  readonly signInMessages: string[] = [];
  lastWalletAddress = "";
  url = "";
  private server!: http.Server;
  private readonly users = new Map<string, Row[]>(); // an email or an EIP-55 address → its accounts
  private readonly codes = new Map<string, string>();
  private readonly tokens = new Map<string, Actor>();
  private readonly nonces = new Map<string, string>(); // a nonce → who it was issued to
  private readonly keys = new Set<string>();
  private readonly replays = new Map<string, { body: string; answer?: Answer }>();
  private readonly steps = new Map<string, Step[]>();

  private constructor(private readonly domain: string) {}

  static async start(opts: { domain: string }): Promise<FakeAccounts> {
    const f = new FakeAccounts(opts.domain);
    f.server = http.createServer((req, res) => void f.handle(req, res));
    await new Promise<void>((resolve) => f.server.listen(0, "127.0.0.1", resolve));
    f.url = `http://127.0.0.1:${(f.server.address() as AddressInfo).port}`;
    return f;
  }

  close(): Promise<void> {
    return new Promise((resolve) => { this.server.closeAllConnections(); this.server.close(() => resolve()); });
  }

  // codeFor is the code last mailed to email.
  codeFor(email: string): string { return this.codes.get(email) ?? ""; }
  // personal is user's personal account, the user made when new.
  personal(user: string): string { return this.userAccount(user).id; }
  // userAccount is user's row of account (default its personal one).
  userAccount(user: string, account?: string): Row {
    const row = this.rows(user).find((r) => (account ? r.id === account : r.kind === "personal"));
    if (!row) throw new Error(`${user} is not in ${account}`);
    return row;
  }
  // join puts user in account (a new org when omitted) as role, answering the account.
  join(user: string, role: string, account = randomUUID()): string {
    this.rows(user).push({ id: account, kind: "org", name: `org ${account.slice(0, 8)}`, status: "active", role, principal_id: randomUUID() });
    return account;
  }
  // mgmtKey is a management key of user's in account (default personal), holding scopes.
  mgmtKey(user: string, account?: string, scopes = ["keys:create"]): { token: string; account: string; principal: string } {
    const row = this.userAccount(user, account);
    const token = "mk-" + randomBytes(32).toString("base64url");
    this.tokens.set(token, { account: row.id, principal: row.principal_id, scopes });
    return { token, account: row.id, principal: row.principal_id };
  }
  // fail answers route's next times calls with status and the error code reason.
  fail(r: string, status: number, reason: string, times = 1): void { for (let i = 0; i < times; i++) this.answerNext(r, err(status, reason)); }
  // cut serves route's next times calls, then destroys their sockets: the answer is lost.
  cut(r: string, times = 1): void { for (let i = 0; i < times; i++) this.queue(r).push("cut"); }
  answerNext(r: string, a: Answer): void { this.queue(r).push(a); }
  calls(r: string): number { return this.seen.filter((s) => route(s.method, s.url) === r).length; }

  private queue(r: string): Step[] { return this.steps.get(r) ?? this.steps.set(r, []).get(r)!; }
  private rows(user: string): Row[] {
    if (!this.users.has(user)) {
      this.users.set(user, [{ id: randomUUID(), kind: "personal", name: "Personal", status: "active", role: "owner", principal_id: randomUUID() }]);
    }
    return this.users.get(user)!;
  }

  private async handle(req: http.IncomingMessage, res: http.ServerResponse): Promise<void> {
    const chunks: Buffer[] = [];
    for await (const c of req) chunks.push(c as Buffer);
    const s: Seen = { method: req.method!, url: req.url!, headers: req.headers, body: Buffer.concat(chunks) };
    this.seen.push(s);
    const step = this.queue(route(s.method, s.url)).shift();
    const a = step && step !== "cut" ? step : this.serve(s);
    if (step === "cut") return void req.socket.destroy();
    res.writeHead(a.status, { "content-type": "application/json", ...a.headers });
    res.end(a.body === undefined ? "" : JSON.stringify(a.body));
  }

  private serve(s: Seen): Answer {
    let body: Record<string, unknown>;
    try { body = s.body.length ? JSON.parse(s.body.toString()) : {}; } catch { return err(400, "bad_request"); }
    const r = route(s.method, s.url);
    if (r === "POST /v1/auth/email/start") return this.codes.set(String(body.address), String(100000 + Math.floor(Math.random() * 900000))), { status: 202 };
    if (r === "POST /v1/auth/email/verify") {
      if (!body.code || this.codes.get(String(body.address)) !== body.code) return err(401, "bad_code");
      this.codes.delete(String(body.address));
      return this.session(String(body.address));
    }
    if (r === "POST /v1/auth/wallet/nonce") return this.nonce("wallet");
    if (r === "POST /v1/auth/wallet/verify") return this.walletSignIn(String(body.message), String(body.signature));
    const token = /^Bearer (.+)$/.exec(s.headers.authorization ?? "")?.[1];
    const actor = token && this.tokens.get(token);
    if (!token) return err(401, "unauthenticated");
    if (!actor) return err(401, "invalid_credential");
    if (r === "GET /v1/accounts") return actor.user ? { status: 200, body: { accounts: this.rows(actor.user) } } : err(403, "session_required");
    if (r === "POST /v1/keys/nonce") return actor.user || actor.scopes?.includes("keys:create") ? this.nonce(token) : err(403, "missing_scope");
    if (r === "POST /v1/accounts/{id}/keys") return this.idempotent(s, token, () => this.create(s.url.split("/")[3]!, body, token, actor));
    return err(404, "not_found");
  }

  private session(user: string): Answer {
    const session = hex(24);
    this.tokens.set(session, { user });
    return { status: 200, body: { session, expires_at: 0, user_id: user, created: false, email_bound: user.includes("@") } };
  }

  private nonce(owner: string): Answer {
    const nonce = hex(16);
    this.nonces.set(nonce, owner);
    return { status: 200, body: { nonce } };
  }

  private walletSignIn(message: string, signature: string): Answer {
    this.signInMessages.push(message);
    const lines = message.split("\n");
    const nonce = /^Nonce: ([0-9a-f]{32})$/m.exec(message)?.[1];
    if (lines[0] !== `${this.domain} wants you to sign in with your Ethereum account:` || !isAddress(lines[1]) || !nonce) return err(400, "malformed_message");
    let signer = "";
    try { signer = verifyMessage(message, signature); } catch { /* refused below */ }
    if (this.nonces.get(nonce) !== "wallet" || signer !== getAddress(lines[1]!)) return err(401, "signin_refused");
    this.nonces.delete(nonce);
    this.lastWalletAddress = signer;
    return this.session(signer);
  }

  // idempotent answers a creation under its Idempotency-Key: the first
  // answer again for the same body, a conflict for another, none kept for a 5xx.
  private idempotent(s: Seen, token: string, serve: () => Answer): Answer {
    const idem = s.headers["idempotency-key"];
    if (typeof idem !== "string") return serve();
    const key = createHash("sha256").update(`${token}\n${idem}`).digest("hex");
    const prior = this.replays.get(key);
    if (prior && prior.body !== s.body.toString()) return err(409, "idempotency_conflict");
    if (prior?.answer) return { ...prior.answer, headers: { "idempotent-replayed": "true" } };
    const answer = serve();
    if (answer.status < 500) this.replays.set(key, { body: s.body.toString(), answer });
    return answer;
  }

  private create(account: string, b: Record<string, unknown>, token: string, actor: Actor): Answer {
    if (b.type !== "signed" || b.purpose !== "product") return err(400, "bad_purpose");
    if (JSON.stringify(b.products) !== '["storage"]') return err(400, "unknown_product");
    if (b.expires_at !== 0) return err(400, "bad_expiry");
    if (typeof b.name !== "string" || !b.name) return err(400, "bad_name");
    if (typeof b.address !== "string" || !isAddress(b.address)) return err(400, "bad_address");
    const principal = String(b.principal_id), nonce = String(b.nonce);
    let signer = "";
    try { signer = verifyMessage(registrationMessage(account, principal, nonce), String(b.signature)); } catch { /* refused below */ }
    if (signer !== getAddress(b.address)) return err(400, "bad_proof");
    if (this.nonces.get(nonce) !== token) return err(400, "bad_nonce");
    const row = actor.user ? this.rows(actor.user).find((r) => r.id === account) : undefined;
    if (actor.user ? !row : actor.account !== account) return err(404, "not_found");
    const principals = [...this.users.values()].flat().filter((r) => r.id === account).map((r) => r.principal_id);
    if (!principals.includes(principal)) return err(404, "no_such_principal");
    if (principal !== (row?.principal_id ?? actor.principal) || row?.role === "billing") return err(403, "forbidden");
    if (this.keys.has(signer)) return err(409, "key_taken");
    this.nonces.delete(nonce);
    this.keys.add(signer);
    return {
      status: 201,
      body: {
        id: randomUUID(), type: "signed", address: signer.toLowerCase(), account_id: account, principal_id: principal, kind: "member",
        purpose: "product", name: b.name, products: ["storage"], scopes: [], created_at: Math.floor(Date.now() / 1000), expires_at: 0, last_used_at: 0,
      },
    };
  }
}
