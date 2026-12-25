import { X509Certificate } from "node:crypto";
import type { LookupAddress, LookupOptions } from "node:dns";
import { readFile } from "node:fs/promises";
import type { LookupFunction } from "node:net";
import { createClient, type Client } from "@connectrpc/connect";
import { createGrpcTransport } from "@connectrpc/connect-node";
import { loopbackHost, parseDialAddress } from "../address.js";
import { UsageError } from "../errors.js";
import { GuardedSessionManager } from "../h2sessions.js";
import { KvNode } from "../gen/kvinstance/v1/instance_pb.js";

// While a call runs and nothing was heard for KEEPALIVE_MS, the node is
// pinged, and the connection dropped unless it answers within
// KEEPALIVE_TIMEOUT_MS, as the Go SDK's keepalive does; an idle connection
// is not pinged.
const KEEPALIVE_MS = 30_000;
const KEEPALIVE_TIMEOUT_MS = 10_000;

// NodeConn is one KV node's client and the connection under it.
export interface NodeConn {
  client: Client<typeof KvNode>;
  close(): void;
}

// dialNode makes the client of the node at address, host:port: TLS
// verified against ca (PEM text or the path of a PEM file) or Node's roots,
// or, with insecureTransport, plaintext to a loopback host alone. It
// connects nothing: the first call does. A bad option is a UsageError.
export async function dialNode(address: string, o: { ca?: string | undefined; insecureTransport?: boolean | undefined }): Promise<NodeConn> {
  const { host, port } = parseDialAddress("node", address);
  const insecure = o.insecureTransport === true;
  if (insecure && !loopbackHost(host)) throw new UsageError(`insecureTransport: ${host} is not a loopback host; plaintext goes to localhost, 127.0.0.0/8 or [::1] alone`);
  if (insecure && o.ca !== undefined) throw new UsageError("ca and insecureTransport together: plaintext verifies no certificate");
  const ca = o.ca === undefined ? undefined : await readCa(o.ca);
  const url = `${insecure ? "http" : "https"}://${host}:${port}`;
  // rejectUnauthorized is set here, so NODE_TLS_REJECT_UNAUTHORIZED=0
  // cannot skip the certificate's check. Plaintext never leaves the host,
  // whatever a resolver says: localhost is dialled at 127.0.0.1, then
  // [::1], asking none.
  const dial = insecure ? (host === "localhost" ? { lookup: loopbackLookup, autoSelectFamily: true } : {}) : { rejectUnauthorized: true, ...(ca && { ca }) };
  const sm = new GuardedSessionManager(url, { pingIntervalMs: KEEPALIVE_MS, pingTimeoutMs: KEEPALIVE_TIMEOUT_MS }, dial);
  return { client: createClient(KvNode, createGrpcTransport({ baseUrl: url, sessionManager: sm })), close: () => sm.abort() };
}

// LOOPBACK is what localhost is for plaintext: 127.0.0.1, then [::1].
const LOOPBACK = [{ address: "127.0.0.1", family: 4 }, { address: "::1", family: 6 }];

// loopbackLookup answers a lookup of localhost from LOOPBACK, never asking
// a resolver, which could name another host.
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
