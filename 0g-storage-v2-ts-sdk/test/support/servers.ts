import * as http from "node:http";
import * as http2 from "node:http2";
import type { AddressInfo } from "node:net";
import type { TLSSocket } from "node:tls";
import type { ServiceImpl } from "@connectrpc/connect";
import { connectNodeAdapter } from "@connectrpc/connect-node";
import type { Identity } from "../../src/auth/binding.js";
import { LayoutService } from "../../src/gen/layout/v1/layout_pb.js";
import { StorageUnit } from "../../src/gen/storage/v1/storage_pb.js";

export interface Served {
  endpoint: string;
  // The certificates clients presented, one per TLS connection (empty: none).
  clientCerts: Uint8Array[];
  connections(): number;
  close(): Promise<void>;
}

type AdapterOptions = Parameters<typeof connectNodeAdapter>[0];

// serve runs a gRPC server on host (127.0.0.1 unless told) for one
// service: TLS presenting identity when given (asking for, not requiring, a
// client certificate, as the Go and Rust servers do), plaintext h2c
// otherwise. contextValues hands handlers what they need of each request.
export async function serve(routes: AdapterOptions["routes"], identity?: Identity, host = "127.0.0.1", contextValues?: AdapterOptions["contextValues"]): Promise<Served> {
  const handler = connectNodeAdapter({ routes, ...(contextValues && { contextValues }) });
  const clientCerts: Uint8Array[] = [];
  let connections = 0;
  const server = identity
    ? http2.createSecureServer({ cert: identity.certPem, key: identity.keyPem, requestCert: true, rejectUnauthorized: false }, handler)
    : http2.createServer(handler);
  server.on(identity ? "secureConnection" : "connection", (sock: TLSSocket) => {
    connections++;
    if (identity) clientCerts.push(new Uint8Array(sock.getPeerCertificate(true).raw ?? []));
  });
  const sessions = new Set<http2.ServerHttp2Session>();
  server.on("session", (s) => { sessions.add(s); s.on("close", () => sessions.delete(s)); });
  await new Promise<void>((resolve) => server.listen(0, host, resolve));
  const { port } = server.address() as AddressInfo;
  return {
    endpoint: `${host.includes(":") ? `[${host}]` : host}:${port}`,
    clientCerts,
    connections: () => connections,
    close: () => new Promise<void>((resolve) => {
      for (const s of sessions) s.destroy();
      server.close(() => resolve());
    }),
  };
}

export const serveNode = (impl: Partial<ServiceImpl<typeof StorageUnit>>, identity?: Identity) =>
  serve((r) => r.service(StorageUnit, impl), identity);

export const serveLayout = (impl: Partial<ServiceImpl<typeof LayoutService>>, identity?: Identity) =>
  serve((r) => r.service(LayoutService, impl), identity);

// Answer is what a scripted HTTP server answers a request with.
export interface Answer {
  status: number;
  headers?: Record<string, string>;
  body?: unknown; // JSON, unless a string
}

// Seen is a request a scripted HTTP server took: its method, path with query,
// headers and body.
export interface Seen {
  method: string;
  url: string;
  headers: http.IncomingHttpHeaders;
  body: Buffer;
}

// serveHttp runs a plaintext HTTP/1.1 server on 127.0.0.1 answering each
// request as answer says, and records them.
export async function serveHttp(answer: (req: Seen) => Answer | Promise<Answer>): Promise<{ url: string; seen: Seen[]; close(): Promise<void> }> {
  const seen: Seen[] = [];
  const server = http.createServer(async (req, res) => {
    const chunks: Buffer[] = [];
    for await (const c of req) chunks.push(c as Buffer);
    const s: Seen = { method: req.method!, url: req.url!, headers: req.headers, body: Buffer.concat(chunks) };
    seen.push(s);
    const a = await answer(s);
    const body = a.body === undefined ? "" : typeof a.body === "string" ? a.body : JSON.stringify(a.body);
    res.writeHead(a.status, { "content-type": typeof a.body === "string" ? "text/plain" : "application/json", ...a.headers });
    res.end(body);
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address() as AddressInfo;
  return {
    url: `http://127.0.0.1:${port}`,
    seen,
    close: () => new Promise<void>((resolve) => { server.closeAllConnections(); server.close(() => resolve()); }),
  };
}
