import { createClient, type Client } from "@connectrpc/connect";
import { createGrpcTransport, type Http2SessionOptions } from "@connectrpc/connect-node";
import { getAddress, isAddress } from "ethers";
import { LAYOUT_CERT_CONTEXT, LAYOUT_PROVIDER_ID, NODE_CERT_CONTEXT, readBinding, type Identity } from "./auth/binding.js";
import { VerifiedSessionManager, type SessionManager } from "./auth/session.js";
import { StorageError, UsageError } from "./errors.js";
import { GuardedSessionManager } from "./h2sessions.js";
import { LayoutService } from "./gen/layout/v1/layout_pb.js";
import { StorageUnit, type EntryState } from "./gen/storage/v1/storage_pb.js";
import { MAX_MESSAGE_SIZE, nodeKey, type NodeRef } from "./layout.js";
import type { Tuning } from "./tuning.js";

export interface WriteRequest {
  epoch: bigint;
  position: bigint;
  payload: Uint8Array;
  capability: Uint8Array;
}

// ReadRequest's ticket is what a secure node admits the read by: a read
// ticket, or the write capability of the uploader's own range; empty for
// none, as an insecure node needs.
export interface ReadRequest {
  epoch: bigint;
  position: bigint;
  ticket: Uint8Array;
}

export interface ChunkRead {
  state: EntryState;
  payload: Uint8Array;
}

// NodeTransport is all storage-node traffic. deadline is a Date.now()
// instant. A call fails with a ConnectError: a refusal carries the node's
// storage.v1.Refusal (reason, retry, current epoch), and a call no node
// answered is Unavailable or DeadlineExceeded.
export interface NodeTransport {
  write(node: NodeRef, req: WriteRequest, deadline: number, signal?: AbortSignal): Promise<void>;
  read(node: NodeRef, req: ReadRequest, deadline: number, signal?: AbortSignal): Promise<ChunkRead>;
  // prune closes the connections of nodes keep, the layout at epoch, no
  // longer names; an older epoch's prune closes nothing.
  prune(epoch: bigint, keep: readonly NodeRef[]): void;
  close(): Promise<void>;
}

// TransportSecurity is how connections are made: verified TLS presenting
// identity (none: anonymous, enough for the open calls, such as GetLayout
// and GetPrices; every lookup of a file needs a key), or plaintext h2c for
// local development.
export type TransportSecurity = { insecure: false; identity: Identity | undefined } | { insecure: true };

function pings(t: Tuning): Http2SessionOptions {
  // While a call is in flight and nothing was heard for rpcTimeoutMs (at
  // least 10 s), the server is pinged, and the connection dropped unless it
  // answers within rpcTimeoutMs. An idle connection is not pinged, and one
  // unused for idleConnTimeoutMs is closed.
  return { pingIntervalMs: Math.max(t.rpcTimeoutMs, 10_000), pingTimeoutMs: t.rpcTimeoutMs, idleConnectionTimeoutMs: t.idleConnTimeoutMs };
}

// session makes the session manager for one server at host:port: verified
// TLS against check, or plaintext.
function session(endpoint: string, security: TransportSecurity, t: Tuning, check: (der: Uint8Array) => string | undefined): { url: string; sm: SessionManager & { abort(reason?: Error): void } } {
  if (security.insecure) {
    const url = `http://${endpoint}`;
    return { url, sm: new GuardedSessionManager(url, pings(t)) };
  }
  const url = `https://${endpoint}`;
  return { url, sm: new VerifiedSessionManager(new URL(url), security.identity, check, pings(t), t.rpcTimeoutMs) };
}

// expect is the check of a server bound to (context, providerId, signer).
function expectBinding(context: string, providerId: bigint, signer: string): (der: Uint8Array) => string | undefined {
  return (der) => {
    try {
      const b = readBinding(context, der);
      if (b.providerId === providerId && b.signer === signer) return undefined;
      return `server binding is (provider ${b.providerId}, signer ${b.signer}), want (provider ${providerId}, signer ${signer})`;
    } catch (e) {
      return (e as Error).message;
    }
  };
}

interface Conn {
  client: Client<typeof StorageUnit>;
  sm: { abort(reason?: Error): void };
}

// GrpcNodeTransport talks to each node directly over one connection, made on
// first use and kept, keyed by the whole node reference: a node's
// connection verified its binding to the operator the layout named, so a node
// the layout names another way gets a new one.
export class GrpcNodeTransport implements NodeTransport {
  private readonly conns = new Map<string, Conn>();
  private pruned = 0n;
  private closed = false;

  constructor(private readonly security: TransportSecurity, private readonly tuning: Tuning) {}

  async write(node: NodeRef, req: WriteRequest, deadline: number, signal?: AbortSignal): Promise<void> {
    await this.conn(node).client.write(req, callOptions(deadline, signal));
  }

  async read(node: NodeRef, req: ReadRequest, deadline: number, signal?: AbortSignal): Promise<ChunkRead> {
    const resp = await this.conn(node).client.read(req, callOptions(deadline, signal));
    return { state: resp.state, payload: resp.payload };
  }

  prune(epoch: bigint, keep: readonly NodeRef[]): void {
    if (epoch < this.pruned) return;
    this.pruned = epoch;
    const named = new Set(keep.map(nodeKey));
    for (const [key, c] of this.conns) {
      if (!named.has(key)) {
        c.sm.abort();
        this.conns.delete(key);
      }
    }
  }

  async close(): Promise<void> {
    this.closed = true;
    for (const c of this.conns.values()) c.sm.abort();
    this.conns.clear();
  }

  private conn(node: NodeRef): Conn {
    if (this.closed) throw new StorageError("the client is closed");
    const key = nodeKey(node);
    let c = this.conns.get(key);
    if (!c) {
      // Fail closed: a secure dial needs the operator to verify against.
      if (!this.security.insecure && node.operatorAddress === "") throw new StorageError(`node ${node.providerId}: no operator address`);
      const check = this.security.insecure ? () => undefined : expectBinding(NODE_CERT_CONTEXT, node.providerId, getAddress(node.operatorAddress));
      const { url, sm } = session(node.endpoint, this.security, this.tuning, check);
      c = { client: createClient(StorageUnit, createGrpcTransport({ baseUrl: url, sessionManager: sm, readMaxBytes: MAX_MESSAGE_SIZE, writeMaxBytes: MAX_MESSAGE_SIZE })), sm };
      this.conns.set(key, c);
    }
    return c;
  }
}

function callOptions(deadline: number, signal?: AbortSignal) {
  return { timeoutMs: Math.max(1, deadline - Date.now()), ...(signal ? { signal } : {}) };
}

// dialLayout connects to the layout at endpoint (host:port). Secure, it
// verifies the server's binding to serviceAddress, the layout's on-chain
// identity, at provider 0.
export function dialLayout(endpoint: string, security: TransportSecurity, serviceAddress: string, t: Tuning): { client: Client<typeof LayoutService>; close(): void } {
  let check: (der: Uint8Array) => string | undefined = () => undefined;
  if (!security.insecure) {
    if (!isAddress(serviceAddress)) throw new UsageError(`serviceAddress ${JSON.stringify(serviceAddress)} is not an address`);
    check = expectBinding(LAYOUT_CERT_CONTEXT, LAYOUT_PROVIDER_ID, getAddress(serviceAddress));
  }
  const { url, sm } = session(endpoint, security, t, check);
  const client = createClient(LayoutService, createGrpcTransport({ baseUrl: url, sessionManager: sm, readMaxBytes: MAX_MESSAGE_SIZE, writeMaxBytes: MAX_MESSAGE_SIZE }));
  return { client, close: () => sm.abort() };
}
