import type { StorageClient } from "../client.js";
import { NoSuchFileError, StorageError, UsageError } from "../errors.js";
import { toHex } from "../datahash.js";
import { KV_TUNING } from "../tuning.js";
import { argsHash, KV_TESTNET_DOMAIN, signOwner, signRead, type KvDomain, type KvSigner } from "./auth.js";
import { KINDS, REASONS, type KvKind, type KvReason } from "./errors.js";
import { accountBytes, accountText, bytesOf, KV_LABEL, streamId, type Bytes } from "./keys.js";
import { KV_DELETABLE_PAGE, KV_MAX_RECORD, KV_RIGHTS } from "./limits.js";
import { dialNode, type NodeConn } from "./node.js";
import type { KvOp, KvWrite } from "./record.js";
import { KvIterator, type KvScanOptions } from "./scan.js";
import { blind, newTxn, type KvTxn } from "./txn.js";
import { commit, type CommitOptions, type KvResult, type Writer } from "./write.js";

// KvStorage is what a client needs of a storage client: a direct write's
// upload, and cleanup's delete. A StorageClient fits.
export type KvStorage = Pick<StorageClient, "upload" | "delete">;

// KvConnectOptions are how a KvClient reaches its node and signs: node is
// host:port; signer signs every read, owner call and Upload statement in
// domain (KV_TESTNET_DOMAIN unless told); storage, when given, makes writes
// direct uploads and cleanup's deletes. maxResends and outcomePollMs are
// KV_TUNING's when 0 or absent. The node's certificate is verified against
// ca (PEM text or the path of a PEM file), or Node's roots when absent;
// insecureTransport is plaintext, to a loopback host alone.
export interface KvConnectOptions {
  node: string;
  signer: KvSigner;
  domain?: KvDomain;
  storage?: KvStorage;
  maxResends?: number;
  outcomePollMs?: number;
  ca?: string;
  insecureTransport?: boolean;
}

// KvStream is one stream of an owner: the owner's UUID text (lowercase),
// the stream's name and its id (K1).
export interface KvStream {
  owner: string;
  name: Uint8Array;
  id: Uint8Array;
}

// KvCallOptions end a call when signal aborts: the RPC in flight is
// cancelled.
export interface KvCallOptions {
  signal?: AbortSignal;
}

// KvReadOptions pick the position a read is answered at: at, or the
// stream's applied position when 0 or absent.
export interface KvReadOptions extends KvCallOptions {
  at?: bigint;
}

// KvValue is a key's value at a position: version is the position of the
// record that wrote it, applied the position the node answered at; value is
// undefined when the key is not found.
export interface KvValue {
  found: boolean;
  version: bigint;
  applied: bigint;
  value: Uint8Array | undefined;
}

// KvOutcome is the node's answer for one record at applied: a denied or
// invalid one names its reason, and a conflicting, denied or invalid one
// the index of the entry that decided it.
export interface KvOutcome {
  kind: KvKind;
  reason?: KvReason;
  entryIndex?: number;
  applied: bigint;
}

// KvRight is one account's (UUID text) rights on a stream: KV_RIGHTS bits.
export interface KvRight {
  account: string;
  rights: number;
}

// KvStreamInfo is a stream as the node shows it to the caller at applied:
// exists false when it is missing or hidden from the caller; createdAt is
// the position of its CREATE.
export interface KvStreamInfo {
  exists: boolean;
  createdAt: bigint;
  public: boolean;
  rights: KvRight[];
  applied: bigint;
  halted: boolean;
}

// KvStatus is the node's replay of one owner, shown to the owner alone:
// waitingOn is the first position of the unfinished row replay waits on,
// undefined when none; halted the streams halted (K4) and the record each
// halted at; ownerHalt why the owner is halted, "" when not; wait why the
// node waits on the owner (K8): "" (it does not), "not_a_log_reader" (the
// owner has not made the node's account its log reader of "zg-kv") or
// "owner_cannot_pay" (the owner cannot pay for the node's hot downloads).
export interface KvStatus {
  applied: bigint;
  completeThrough: bigint;
  waitingOn: bigint | undefined;
  halted: { stream: Uint8Array; position: bigint }[];
  ownerHalt: string;
  wait: string;
}

// KvDeletable is a record the node lists as deletable (K10): its file is id
// position + 1.
export interface KvDeletable {
  position: bigint;
  dataHash: Uint8Array;
}

const ALL_RIGHTS = KV_RIGHTS.read | KV_RIGHTS.write | KV_RIGHTS.admin;

// Auth is a node call's signature and the unix second it was made at.
interface Auth {
  issuedAt: bigint;
  signature: Uint8Array;
}

// KvClient is a client of one KV node (K7, K8, K10). Make one with
// connect, and close it at the end.
export class KvClient {
  // What a write goes through.
  private readonly writer: Writer;
  // The node's own account id, lowercase UUID, as its params answered at
  // connect: the account an owner makes its log reader of "zg-kv"
  // (grantLogReader) for the node to replay it. "": the node had not looked
  // its key up yet; connect again later.
  readonly account: string;

  private constructor(
    private readonly node: NodeConn,
    private readonly signer: KvSigner,
    private readonly domain: KvDomain,
    storage: KvStorage | undefined,
    private readonly maxResends: number,
    private readonly outcomePollMs: number,
    // The layout's chunk size, which a write's data hash is taken at.
    chunkSize: bigint,
    account: string,
  ) {
    this.writer = { node, signer, domain, storage, chunkSize };
    this.account = account;
  }

  // connect checks o, dials the node and asks its params once, for the
  // chunk size every write through it uses and the node's account. A bad
  // option is a UsageError; a params error is thrown as the node's
  // ConnectError (a TLS failure or an unreachable node among them); a chunk
  // size of 0, a node that has not read the layout yet, is a StorageError.
  // signal ends the params ask.
  static async connect(o: KvConnectOptions, opts: { signal?: AbortSignal } = {}): Promise<KvClient> {
    if (typeof o.signer?.signTypedData !== "function") throw new UsageError("signer signs no typed data: give an ethers Signer or kvKeySigner's");
    const maxResends = orDefault("maxResends", o.maxResends, KV_TUNING.maxResends);
    const outcomePollMs = orDefault("outcomePollMs", o.outcomePollMs, KV_TUNING.outcomePollMs);
    const node = await dialNode(o.node, o);
    try {
      const { chunkSize, accountId } = await node.client.params({}, opts.signal ? { signal: opts.signal } : {});
      if (chunkSize === 0n) throw new StorageError(`node ${o.node} answers chunk size 0: it has not read the layout yet`);
      return new KvClient(node, o.signer, o.domain ?? KV_TESTNET_DOMAIN, o.storage, maxResends, outcomePollMs, chunkSize, accountId);
    } catch (e) {
      node.close();
      throw e;
    }
  }

  // stream is the owner's (UUID text) stream of that name; a malformed
  // owner is a UsageError. It asks the node nothing.
  stream(owner: string, name: Bytes): KvStream {
    const id = streamId(owner, name);
    return { owner: accountText(accountBytes(owner)), name: bytesOf(name), id };
  }

  // get reads key from s at o.at, signed as a ZgKvRead. The node streams the
  // value in parts; the first names the metadata and the size the parts
  // must add up to exactly, else a StorageError.
  async get(s: KvStream, key: Bytes, o: KvReadOptions = {}): Promise<KvValue> {
    const k = bytesOf(key);
    const at = o.at ?? 0n;
    const auth = await this.readAuth("Get", s.id, argsHash.get(k), at);
    let meta: { found: boolean; version: bigint; applied: bigint; size: bigint } | undefined;
    const data: Uint8Array[] = [];
    let n = 0n;
    for await (const p of this.node.client.get({ stream: s.id, key: k, at, auth }, callOf(o))) {
      // No value outgrows the record holding it.
      if (!meta && p.size > BigInt(KV_MAX_RECORD)) throw shortValue(`size ${p.size} exceeds a record`);
      meta ??= p;
      n += BigInt(p.data.length);
      if (n > meta.size) throw shortValue("more than its size");
      data.push(p.data);
    }
    if (!meta) throw new StorageError("kv: the node answered a get with no part");
    if (n !== meta.size) throw shortValue(`${n} of ${meta.size} bytes`);
    return { found: meta.found, version: meta.version, applied: meta.applied, value: meta.found ? join(data, Number(n)) : undefined };
  }

  // scan reads s's keys in o's range, each page signed as a ZgKvRead over
  // its own cursor (KvIterator). A malformed limit is a UsageError; nothing
  // is asked until the first entry is.
  scan(s: KvStream, o: KvScanOptions = {}): KvIterator {
    const call = callOf(o);
    return new KvIterator(
      o,
      async (p) => {
        const auth = await this.readAuth("Scan", s.id, argsHash.scan(p.from, p.to, p.prefix, p.limit, p.reverse, p.cursor), p.at);
        return this.node.client.scan({ stream: s.id, ...p, auth }, call);
      },
      (key, at) => this.get(s, key, { ...call, at }),
    );
  }

  // outcome asks the node once for the outcome of the record at position
  // naming s, signed as a ZgKvRead at 0. A halted owner is the node's
  // FailedPrecondition, an unserved one its Unavailable.
  async outcome(s: KvStream, position: bigint, o: KvCallOptions = {}): Promise<KvOutcome> {
    const owner = accountBytes(s.owner);
    const auth = await this.readAuth("Outcome", s.id, argsHash.outcome(owner, position), 0n);
    const r = await this.node.client.outcome({ owner, stream: s.id, position, auth }, callOf(o));
    const kind = KINDS[r.kind - 1];
    if (kind === undefined) throw new StorageError(`kv: the node answered outcome kind ${r.kind}`);
    const reason = r.reason === 0 ? undefined : REASONS[r.reason - 1];
    if (r.reason !== 0 && reason === undefined) throw new StorageError(`kv: the node answered an unknown reason ${r.reason}`);
    if ((kind === "denied" || kind === "invalid") && reason === undefined) throw new StorageError(`kv: the node answered a ${kind} outcome with no reason`);
    const decided = kind === "conflict" || kind === "denied" || kind === "invalid";
    return { kind, ...(reason && { reason }), ...(decided && { entryIndex: r.entryIndex }), applied: r.applied };
  }

  // info is s as the node shows it to the caller, signed as a ZgKvRead at 0.
  async info(s: KvStream, o: KvCallOptions = {}): Promise<KvStreamInfo> {
    const owner = accountBytes(s.owner);
    const auth = await this.readAuth("Stream", s.id, argsHash.stream(owner), 0n);
    const r = await this.node.client.stream({ owner, stream: s.id, auth }, callOf(o));
    const rights = r.rights.map((g) => {
      if (g.account.length !== 16 || g.bits > ALL_RIGHTS) throw new StorageError(`kv: the node answered a malformed right of ${g.account.length} bytes, bits ${g.bits}`);
      return { account: accountText(g.account), rights: g.bits };
    });
    return { exists: r.exists, createdAt: r.createdAt, public: r.public, rights, applied: r.applied, halted: r.halted };
  }

  // status is owner's (UUID text) replay at the node, signed as a
  // ZgKvOwner: the owner's keys alone may ask.
  async status(owner: string, o: KvCallOptions = {}): Promise<KvStatus> {
    const id = accountBytes(owner);
    const r = await this.node.client.status({ owner: id, auth: await this.ownerAuth("Status", id, argsHash.status()) }, callOf(o));
    const halted = r.halted.map((h) => {
      if (h.stream.length !== 32) throw new StorageError(`kv: the node answered a halted stream id of ${h.stream.length} bytes`);
      return { stream: h.stream, position: h.position };
    });
    return { applied: r.applied, completeThrough: r.completeThrough, waitingOn: r.waitingOn, halted, ownerHalt: r.ownerHalt, wait: r.wait };
  }

  // deletable is every record the node lists as deletable for owner (UUID
  // text), in position order (pages).
  async deletable(owner: string, o: KvCallOptions = {}): Promise<KvDeletable[]> {
    const all: KvDeletable[] = [];
    for await (const page of this.pages(accountBytes(owner), callOf(o))) all.push(...page);
    return all;
  }

  // cleanup deletes owner's (UUID text) records the node lists as deletable
  // (K10) and answers how many went. It deletes nothing else: not a DROP
  // record, not a record that halted its stream. Page by page, in position
  // order, each record's file is deleted through storage under KV_LABEL,
  // naming its id, position + 1, so no other file of that content goes; a
  // NoSuchFileError, the file already gone, counts as deleted. Then the
  // node forgets the page's deleted records, signed as a ZgKvOwner. Any
  // other error stops the run once the records deleted before it are
  // forgotten: the rest stay listed for the next run. The caller's abort
  // stops it too, its forget included; a record deleted and still listed
  // is found gone by the next run and forgotten. Without storage it is a
  // UsageError, before any call.
  async cleanup(owner: string, o: KvCallOptions = {}): Promise<number> {
    const storage = this.writer.storage;
    if (!storage) throw new UsageError("cleanup deletes through storage, which the client was not given");
    const id = accountBytes(owner);
    const call = callOf(o);
    let deleted = 0;
    for await (const page of this.pages(id, call)) {
      const went: bigint[] = [];
      try {
        for (const e of page) {
          call.signal?.throwIfAborted();
          try {
            await storage.delete(toHex(e.dataHash), { label: KV_LABEL, expectedFileId: e.position + 1n });
          } catch (err) {
            if (!(err instanceof NoSuchFileError)) throw err;
          }
          went.push(e.position);
        }
      } finally {
        if (went.length > 0) await this.forget(id, went, call);
        deleted += went.length;
      }
    }
    return deleted;
  }

  // forget tells the node owner's records at positions are deleted, signed
  // as a ZgKvOwner.
  private async forget(owner: Uint8Array, positions: bigint[], call: { signal?: AbortSignal }): Promise<void> {
    const auth = await this.ownerAuth("Forget", owner, argsHash.forget(positions));
    await this.node.client.forget({ owner, positions, auth }, call);
  }

  // pages are the node's deletable records of owner (16 bytes), asked
  // KV_DELETABLE_PAGE at a time from the last entry's position + 1, each
  // page signed as a ZgKvOwner and asked when the last one is done with.
  private async *pages(owner: Uint8Array, call: { signal?: AbortSignal }): AsyncGenerator<KvDeletable[]> {
    for (let from = 0n; ; ) {
      const auth = await this.ownerAuth("Deletable", owner, argsHash.deletable(from, KV_DELETABLE_PAGE));
      const r = await this.node.client.deletable({ owner, fromPosition: from, limit: KV_DELETABLE_PAGE, auth }, call);
      const page: KvDeletable[] = [];
      for (const e of r.entries) {
        if (e.dataHash.length !== 32 || e.position < from) throw new StorageError(`kv: the node listed a malformed deletable entry at ${e.position}`);
        page.push({ position: e.position, dataHash: e.dataHash });
        from = e.position + 1n;
      }
      if (r.more && page.length === 0) throw new StorageError("kv: the node answered an empty deletable page with more to come");
      yield page;
      if (!r.more) return;
    }
  }

  // put writes value at key in s: a blind record (K5), through the node
  // or, with storage, as the caller's own upload (K7).
  async put(s: KvStream, key: Bytes, value: Bytes, o: KvCallOptions = {}): Promise<KvResult> {
    const k = bytesOf(key).slice();
    const v = bytesOf(value).slice();
    return this.commitBlind(s, [{ kind: "put", key: k, value: v }], [], o);
  }

  // run commits fn's transaction on s as one record (K5, K8). fn reads and
  // writes through tx; the first read fixes the snapshot. On a conflict fn
  // runs again on a new transaction, from new reads, within maxResends. A
  // run whose fn throws sends nothing and rethrows; one whose transaction
  // writes nothing, the first time or on a re-run, sends nothing and
  // answers undefined.
  async run(s: KvStream, fn: (tx: KvTxn) => Promise<void>, o: KvCallOptions = {}): Promise<KvResult | undefined> {
    return commit(this, this.writer, s, async () => {
      const tx = newTxn(this, s, o.signal);
      await fn(tx);
      return tx.record();
    }, this.policy(o));
  }

  // drop drops s: its DROP record, blind (K5). A DROP reading none is
  // committed unless the node's Stream shows its upload released, the
  // stream still there, created below it; then it is re-sent. A committed
  // DROP is never sent again.
  async drop(s: KvStream, o: KvCallOptions = {}): Promise<KvResult> {
    return commit(this, this.writer, s, () => blind(s, [], [{ op: "drop" }]), { ...this.policy(o), drop: true });
  }

  // create creates s: its CREATE record, naming s's name, blind (K5).
  async create(s: KvStream, o: KvCallOptions = {}): Promise<KvResult> {
    return this.commitBlind(s, [], [{ op: "create", name: s.name.slice() }], o);
  }

  // grant ors rights (KV_RIGHTS bits) into account's (UUID text) grant on s.
  async grant(s: KvStream, account: string, rights: number, o: KvCallOptions = {}): Promise<KvResult> {
    return this.commitBlind(s, [], [{ op: "grant", account, rights }], o);
  }

  // revoke clears rights (KV_RIGHTS bits) from account's grant on s.
  async revoke(s: KvStream, account: string, rights: number, o: KvCallOptions = {}): Promise<KvResult> {
    return this.commitBlind(s, [], [{ op: "revoke", account, rights }], o);
  }

  // setPublic makes s readable by anyone, or by its grantees alone.
  async setPublic(s: KvStream, isPublic: boolean, o: KvCallOptions = {}): Promise<KvResult> {
    return this.commitBlind(s, [], [{ op: "setPublic", public: isPublic }], o);
  }

  // delete deletes key in s: a blind record (K5), like put.
  async delete(s: KvStream, key: Bytes, o: KvCallOptions = {}): Promise<KvResult> {
    const k = bytesOf(key).slice();
    return this.commitBlind(s, [{ kind: "delete", key: k }], [], o);
  }

  // commitBlind commits a blind record of writes and ops on s (K5).
  private commitBlind(s: KvStream, writes: KvWrite[], ops: KvOp[], o: KvCallOptions): Promise<KvResult> {
    return commit(this, this.writer, s, () => blind(s, writes, ops), this.policy(o));
  }

  // policy is a commit's: the client's re-send budget and poll interval,
  // and o's signal.
  private policy(o: KvCallOptions): CommitOptions {
    return { maxResends: this.maxResends, outcomePollMs: this.outcomePollMs, ...callOf(o) };
  }

  // ownerAuth signs a ZgKvOwner of method on owner (16 bytes) over args, now.
  private async ownerAuth(method: string, owner: Uint8Array, args: Uint8Array): Promise<Auth> {
    const issuedAt = nowSecs();
    return { issuedAt, signature: await signOwner(this.signer, this.domain, { method, owner, argsHash: args, issuedAt }) };
  }

  // readAuth signs a ZgKvRead of method on stream over args at `at`, now.
  private async readAuth(method: string, stream: Uint8Array, args: Uint8Array, at: bigint): Promise<Auth> {
    const issuedAt = nowSecs();
    return { issuedAt, signature: await signRead(this.signer, this.domain, { method, stream, argsHash: args, at, issuedAt }) };
  }

  // close closes the node's connection; calls after it fail.
  close(): void {
    this.node.close();
  }
}

// orDefault is a count option: def when 0 or absent; a negative or
// fractional one is a UsageError.
function orDefault(name: string, v: number | undefined, def: number): number {
  if (v === undefined || v === 0) return def;
  if (!(Number.isSafeInteger(v) && v > 0)) throw new UsageError(`${name} must be a whole number, 0 or more (0: ${def}), got ${v}`);
  return v;
}

// nowSecs is the unix second a signature is issued at.
const nowSecs = (): bigint => BigInt(Math.floor(Date.now() / 1000));

// callOf is an RPC's call options: o's signal, if any.
const callOf = (o: KvCallOptions): { signal?: AbortSignal } => (o.signal ? { signal: o.signal } : {});

// shortValue is a get whose parts do not add up to the size it named.
const shortValue = (why: string) => new StorageError(`kv: the node's value parts do not add up to its size: ${why}`);

// join is parts, n bytes in all, as one array.
function join(parts: Uint8Array[], n: number): Uint8Array {
  const out = new Uint8Array(n);
  let at = 0;
  for (const p of parts) {
    out.set(p, at);
    at += p.length;
  }
  return out;
}
