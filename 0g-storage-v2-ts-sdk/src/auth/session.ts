import * as tls from "node:tls";
import type * as http2 from "node:http2";
import { Code, ConnectError } from "@connectrpc/connect";
import type { GrpcTransportOptions, Http2SessionOptions } from "@connectrpc/connect-node";
import { GuardedSessionManager } from "../h2sessions.js";
import type { Identity } from "./binding.js";

export type SessionManager = NonNullable<GrpcTransportOptions["sessionManager"]>;

// dialTarget is the host and port a TLS connection to url dials. A URL
// elides its scheme's default port, so https://host:443 has none: it is 443.
export function dialTarget(url: URL): { host: string; port: number } {
  return { host: url.hostname.replace(/^\[|\]$/g, ""), port: Number(url.port || 443) };
}

// VerifiedSessionManager is connect's HTTP/2 session manager over TLS
// connections whose server certificate was checked before HTTP/2 was given
// them. Node calls no checkServerIdentity on a self-signed certificate, and a
// check in a secureConnect listener comes too late: destroying the socket
// there crashes http2's own listener, and deferring it lets a request out to
// the impostor first. So each connection is made and checked here, and only
// then handed to the session, whose createConnection takes it.
//
// check returns undefined for the server it expects, or why not. A server
// that fails it, cannot be reached, or does not finish its handshake within
// connectTimeoutMs (Go's MinConnectTimeout, the RPC timeout) fails the call
// that needed the connection with Unavailable, as a down server would: no
// byte of the call is sent. abort ends a handshake in flight too, and every
// later call: a manager aborted is done.
export class VerifiedSessionManager implements SessionManager {
  readonly authority: string;
  private readonly inner: GuardedSessionManager;
  private staged: tls.TLSSocket | undefined;
  private staging: { done: Promise<void>; sock: tls.TLSSocket; fail: (why: string) => void } | undefined;
  private aborted = false;

  constructor(
    private readonly url: URL,
    private readonly identity: Identity | undefined,
    private readonly check: (der: Uint8Array) => string | undefined,
    pings: Http2SessionOptions,
    private readonly connectTimeoutMs: number,
  ) {
    this.inner = new GuardedSessionManager(url, pings, { createConnection: () => this.take() });
    this.authority = this.inner.authority;
  }

  async request(method: string, path: string, headers: http2.OutgoingHttpHeaders, options: Omit<http2.ClientSessionRequestOptions, "signal">): Promise<http2.ClientHttp2Stream> {
    const s = this.inner.state();
    if (this.aborted || s === "closed" || s === "error") await this.stage();
    return this.inner.request(method, path, headers, options);
  }

  notifyResponseByteRead(stream: http2.ClientHttp2Stream): void {
    this.inner.notifyResponseByteRead(stream);
  }

  abort(reason?: Error): void {
    this.aborted = true;
    this.inner.abort(reason);
    this.staging?.fail("connection closed");
    this.staged?.destroy();
    this.staged = undefined;
  }

  // stage makes the next connection: TLS with ALPN h2, presenting identity's
  // certificate, and the server's certificate checked.
  private stage(): Promise<void> {
    if (this.aborted) return Promise.reject(new ConnectError(`${this.url.host}: connection closed`, Code.Unavailable));
    if (this.staged && !this.staged.destroyed) return Promise.resolve();
    if (this.staging) return this.staging.done;
    const sock = tls.connect({
      ...dialTarget(this.url),
      ALPNProtocols: ["h2"],
      rejectUnauthorized: false, // self-signed: the binding check below replaces the CA check
      ...(this.identity ? { cert: this.identity.certPem, key: this.identity.keyPem } : {}),
    });
    let settle!: { resolve: () => void; reject: (e: Error) => void };
    const done = new Promise<void>((resolve, reject) => { settle = { resolve, reject }; });
    const timer = setTimeout(() => fail(`no TLS handshake within ${this.connectTimeoutMs} ms`), this.connectTimeoutMs);
    const finish = () => {
      clearTimeout(timer);
      sock.off("error", onError);
      this.staging = undefined;
    };
    const fail = (why: string) => {
      finish();
      sock.destroy();
      settle.reject(new ConnectError(`${this.url.host}: ${why}`, Code.Unavailable));
    };
    const onError = (e: Error) => fail(e.message);
    sock.once("error", onError);
    sock.once("secureConnect", () => {
      const why = this.check(new Uint8Array(sock.getPeerCertificate(true).raw));
      if (why !== undefined) return fail(why);
      finish();
      this.staged = sock;
      settle.resolve();
    });
    this.staging = { done, sock, fail };
    return done;
  }

  private take(): tls.TLSSocket {
    const s = this.staged;
    this.staged = undefined;
    if (!s || s.destroyed) throw new ConnectError(`${this.url.host}: no verified connection`, Code.Unavailable);
    return s;
  }
}
