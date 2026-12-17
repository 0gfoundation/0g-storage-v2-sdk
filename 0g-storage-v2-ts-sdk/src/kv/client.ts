import { X509Certificate } from "node:crypto";
import type { LookupAddress, LookupOptions } from "node:dns";
import { readFile } from "node:fs/promises";
import type { LookupFunction } from "node:net";
import type { Writable } from "node:stream";
import { create, toBinary, type DescMessage, type DescMethodUnary, type MessageInitShape, type MessageShape } from "@bufbuild/protobuf";
import { ConnectError, type Transport } from "@connectrpc/connect";
import { createGrpcTransport } from "@connectrpc/connect-node";
import { ZeroAddress, getAddress, isAddress } from "ethers";
import { loopbackHost, parseDialAddress } from "../address.js";
import { TESTNET, readUserKey } from "../client.js";
import { streamSink } from "../sink.js";
import { StorageError, UsageError, layoutRefusal } from "../errors.js";
import { GuardedSessionManager } from "../h2sessions.js";
import type { StreamInfo } from "../gen/kv/v1/kv_pb.js";
import { GetRequestSchema, Instance } from "../gen/kvinstance/v1/instance_pb.js";
import { RefusalReason } from "../gen/layout/v1/layout_pb.js";
import { KV_TUNING } from "../tuning.js";
import { KvAbortError, KvBulkLoadError, kvError } from "./errors.js";
import { KV_MAX_MESSAGE_SIZE, bytesOf, streamBytes, type Bytes } from "./keys.js";
import { KvIterator, scanPages, type KvScanOptions } from "./scan.js";
import { KvSigner, type Signed } from "./sign.js";
import { KvTxn } from "./txn.js";

// KvOptions are how a KvClient reaches its instance
// (kv-remote-access-design.md §10.3).
export interface KvOptions {
  // The instance's API, host:port.
  address: string;
  // The caller's storage key: hex, or the path of a file holding it. Every
  // call is then signed with it, for a guarded instance; none for an open
  // instance on loopback.
  userKey?: string;
  // The instance's operator address, which its Status answers as operator
  // and it logs at start: required with userKey. A client never takes it
  // from an answer.
  instanceAddress?: string;
  // The chain's id and StoragePayouts, the domain calls are signed under;
  // the testnet's when absent.
  chainId?: number;
  storagePayouts?: string;
  // The roots the instance's certificate is verified against: PEM text, or
  // the path of a PEM file; Node's default roots when absent. No option
  // skips the check.
  ca?: string;
  // Plaintext HTTP/2, to a loopback host alone: an open instance, or a
  // guarded one in proxy mode reached on its own host. localhost is dialled
  // at 127.0.0.1, then [::1], never through a resolver.
  insecureTransport?: boolean;
}

// KvRunTxnOptions bound runTxn: at most maxAttempts runs.
export interface KvRunTxnOptions extends KvCallOptions {
  maxAttempts?: number;
}

// Status is the instance's applied commit, whether its replay halted and
// why, and its operator's address.
export interface KvStatus {
  applied: bigint;
  halted: boolean;
  haltReason: string;
  operator: string;
}

// KvCallOptions end a call when signal aborts.
export interface KvCallOptions {
  signal?: AbortSignal;
}

// KvReadOptions choose the commit a read reflects: at, a commit (0, the
// default: the instance's applied number), or fresh, the layout's last.
export interface KvReadOptions extends KvCallOptions {
  at?: bigint;
  fresh?: boolean;
}

// KvMeta is a key as of at: whether it is live, the commit that last wrote
// it and its value's size.
export interface KvMeta {
  found: boolean;
  version: bigint;
  at: bigint;
  size: bigint;
}

// KvValue is a key as of at, with its value when found.
export interface KvValue {
  found: boolean;
  version: bigint;
  at: bigint;
  value: Uint8Array | undefined;
}

// KvSink takes a value's bytes as they arrive: a function, awaited, or a
// Writable, whose write callback is awaited.
export type KvSink = ((chunk: Uint8Array) => void | Promise<void>) | Writable;

// writerOf writes to sink; a Writable as a download writes one, listening
// for its 'error' while a write is pending (one emitted with no listener
// would be an uncaught exception) and failing one closed by another.
function writerOf(sink: KvSink, signal: AbortSignal | undefined): (chunk: Uint8Array) => Promise<void> {
  if (typeof sink === "function") return async (c) => { await sink(c); };
  const s = streamSink(sink, signal);
  return (c) => s.write(c);
}

// LOOPBACK is what localhost is for plaintext: 127.0.0.1, then [::1].
const LOOPBACK = [{ address: "127.0.0.1", family: 4 }, { address: "::1", family: 6 }];

// loopbackLookup answers a lookup of localhost from LOOPBACK, never asking a
// resolver, which could name another host.
const loopbackLookup = ((_host: string, options: LookupOptions, cb: (err: Error | null, address: string | LookupAddress[], family?: number) => void) => {
  const all = LOOPBACK.filter((a) => !options.family || a.family === options.family);
  if (options.all) cb(null, all);
  else cb(null, all[0]!.address, all[0]!.family);
}) as unknown as LookupFunction;

// readCa reads ca, PEM text or the path of a PEM file, as the certificates
// it holds, each checked with X509Certificate. One holding none is a
// UsageError naming ca, which never quotes it: a path, DER or base64 would
// otherwise fail every call as an unverifiable certificate.
async function readCa(ca: string): Promise<string[]> {
  let pem = ca;
  if (!ca.includes("-----BEGIN")) {
    try {
      pem = await readFile(ca, "utf8");
    } catch (e) {
      const code = (e as NodeJS.ErrnoException).code ?? "unreadable";
      throw new UsageError(`ca is neither PEM text nor a PEM file that could be read (${code})`);
    }
  }
  const certs: string[] = [];
  for (const block of pem.match(/-----BEGIN CERTIFICATE-----[^-]+-----END CERTIFICATE-----/g) ?? []) {
    try {
      certs.push(new X509Certificate(block).toString());
    } catch {
      // A block that does not parse is no root; none at all is refused below.
    }
  }
  if (certs.length === 0) throw new UsageError("ca holds no PEM certificate: give PEM text or the path of a PEM file");
  return certs;
}

export function concat(parts: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let o = 0;
  for (const p of parts) {
    out.set(p, o);
    o += p.length;
  }
  return out;
}

async function* once<T>(m: T): AsyncIterable<T> {
  yield m;
}

const pathOf = (m: { name: string }): string => `/${Instance.typeName}/${m.name}`;

// KvClient is a Node client of one KV instance (transactional-kv-design.md
// §3.1), as the Go KV SDK is: reads at any applied commit, serializable
// transactions, runTxn, bulk loads and the stream calls, which act as the
// instance's operator. With a key it signs every call
// (kv-remote-access-design.md §4). Making one connects nothing; make one per
// process and close it at the end.
export class KvClient {
  private closed = false;
  // The signer, which holds the key, is #private: no log, inspect or JSON of
  // the client reaches it.
  readonly #signer: KvSigner | undefined;

  private constructor(
    readonly transport: Transport,
    private readonly sessions: GuardedSessionManager,
    signer: KvSigner | undefined,
  ) {
    this.#signer = signer;
  }

  get signer(): KvSigner | undefined {
    return this.#signer;
  }

  // dial validates options and makes a client; it connects nothing, so a
  // TLS failure, an unreachable host or a refused key surfaces on the first
  // call. A malformed option is a UsageError, which never quotes a key.
  static dial(options: KvOptions): Promise<KvClient> {
    return KvClient.open(options, Date.now);
  }

  // open is dial with the signing clock now, for tests.
  static async open(options: KvOptions, now: () => number): Promise<KvClient> {
    const { host, port } = parseDialAddress("address", options.address);
    const insecure = options.insecureTransport === true;
    if (insecure && !loopbackHost(host)) throw new UsageError(`insecureTransport: ${host} is not a loopback host; plaintext goes to localhost, 127.0.0.0/8 or [::1] alone`);
    if (insecure && options.ca !== undefined) throw new UsageError("ca and insecureTransport together: plaintext verifies no certificate");
    let signer: KvSigner | undefined;
    if (options.userKey !== undefined) {
      const key = await readUserKey(options.userKey);
      const instance = options.instanceAddress;
      if (instance === undefined) throw new UsageError("userKey needs instanceAddress, the instance's operator address");
      if (!isAddress(instance)) throw new UsageError(`instanceAddress ${JSON.stringify(instance)} is not an address`);
      if (getAddress(instance) === ZeroAddress) throw new UsageError("instanceAddress is the zero address: give the instance's operator address");
      const chainId = options.chainId ?? TESTNET.chainId;
      if (!(Number.isSafeInteger(chainId) && chainId > 0)) throw new UsageError(`chainId must be a positive whole number, got ${chainId}`);
      const storagePayouts = options.storagePayouts ?? TESTNET.storagePayouts;
      if (!isAddress(storagePayouts)) throw new UsageError(`storagePayouts ${JSON.stringify(storagePayouts)} is not an address`);
      if (getAddress(storagePayouts) === ZeroAddress) throw new UsageError("no StoragePayouts address: pass storagePayouts");
      signer = new KvSigner(key, { chainId: BigInt(chainId), verifyingContract: getAddress(storagePayouts) }, getAddress(instance), now);
    }
    const ca = options.ca === undefined ? undefined : await readCa(options.ca);
    const url = `${insecure ? "http" : "https"}://${host}:${port}`;
    // rejectUnauthorized set here, so NODE_TLS_REJECT_UNAUTHORIZED=0 cannot
    // skip the certificate's check.
    const tls = insecure ? {} : { rejectUnauthorized: true, ...(ca && { ca }) };
    // Plaintext never leaves the host, whatever a resolver says (D14):
    // localhost is dialled at 127.0.0.1, then [::1], asking none.
    const dialOptions = insecure && host === "localhost" ? { lookup: loopbackLookup, autoSelectFamily: true } : tls;
    const sessions = new GuardedSessionManager(url, { pingIntervalMs: KV_TUNING.pingIntervalMs, pingTimeoutMs: KV_TUNING.pingTimeoutMs }, dialOptions);
    const transport = createGrpcTransport({ baseUrl: url, sessionManager: sessions, readMaxBytes: KV_MAX_MESSAGE_SIZE, writeMaxBytes: KV_MAX_MESSAGE_SIZE });
    return new KvClient(transport, sessions, signer);
  }

  // close closes the client's connection; calls after it fail.
  close(): void {
    this.closed = true;
    this.sessions.abort();
  }

  // sign makes a call's entries for its first message body, none without a
  // key. A closed client signs nothing more.
  sign(method: string, body: Uint8Array): Signed | undefined {
    if (this.closed) throw new StorageError("the KV client is closed");
    return this.signer?.sign(method, body);
  }

  // resignable is whether err refused signed as stale and the date it
  // carries moves the signing clock: then the call is signed and sent once
  // more.
  resignable(err: unknown, signed: Signed | undefined): boolean {
    if (!signed || !(err instanceof ConnectError) || layoutRefusal(err)?.reason !== RefusalReason.AUTHORIZATION_EXPIRED) return false;
    return this.signer!.correct(err.metadata.get("date"), signed.signedAt);
  }

  // signed runs the call send makes with a body's entries, once more after
  // a stale statement's refusal that moved the clock.
  async signed<T>(method: string, body: Uint8Array, send: (header: Record<string, string> | undefined) => Promise<T>): Promise<T> {
    for (let again = false; ; again = true) {
      const s = this.sign(method, body);
      try {
        return await send(s?.headers);
      } catch (e) {
        if (!again && this.resignable(e, s)) continue;
        throw e;
      }
    }
  }

  // unary makes the unary call m with input, signed over its bytes.
  async unary<I extends DescMessage, O extends DescMessage>(m: DescMethodUnary<I, O>, input: MessageInitShape<I>, options?: KvCallOptions): Promise<MessageShape<O>> {
    const msg = create(m.input, input);
    try {
      const res = await this.signed(pathOf(m), toBinary(m.input, msg), (h) => this.transport.unary(m, options?.signal, undefined, h, msg));
      return res.message;
    } catch (e) {
      throw kvError(e, `kv ${m.name}`, this.signer);
    }
  }

  // status is the instance's applied commit, halt state and operator.
  async status(options?: KvCallOptions): Promise<KvStatus> {
    const r = await this.unary(Instance.method.status, {}, options);
    return { applied: r.applied, halted: r.halted, haltReason: r.haltReason, operator: r.operator };
  }

  // get is key's value and version, at the instance's applied commit unless
  // at names a commit (the instance syncs first if it is ahead) or fresh
  // syncs it to the layout's last commit first. value is present, empty for
  // an empty value, when found.
  async get(stream: Uint8Array, key: Bytes, options: KvReadOptions = {}): Promise<KvValue> {
    const parts: Uint8Array[] = [];
    const m = await this.getTo(stream, key, (c) => { parts.push(c); }, options);
    return { found: m.found, version: m.version, at: m.at, value: m.found ? concat(parts) : undefined };
  }

  // getTo writes key's value to sink as it arrives, for a value too large to
  // hold, and returns its metadata. Every part's data is written; a value
  // whose bytes differ from its size is an error naming both, after sink got
  // what came. sink's own error is thrown as it is. The call ends on every
  // return, so one ended early never holds the instance's read slot.
  async getTo(stream: Uint8Array, key: Bytes, sink: KvSink, options: KvReadOptions = {}): Promise<KvMeta> {
    const msg = create(GetRequestSchema, { stream: streamBytes(stream), key: bytesOf(key), at: options.at ?? 0n, fresh: options.fresh ?? false });
    const write = writerOf(sink, options.signal);
    const ending = new AbortController();
    const signal = options.signal ? AbortSignal.any([options.signal, ending.signal]) : ending.signal;
    let sinkFailed: { err: unknown } | undefined;
    try {
      const m = Instance.method.get;
      const res = await this.signed(pathOf(m), toBinary(GetRequestSchema, msg), (h) => this.transport.stream(m, signal, undefined, h, once(msg)));
      let meta: KvMeta | undefined;
      let got = 0n;
      for await (const p of res.message) {
        meta ??= { found: p.found, version: p.version, at: p.at, size: p.size };
        if (p.data.length > 0) {
          try {
            await write(p.data);
          } catch (e) {
            sinkFailed = { err: e };
            throw e;
          }
        }
        got += BigInt(p.data.length);
      }
      if (!meta) throw new StorageError("kv Get: the instance answered no part");
      if (got !== meta.size) throw new StorageError(`kv Get: the value came as ${got} bytes, its size is ${meta.size}`);
      return meta;
    } catch (e) {
      throw sinkFailed ? sinkFailed.err : kvError(e, "kv Get", this.signer);
    } finally {
      ending.abort();
    }
  }

  // scan iterates stream's live keys in order, a page at a time, all at one
  // commit.
  scan(stream: Uint8Array, options: KvScanOptions = {}): KvIterator {
    return new KvIterator(this, stream, options.at ?? 0n, (it) => scanPages(this, stream, options, it), options.signal ? { signal: options.signal } : {});
  }

  // begin starts a transaction at the instance's applied commit.
  begin(options: KvCallOptions = {}): Promise<KvTxn> {
    return this.beginAt(0n, false, options);
  }

  // beginAt starts a transaction at a snapshot of at least minCommit, or at
  // the layout's last when fresh.
  async beginAt(minCommit: bigint, fresh: boolean, options: KvCallOptions = {}): Promise<KvTxn> {
    const r = await this.unary(Instance.method.begin, { minCommit, fresh }, options);
    return new KvTxn(this, r.snapshot);
  }

  // runTxn runs fn in a fresh transaction and commits it, running it again
  // on CONFLICT, SNAPSHOT_TOO_OLD and NEW_SEQUENCER up to maxAttempts
  // (KV_TUNING.runTxnAttempts unless told). After a conflict naming commit c
  // the next transaction begins at a snapshot holding c, so the re-run reads
  // it; after the other two, which name no commit, it begins fresh, at the
  // layout's last. REFUSED, an unknown outcome, a refusal of the call and
  // fn's own error are thrown, never re-run. It answers the commit number.
  async runTxn(fn: (t: KvTxn) => void | Promise<void>, options: KvRunTxnOptions = {}): Promise<bigint> {
    const max = options.maxAttempts ?? KV_TUNING.runTxnAttempts;
    if (!(Number.isSafeInteger(max) && max >= 1)) throw new UsageError(`maxAttempts must be a positive whole number, got ${max}`);
    const call = options.signal ? { signal: options.signal } : {};
    let minCommit = 0n;
    let fresh = false;
    for (let attempt = 1; ; attempt++) {
      const t = await this.beginAt(minCommit, fresh, call);
      await fn(t);
      try {
        return await t.commit(call);
      } catch (e) {
        if (!(e instanceof KvAbortError) || attempt >= max) throw e;
        switch (e.outcome) {
          case "CONFLICT":
            [minCommit, fresh] = [e.commit, false];
            break;
          case "SNAPSHOT_TOO_OLD":
          case "NEW_SEQUENCER":
            [minCommit, fresh] = [0n, true];
            break;
          default:
            throw e;
        }
      }
    }
  }

  // bulkLoad writes the pairs to stream as blind transactions of at most
  // batch writes each, and answers the last one's commit (0 for none). A
  // blind write reads nothing, so no other transaction can make it abort; a
  // REFUSED or unknown outcome, or any other failure, stops the load as a
  // KvBulkLoadError naming the last commit before it, the batches before it
  // committed. As the Go SDK's BulkLoad, it pulls a pair only for the batch
  // it fills, and closes pairs when it stops early.
  async bulkLoad(stream: Uint8Array, pairs: Iterable<[Bytes, Bytes]> | AsyncIterable<[Bytes, Bytes]>, batch: number, options: KvCallOptions = {}): Promise<bigint> {
    if (!(Number.isSafeInteger(batch) && batch >= 1)) throw new UsageError("a bulk load needs a batch of at least one write");
    const s = streamBytes(stream);
    const it = (Symbol.asyncIterator in pairs ? pairs[Symbol.asyncIterator]() : pairs[Symbol.iterator]()) as AsyncIterator<[Bytes, Bytes]> | Iterator<[Bytes, Bytes]>;
    let last = 0n;
    try {
      for (let ended = false; !ended; ) {
        let next = await it.next();
        if (next.done) break;
        const t = await this.begin(options);
        for (let n = 1; ; n++) {
          t.put(s, next.value[0], next.value[1]);
          if (n === batch) break;
          next = await it.next();
          if ((ended = next.done === true)) break;
        }
        last = await t.commit(options);
      }
      return last;
    } catch (e) {
      try {
        await it.return?.();
      } catch {
        // The load's own error is the one reported.
      }
      throw new KvBulkLoadError(last, e);
    }
  }

  // The stream calls act as the instance's operator
  // (transactional-kv-design.md §7, §8) and answer the stream's record.

  // createStream creates the operator's stream name, its account the
  // owner; its id is streamId(operator, name).
  async createStream(name: string, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.createStream, { name }, options);
  }

  // getStream is a stream's state, owner, members and tail.
  async getStream(stream: Uint8Array, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.getStream, { stream: streamBytes(stream) }, options);
  }

  // grantAdmin makes principalId an admin of stream.
  async grantAdmin(stream: Uint8Array, principalId: string, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.grantAdmin, { stream: streamBytes(stream), principalId }, options);
  }

  // renounceAdmin drops the operator's own admin role.
  async renounceAdmin(stream: Uint8Array, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.renounceAdmin, { stream: streamBytes(stream) }, options);
  }

  // revokeAdmin removes principalId as an admin of stream: the owner's call.
  async revokeAdmin(stream: Uint8Array, principalId: string, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.revokeAdmin, { stream: streamBytes(stream), principalId }, options);
  }

  // grantWriter makes principalId a writer of stream.
  async grantWriter(stream: Uint8Array, principalId: string, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.grantWriter, { stream: streamBytes(stream), principalId }, options);
  }

  // revokeWriter removes principalId as a writer of stream, at once.
  async revokeWriter(stream: Uint8Array, principalId: string, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.revokeWriter, { stream: streamBytes(stream), principalId }, options);
  }

  // setWriterCap caps the record bytes principalId may have admitted to
  // stream in a UTC day; 0 admits none, unlike clearWriterCap. A record
  // counts on the UTC day it was submitted, from its upload's admission
  // until it is released, and one past the cap is refused at its upload.
  async setWriterCap(stream: Uint8Array, principalId: string, maxRecordBytesPerDay: bigint, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.setWriterCap, { stream: streamBytes(stream), principalId, capped: true, maxRecordBytesPerDay }, options);
  }

  // clearWriterCap clears principalId's cap in stream.
  async clearWriterCap(stream: Uint8Array, principalId: string, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.setWriterCap, { stream: streamBytes(stream), principalId }, options);
  }

  // offerOwnership offers stream to the account toAccount, its owner once
  // it accepts: the owner's call.
  async offerOwnership(stream: Uint8Array, toAccount: string, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.offerOwnership, { stream: streamBytes(stream), toAccount }, options);
  }

  // withdrawOffer withdraws the owner's pending offer.
  async withdrawOffer(stream: Uint8Array, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.withdrawOffer, { stream: streamBytes(stream) }, options);
  }

  // acceptOwnership takes stream on for the operator's account, as offered
  // to it; the account starts paying for it.
  async acceptOwnership(stream: Uint8Array, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.acceptOwnership, { stream: streamBytes(stream) }, options);
  }

  // dropStream drops stream for good: the owner's call. Once applied, it
  // reads absent at every commit.
  async dropStream(stream: Uint8Array, options?: KvCallOptions): Promise<StreamInfo> {
    return this.unary(Instance.method.dropStream, { stream: streamBytes(stream) }, options);
  }
}
