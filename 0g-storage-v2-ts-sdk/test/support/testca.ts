import { type KeyObject, generateKeyPairSync, randomBytes, sign } from "node:crypto";
import { AsnConvert, OctetString } from "@peculiar/asn1-schema";
import {
  AlgorithmIdentifier, AttributeTypeAndValue, AttributeValue, BasicConstraints, Certificate, ExtendedKeyUsage, Extension, Extensions,
  GeneralName, KeyUsage, KeyUsageFlags, Name, RelativeDistinguishedName, SubjectAlternativeName, SubjectPublicKeyInfo, TBSCertificate,
  Validity, Version, id_ce_basicConstraints, id_ce_extKeyUsage, id_ce_keyUsage, id_ce_subjectAltName, id_kp_serverAuth,
} from "@peculiar/asn1-x509";
import type { Identity } from "../../src/auth/binding.js";

// TestCa is a private CA and a server certificate it issued for localhost
// and 127.0.0.1, as a guarded KV instance's operator would get one: caPem
// is what a client is given as ca, leaf what the server presents.
export interface TestCa {
  caPem: string;
  leaf: Identity;
}

const ECDSA_WITH_SHA256 = "1.2.840.10045.4.3.2";

// mintTestCa makes a fresh CA and leaf, P-256, valid from an hour ago for a
// day.
export function mintTestCa(): TestCa {
  const ca = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const leaf = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const caName = nameOf("zg test CA");
  const caDer = issue(caName, caName, ca.publicKey, ca.privateKey, [
    ext(id_ce_basicConstraints, true, new BasicConstraints({ cA: true })),
    ext(id_ce_keyUsage, true, new KeyUsage(KeyUsageFlags.keyCertSign)),
  ]);
  const leafDer = issue(caName, nameOf("localhost"), leaf.publicKey, ca.privateKey, [
    ext(id_ce_keyUsage, true, new KeyUsage(KeyUsageFlags.digitalSignature)),
    ext(id_ce_extKeyUsage, false, new ExtendedKeyUsage([id_kp_serverAuth])),
    ext(id_ce_subjectAltName, false, new SubjectAlternativeName([new GeneralName({ dNSName: "localhost" }), new GeneralName({ iPAddress: "127.0.0.1" })])),
  ]);
  return {
    caPem: pem(caDer),
    leaf: { certPem: pem(leafDer), keyPem: leaf.privateKey.export({ type: "pkcs8", format: "pem" }) as string, der: leafDer },
  };
}

function nameOf(cn: string): Name {
  return new Name([new RelativeDistinguishedName([new AttributeTypeAndValue({ type: "2.5.4.3", value: new AttributeValue({ utf8String: cn }) })])]);
}

const ext = (id: string, critical: boolean, value: object) => new Extension({ extnID: id, critical, extnValue: new OctetString(AsnConvert.serialize(value)) });

function issue(issuer: Name, subject: Name, pub: KeyObject, signer: KeyObject, extensions: Extension[]): Uint8Array {
  const serial = randomBytes(16);
  serial[0] = (serial[0]! & 0x7f) | 0x01;
  const notBefore = new Date(Math.floor(Date.now() / 1000) * 1000 - 3_600_000);
  const sigAlg = new AlgorithmIdentifier({ algorithm: ECDSA_WITH_SHA256 });
  const tbs = new TBSCertificate({
    version: Version.v3,
    serialNumber: buf(serial),
    signature: sigAlg,
    issuer,
    validity: new Validity({ notBefore, notAfter: new Date(notBefore.getTime() + 25 * 3_600_000) }),
    subject,
    subjectPublicKeyInfo: AsnConvert.parse(pub.export({ type: "spki", format: "der" }), SubjectPublicKeyInfo),
    extensions: new Extensions(extensions),
  });
  const signature = sign("sha256", new Uint8Array(AsnConvert.serialize(tbs)), signer);
  return new Uint8Array(AsnConvert.serialize(new Certificate({ tbsCertificate: tbs, signatureAlgorithm: sigAlg, signatureValue: buf(signature) })));
}

const buf = (b: Uint8Array): ArrayBuffer => b.buffer.slice(b.byteOffset, b.byteOffset + b.byteLength) as ArrayBuffer;

function pem(der: Uint8Array): string {
  return `-----BEGIN CERTIFICATE-----\n${Buffer.from(der).toString("base64").match(/.{1,64}/g)!.join("\n")}\n-----END CERTIFICATE-----\n`;
}
