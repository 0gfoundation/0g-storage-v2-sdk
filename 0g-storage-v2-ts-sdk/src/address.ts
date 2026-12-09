import { isIP } from "node:net";
import { UsageError } from "./errors.js";

// parseLayoutAddress returns the host:port addr names, as the Go client's
// layoutaddr.Parse reads it: host, host:port, https://host or
// https://host:port, with at most one trailing "/", the port 443 when absent,
// an IPv6 host bracketed. The scheme only spells the address as a URL;
// whether the dial is plaintext is the insecureTransport option, never the
// scheme. Anything else is a UsageError naming the forms.
export function parseLayoutAddress(addr: string): string {
  let a = addr.startsWith("https://") ? addr.slice("https://".length) : addr;
  if (a.endsWith("/")) a = a.slice(0, -1);
  let host = a;
  let port = "443";
  const colon = a.lastIndexOf(":");
  if (colon > a.lastIndexOf("]")) {
    host = a.slice(0, colon);
    port = a.slice(colon + 1);
  }
  const n = /^[0-9]+$/.test(port) ? Number(port) : NaN;
  if (!(n >= 1 && n <= 65535) || !validHost(host)) {
    throw new UsageError(`layout address ${JSON.stringify(addr)}: give host, host:port, https://host or https://host:port (the port 443 when absent)`);
  }
  return `${host}:${n}`;
}

// validHost is whether h is a bracketed IPv6 literal without a zone (Go's
// net.ParseIP takes none, where Node's isIP does), or a name or IPv4 address
// of letters, digits, '.', '-' and '_'.
function validHost(h: string): boolean {
  if (h.startsWith("[")) {
    const ip = h.slice(1, -1);
    return h.endsWith("]") && ip.includes(":") && !ip.includes("%") && isIP(ip) === 6;
  }
  return /^[A-Za-z0-9._-]+$/.test(h);
}
