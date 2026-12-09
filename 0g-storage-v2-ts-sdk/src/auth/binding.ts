import { generateKeyPairSync, randomBytes, sign } from "node:crypto";
import { AsnConvert, OctetString } from "@peculiar/asn1-schema";
import {
  AlgorithmIdentifier, AttributeTypeAndValue, AttributeValue, Certificate, ExtendedKeyUsage, Extension, Extensions, KeyUsage,
  KeyUsageFlags, Name, RelativeDistinguishedName, SubjectPublicKeyInfo, TBSCertificate, Validity, Version, id_ce_extKeyUsage,
  id_ce_keyUsage, id_kp_clientAuth, id_kp_serverAuth,
} from "@peculiar/asn1-x509";
import { secp256k1 } from "@noble/curves/secp256k1.js";
import { keccak_256 } from "@noble/hashes/sha3.js";
import { getAddress } from "ethers";
import { UsageError } from "../errors.js";

// The binding ties a self-signed TLS certificate to an on-chain secp256k1
// identity, as the Go client's authtls package mints and checks it: an X.509
// extension holding the provider id (u64, big-endian) and a 65-byte [R|S|V]
// signature, V 0 or 1, by the identity key over
// keccak256(context ‖ providerId ‖ the certificate's SPKI DER).

export const NODE_CERT_CONTEXT = "0g-node-cert-v1";
export const LAYOUT_CERT_CONTEXT = "0g-layout-cert-v1";
export const USER_CERT_CONTEXT = "0g-user-cert-v1";
// The provider id bound into the layout's and a user's certificates.
export const LAYOUT_PROVIDER_ID = 0n;

export const BINDING_OID = "1.3.6.1.4.1.60723.1.1";
const BINDING_LEN = 8 + 65;
const ECDSA_WITH_SHA256 = "1.2.840.10045.4.3.2";
const COMMON_NAME = "2.5.4.3";

function concat(...parts: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let o = 0;
  for (const p of parts) {
    out.set(p, o);
    o += p.length;
  }
  return out;
}

const u64be = (v: bigint): Uint8Array => {
  const b = new Uint8Array(8);
  new DataView(b.buffer).setBigUint64(0, v);
  return b;
};

export function bindingDigest(context: string, providerId: bigint, spkiDer: Uint8Array): Uint8Array {
  return keccak_256(concat(new TextEncoder().encode(context), u64be(providerId), spkiDer));
}

// signBinding is the extension's value: providerId, then the identity key's
// signature over the digest, V last. Signing is deterministic (RFC 6979), so
// it equals Go's bytes for the same inputs.
export function signBinding(context: string, providerId: bigint, spkiDer: Uint8Array, identityKey: Uint8Array): Uint8Array {
  const rec = secp256k1.sign(bindingDigest(context, providerId, spkiDer), identityKey, { prehash: false, format: "recovered" });
  return concat(u64be(providerId), rec.subarray(1), rec.subarray(0, 1)); // noble puts V first; the binding has it last
}

// Binding is what a certificate's binding proves: the provider id and the
// address of the key that signed it, EIP-55.
export interface Binding {
  providerId: bigint;
  signer: string;
}

// readBinding recovers the binding of the DER certificate der under context.
// Like Go's parser it takes strict DER only (no trailing byte, no other
// encoding of the same values) and no duplicated extension. It throws a
// reason for a certificate without a well-formed binding; the caller compares
// what it returns with the identity it expects.
export function readBinding(context: string, der: Uint8Array): Binding {
  let cert: Certificate;
  try {
    cert = AsnConvert.parse(der, Certificate);
  } catch (e) {
    throw new Error(`not a certificate: ${(e as Error).message}`, { cause: e });
  }
  if (!equal(new Uint8Array(AsnConvert.serialize(cert)), der)) throw new Error("not a DER certificate");
  const exts = cert.tbsCertificate.extensions ?? [];
  if (new Set(exts.map((e) => e.extnID)).size !== exts.length) throw new Error("duplicate extensions");
  const ext = exts.find((e) => e.extnID === BINDING_OID);
  if (!ext) throw new Error("no binding extension");
  const b = new Uint8Array(ext.extnValue.buffer);
  if (b.length !== BINDING_LEN) throw new Error(`binding extension is ${b.length} bytes, want ${BINDING_LEN}`);
  const providerId = new DataView(b.buffer, b.byteOffset).getBigUint64(0);
  const v = b[72]!;
  if (v > 1) throw new Error(`binding recovery id is ${v}, want 0 or 1`);
  const spki = new Uint8Array(AsnConvert.serialize(cert.tbsCertificate.subjectPublicKeyInfo));
  let pub: Uint8Array;
  try {
    // Recovery takes a high s, as Go's does; ethers' would refuse it.
    pub = secp256k1.recoverPublicKey(concat(b.subarray(72, 73), b.subarray(8, 72)), bindingDigest(context, providerId, spki), { prehash: false });
  } catch (e) {
    throw new Error(`binding signature: ${(e as Error).message}`, { cause: e });
  }
  return { providerId, signer: addressOfPublicKey(secp256k1.Point.fromBytes(pub).toBytes(false)) };
}

function addressOfPublicKey(uncompressed: Uint8Array): string {
  return getAddress("0x" + Buffer.from(keccak_256(uncompressed.subarray(1)).subarray(12)).toString("hex"));
}

// parseUserKey reads a hex secp256k1 private key, 0x-prefixed or not. Its
// error never repeats the value: an error message is where a key most easily
// escapes into a log.
export function parseUserKey(hex: string): Uint8Array {
  const h = hex.trim().replace(/^0x/, "");
  const key = /^[0-9a-fA-F]{64}$/.test(h) ? new Uint8Array(Buffer.from(h, "hex")) : undefined;
  if (!key || !secp256k1.utils.isValidSecretKey(key)) throw new UsageError("userKey is not a valid hex secp256k1 private key");
  return key;
}

// addressOf is the EIP-55 address of a secp256k1 private key.
export function addressOf(key: Uint8Array): string {
  return addressOfPublicKey(secp256k1.getPublicKey(key, false));
}

// Identity is a certificate and its TLS key, as PEM for Node's TLS options.
export interface Identity {
  certPem: string;
  keyPem: string;
  der: Uint8Array;
}

// mintIdentity makes a fresh P-256 TLS key and a self-signed certificate
// binding it to identityKey under context, as Go's authtls.NewIdentity does:
// CN = context, valid from an hour ago for ten years, digital signature,
// server and client auth, a random 128-bit serial.
export function mintIdentity(context: string, providerId: bigint, identityKey: Uint8Array): Identity {
  const { publicKey, privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const spki = new Uint8Array(publicKey.export({ type: "spki", format: "der" }));
  const name = new Name([new RelativeDistinguishedName([
    new AttributeTypeAndValue({ type: COMMON_NAME, value: new AttributeValue({ printableString: context }) }),
  ])]);
  const serial = randomBytes(16);
  serial[0] = (serial[0]! & 0x7f) | 0x01; // positive, and no leading zero byte
  const now = new Date();
  const notBefore = new Date(Math.floor(now.getTime() / 1000) * 1000 - 3_600_000);
  const notAfter = new Date(notBefore.getTime() + 3_600_000);
  notAfter.setUTCFullYear(notAfter.getUTCFullYear() + 10);
  const sigAlg = new AlgorithmIdentifier({ algorithm: ECDSA_WITH_SHA256 });
  const ext = (id: string, critical: boolean, value: ArrayBuffer | Uint8Array) => new Extension({ extnID: id, critical, extnValue: new OctetString(value) });
  const tbs = new TBSCertificate({
    version: Version.v3,
    serialNumber: buffer(serial),
    signature: sigAlg,
    issuer: name,
    validity: new Validity({ notBefore, notAfter }),
    subject: name,
    subjectPublicKeyInfo: AsnConvert.parse(spki, SubjectPublicKeyInfo),
    extensions: new Extensions([
      ext(id_ce_keyUsage, true, AsnConvert.serialize(new KeyUsage(KeyUsageFlags.digitalSignature))),
      ext(id_ce_extKeyUsage, false, AsnConvert.serialize(new ExtendedKeyUsage([id_kp_serverAuth, id_kp_clientAuth]))),
      ext(BINDING_OID, false, signBinding(context, providerId, spki, identityKey)),
    ]),
  });
  const signature = sign("sha256", new Uint8Array(AsnConvert.serialize(tbs)), privateKey); // DER ECDSA-Sig-Value
  const der = new Uint8Array(AsnConvert.serialize(new Certificate({ tbsCertificate: tbs, signatureAlgorithm: sigAlg, signatureValue: buffer(signature) })));
  return { certPem: pem("CERTIFICATE", der), keyPem: privateKey.export({ type: "pkcs8", format: "pem" }) as string, der };
}

const buffer = (b: Uint8Array): ArrayBuffer => b.buffer.slice(b.byteOffset, b.byteOffset + b.byteLength) as ArrayBuffer;

function pem(label: string, der: Uint8Array): string {
  const b64 = Buffer.from(der).toString("base64").match(/.{1,64}/g)!.join("\n");
  return `-----BEGIN ${label}-----\n${b64}\n-----END ${label}-----\n`;
}

function equal(a: Uint8Array, b: Uint8Array): boolean {
  return a.length === b.length && a.every((x, i) => x === b[i]);
}
