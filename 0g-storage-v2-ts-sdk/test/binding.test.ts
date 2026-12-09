import { X509Certificate, createPrivateKey } from "node:crypto";
import { describe, expect, it } from "vitest";
import {
  LAYOUT_PROVIDER_ID, USER_CERT_CONTEXT, addressOf, bindingDigest, mintIdentity, parseUserKey, readBinding, signBinding,
} from "../src/auth/binding.js";
import { UsageError } from "../src/errors.js";
import { hex, unhex, vector } from "./support/vectors.js";

interface CertVector {
  name: string;
  context: string;
  cert_der: string;
  verdict: { ok: boolean; provider_id: number | bigint; signer: string };
  minted?: { identity_key: string; provider_id: number | bigint; spki_der: string; digest: string; binding: string };
}
const { certs } = vector<{ certs: CertVector[] }>("testdata/conformance/certs.json");

describe("readBinding, against certs.json", () => {
  it.each(certs.map((c) => [c.name, c] as const))("%s", (_name, c) => {
    const read = () => readBinding(c.context, unhex(c.cert_der));
    if (!c.verdict.ok) {
      expect(read).toThrow();
      return;
    }
    const b = read();
    expect(b.providerId).toBe(BigInt(c.verdict.provider_id));
    expect(b.signer.toLowerCase()).toBe(c.verdict.signer.toLowerCase());
  });
});

describe("signBinding, against Go's minted bindings", () => {
  it.each(certs.filter((c) => c.minted).map((c) => [c.name, c] as const))("%s", (_name, c) => {
    const m = c.minted!;
    expect(hex(bindingDigest(c.context, BigInt(m.provider_id), unhex(m.spki_der)))).toBe(m.digest);
    expect(hex(signBinding(c.context, BigInt(m.provider_id), unhex(m.spki_der), unhex(m.identity_key)))).toBe(m.binding);
  });
});

describe("mintIdentity", () => {
  const key = unhex("44".repeat(32));
  const id = mintIdentity(USER_CERT_CONTEXT, LAYOUT_PROVIDER_ID, key);
  it("binds the certificate to the key's address", () => {
    expect(readBinding(USER_CERT_CONTEXT, id.der)).toEqual({ providerId: 0n, signer: addressOf(key) });
  });
  it("mints what OpenSSL reads, for the TLS key it returns", () => {
    const cert = new X509Certificate(id.certPem);
    expect(cert.subject).toBe(`CN=${USER_CERT_CONTEXT}`);
    expect(cert.checkPrivateKey(createPrivateKey(id.keyPem))).toBe(true);
    const from = new Date(cert.validFrom).getTime();
    expect(Date.now() - from).toBeGreaterThan(3_000_000);
  });
  it("mints a fresh TLS key each time", () => {
    expect(hex(mintIdentity(USER_CERT_CONTEXT, 0n, key).der)).not.toBe(hex(id.der));
  });
});

describe("parseUserKey", () => {
  it("reads hex with or without 0x", () => {
    expect(hex(parseUserKey("0x" + "44".repeat(32)))).toBe("44".repeat(32));
    expect(hex(parseUserKey("44".repeat(32) + "\n"))).toBe("44".repeat(32));
  });
  it("refuses anything else without repeating it", () => {
    for (const bad of ["", "12", "00".repeat(32), "zz".repeat(32), "ff".repeat(32)]) {
      const err = (() => { try { parseUserKey(bad); } catch (e) { return e as Error; } })();
      expect(err).toBeInstanceOf(UsageError);
      if (bad.length > 4) expect(err!.message).not.toContain(bad);
    }
  });
});
