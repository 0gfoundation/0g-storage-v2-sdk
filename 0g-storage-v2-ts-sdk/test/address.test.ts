import { describe, expect, it } from "vitest";
import { loopbackHost, parseDialAddress, parseLayoutAddress } from "../src/address.js";
import { UsageError } from "../src/errors.js";
import { vector } from "./support/vectors.js";

const table = vector<{ accepted: [string, string][]; refused: string[] }>("layoutaddr/testdata/addresses.json");

describe("parseLayoutAddress, against the table Go and Rust share", () => {
  it.each(table.accepted)("reads %j as %j", (addr, want) => {
    expect(parseLayoutAddress(addr)).toBe(want);
  });
  it.each(table.refused.map((a) => [a]))("refuses %j", (addr) => {
    expect(() => parseLayoutAddress(addr)).toThrow(UsageError);
  });
});

describe("loopbackHost", () => {
  // A URL's hostname: an IPv6 literal bracketed, as new URL() spells it.
  it.each(["localhost", "LOCALHOST", "127.0.0.1", "127.255.0.9", "[::1]"])("takes %j as loopback", (h) => {
    expect(loopbackHost(h)).toBe(true);
  });
  it.each(["example.com", "10.0.0.1", "128.0.0.1", "0.0.0.0", "[::]", "[::2]", "localhost.example.com", "127.0.0.1.example.com", ""])("refuses %j", (h) => {
    expect(loopbackHost(h)).toBe(false);
  });
});

// TS-08: the KV node's address, host:port.
describe("parseDialAddress", () => {
  it.each([
    ["kv.example.com:7600", "kv.example.com", 7600],
    ["127.0.0.1:1", "127.0.0.1", 1],
    ["[::1]:65535", "[::1]", 65535],
  ] as const)("reads %j", (addr, host, port) => {
    expect(parseDialAddress("node", addr)).toEqual({ host, port });
  });
  it.each(["kv.example.com", ":7600", "kv.example.com:0", "kv.example.com:65536", "https://kv.example.com:7600", "kv.example.com:7600/", "::1:7600", "[fe80::1%eth0]:7600", "a b:1", ""])("refuses %j, naming the option", (addr) => {
    expect(() => parseDialAddress("node", addr)).toThrow(/^node /);
  });
});
