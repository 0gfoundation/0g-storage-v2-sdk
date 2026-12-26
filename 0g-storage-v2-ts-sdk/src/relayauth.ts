import { secp256k1 } from "@noble/curves/secp256k1.js";
import { TypedDataEncoder, getBytes, type TypedDataDomain, type TypedDataField } from "ethers";
import { UsageError } from "./errors.js";

// The statements a user signs for a relayer to carry (relayer-design.md §3),
// as Go's relayauth package encodes and signs them: EIP-712 typed data, so a
// wallet can show what it signs,
//
//   EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)
//     name "0G Storage", version "1", the chain's id, StoragePayouts
//   Upload(string owner,bytes label,bytes32 dataHash,uint64 fileSize,uint64 signedAt)
//   Delete(bytes label,bytes32 dataHash,uint64 signedAt)
//   HotDownload(bytes32 dataHash,uint64 signedAt)
//   Standing(uint64 signedAt)
//   List(uint64 signedAt)
//   Publish(bytes32 dataHash,uint64 signedAt)
//   PublishObject(bytes32 dataHash,uint64 signedAt)
//   Unpublish(bytes32 dataHash,uint64 signedAt)
//   EndReadGrants(bytes32 dataHash,uint64 signedAt)
//   Read(bytes32 dataHash,uint64 signedAt,uint64 expiresAt)
//   ReadObject(bytes32 objectId,uint64 signedAt,uint64 expiresAt)
//   GrantUpload(string grantee,bytes label,uint64 dailyByteCap,uint64 signedAt)
//   RevokeUpload(string grantee,bytes label,uint64 signedAt)
//   ListUploadGrants(uint64 signedAt)
//   ListUploads(bytes label,uint64 signedAt)
//   GrantLogReader(string reader,bytes label,uint64 signedAt)
//   RevokeLogReader(string reader,bytes label,uint64 signedAt)
//   ListLogReaders(uint64 signedAt)
//
// signed by the user's key as 65 bytes, R ‖ S ‖ V with V in {0, 1}. An
// Upload names the account that owns the file, "" for the signer's own, and
// the file's label, empty for none; a Delete names the label of the file it
// deletes. A Standing and a List name no content, so they differ in their
// type hashes alone. The visibility statements (private-reads-design.md
// §8.4) open a file to every reader, as a file or as an object, close it,
// or end its read grants; each has a HotDownload's fields and its own type
// hash. A
// Read and a ReadObject are read grants (§6.1): a bearer token for one
// file's bytes, or an object and its pieces, until expiresAt. No relayer
// carries them as a signed call's statement; they travel as encoded grants (below).
// A GrantUpload lets the grantee account upload, under the label, files the
// signer's account owns and pays for, at most dailyByteCap bytes a UTC day
// (0 = uncapped); a RevokeUpload ends that grant; a ListUploadGrants reads
// the signer's account's grants, and differs from a List in its type hash
// alone. A ListUploads pages the signer's account's uploads under the label;
// where a page starts and how many rows it holds are unsigned. A
// GrantLogReader makes the reader account a log reader of the signer's
// account's label (kv-replay-design.md S6): its keys may list, settle and
// download the account's uploads of the label, billed to the account; a
// RevokeLogReader ends that, and a ListLogReaders reads the account's log
// readers.

export const NAME = "0G Storage";
export const VERSION = "1";

// Domain binds a statement to one chain and one deployment: the SDK's own
// configuration, never what a relayer says, so a relayer cannot steer what
// the SDK signs.
export interface Domain {
  chainId: bigint;
  // StoragePayouts, the deployment's anchor: a statement made for another
  // deployment never verifies (storage-accounts-design.md §6).
  verifyingContract: string;
}

// Statement is what a user signs: an Upload covers every call of one upload
// of a file owned by owner (absent or "" for the signer's own account) with
// label (absent or empty for none), a Delete the deletion of the user's file
// with label and dataHash, a HotDownload a
// ticket to a paid download of dataHash, billed to the signer
// (hot-storage-design.md §3.1), a Standing the read of the signer's account's
// standing and a List the listing of its files (storage-accounts-design.md
// §6); a Publish, a PublishObject, an Unpublish and an EndReadGrants change
// the visibility of the signer's file with dataHash; a Read grants
// dataHash's bytes and a ReadObject the object objectId until expiresAt; a
// GrantUpload grants grantee uploads under label (absent or empty for none)
// within dailyByteCap (absent or 0 for uncapped), a RevokeUpload ends that
// grant and a ListUploadGrants lists the signer's account's grants; a
// ListUploads lists the signer's account's uploads under label; a
// GrantLogReader makes reader a log reader of label (never empty), a
// RevokeLogReader ends that and a ListLogReaders lists the signer's
// account's log readers.
// signedAt and expiresAt are unix seconds.
export type Statement =
  | { kind: "Upload"; owner?: string; label?: Uint8Array; dataHash: Uint8Array; fileSize: bigint; signedAt: bigint }
  | { kind: "Delete"; label?: Uint8Array; dataHash: Uint8Array; signedAt: bigint }
  | { kind: "HotDownload"; dataHash: Uint8Array; signedAt: bigint }
  | { kind: "Standing"; signedAt: bigint }
  | { kind: "List"; signedAt: bigint }
  | { kind: "Publish" | "PublishObject" | "Unpublish" | "EndReadGrants"; dataHash: Uint8Array; signedAt: bigint }
  | { kind: "Read"; dataHash: Uint8Array; signedAt: bigint; expiresAt: bigint }
  | { kind: "ReadObject"; objectId: Uint8Array; signedAt: bigint; expiresAt: bigint }
  | { kind: "GrantUpload"; grantee: string; label?: Uint8Array; dailyByteCap?: bigint; signedAt: bigint }
  | { kind: "RevokeUpload"; grantee: string; label?: Uint8Array; signedAt: bigint }
  | { kind: "ListUploadGrants"; signedAt: bigint }
  | { kind: "ListUploads"; label: Uint8Array; signedAt: bigint }
  | { kind: "GrantLogReader" | "RevokeLogReader"; reader: string; label: Uint8Array; signedAt: bigint }
  | { kind: "ListLogReaders"; signedAt: bigint };

const TYPES: Record<Statement["kind"], TypedDataField[]> = {
  Upload: [
    { name: "owner", type: "string" }, { name: "label", type: "bytes" },
    { name: "dataHash", type: "bytes32" }, { name: "fileSize", type: "uint64" }, { name: "signedAt", type: "uint64" },
  ],
  Delete: [{ name: "label", type: "bytes" }, { name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  HotDownload: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  Standing: [{ name: "signedAt", type: "uint64" }],
  List: [{ name: "signedAt", type: "uint64" }],
  Publish: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  PublishObject: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  Unpublish: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  EndReadGrants: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  Read: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }, { name: "expiresAt", type: "uint64" }],
  ReadObject: [{ name: "objectId", type: "bytes32" }, { name: "signedAt", type: "uint64" }, { name: "expiresAt", type: "uint64" }],
  GrantUpload: [
    { name: "grantee", type: "string" }, { name: "label", type: "bytes" },
    { name: "dailyByteCap", type: "uint64" }, { name: "signedAt", type: "uint64" },
  ],
  RevokeUpload: [{ name: "grantee", type: "string" }, { name: "label", type: "bytes" }, { name: "signedAt", type: "uint64" }],
  ListUploadGrants: [{ name: "signedAt", type: "uint64" }],
  ListUploads: [{ name: "label", type: "bytes" }, { name: "signedAt", type: "uint64" }],
  GrantLogReader: [{ name: "reader", type: "string" }, { name: "label", type: "bytes" }, { name: "signedAt", type: "uint64" }],
  RevokeLogReader: [{ name: "reader", type: "string" }, { name: "label", type: "bytes" }, { name: "signedAt", type: "uint64" }],
  ListLogReaders: [{ name: "signedAt", type: "uint64" }],
};

const NO_LABEL = new Uint8Array();
const domainOf = (d: Domain) => ({ name: NAME, version: VERSION, chainId: d.chainId, verifyingContract: d.verifyingContract });
// Each statement is hashed under its own type alone: a type set holding more
// than one would leave ethers no primary type.
const typesOf = (s: Statement) => ({ [s.kind]: TYPES[s.kind] });
function valueOf(s: Statement): Record<string, unknown> {
  switch (s.kind) {
    case "Upload":
      return { owner: s.owner ?? "", label: s.label ?? NO_LABEL, dataHash: s.dataHash, fileSize: s.fileSize, signedAt: s.signedAt };
    case "Delete":
      return { label: s.label ?? NO_LABEL, dataHash: s.dataHash, signedAt: s.signedAt };
    case "HotDownload":
    case "Publish":
    case "PublishObject":
    case "Unpublish":
    case "EndReadGrants":
      return { dataHash: s.dataHash, signedAt: s.signedAt };
    case "Standing":
    case "List":
    case "ListUploadGrants":
    case "ListLogReaders":
      return { signedAt: s.signedAt };
    case "GrantUpload":
      return { grantee: s.grantee, label: s.label ?? NO_LABEL, dailyByteCap: s.dailyByteCap ?? 0n, signedAt: s.signedAt };
    case "RevokeUpload":
      return { grantee: s.grantee, label: s.label ?? NO_LABEL, signedAt: s.signedAt };
    case "ListUploads":
      return { label: s.label, signedAt: s.signedAt };
    case "GrantLogReader":
    case "RevokeLogReader":
      return { reader: s.reader, label: s.label, signedAt: s.signedAt };
    case "Read":
      return { dataHash: s.dataHash, signedAt: s.signedAt, expiresAt: s.expiresAt };
    case "ReadObject":
      return { objectId: s.objectId, signedAt: s.signedAt, expiresAt: s.expiresAt };
  }
}

// separator is the domain separator.
export function separator(d: Domain): Uint8Array {
  return getBytes(TypedDataEncoder.hashDomain(domainOf(d)));
}

// structHash is the statement's EIP-712 struct hash.
export function structHash(s: Statement): Uint8Array {
  return getBytes(TypedDataEncoder.hashStruct(s.kind, typesOf(s), valueOf(s)));
}

// typedData is s under d as a wallet's signTypedData takes it: domain,
// types and value.
export function typedData(
  d: Domain,
  s: Statement,
): [domain: TypedDataDomain, types: Record<string, TypedDataField[]>, value: Record<string, unknown>] {
  return [domainOf(d), typesOf(s), valueOf(s)];
}

// digest is what is signed: keccak256(0x1901 ‖ separator ‖ structHash).
export function digest(d: Domain, s: Statement): Uint8Array {
  return getBytes(TypedDataEncoder.hash(...typedData(d, s)));
}

// sign signs s under d with key: R ‖ S ‖ V, V in {0, 1}. Signing is
// deterministic (RFC 6979), so it equals Go's bytes for the same inputs.
export function sign(d: Domain, s: Statement, key: Uint8Array): Uint8Array {
  return signDigest(digest(d, s), key);
}

// signDigest signs an EIP-712 digest with key as a statement's signature:
// R ‖ S ‖ V, V in {0, 1}.
export function signDigest(digest: Uint8Array, key: Uint8Array): Uint8Array {
  const rec = secp256k1.sign(digest, key, { prehash: false, format: "recovered" });
  const sig = new Uint8Array(65);
  sig.set(rec.subarray(1), 0); // noble puts V first; the statement has it last
  sig[64] = rec[0]!;
  return sig;
}

// A read grant's sizes and its longest life (private-reads-design.md §6.1):
// type (1) ‖ hash (32) ‖ signedAt (8) ‖ expiresAt (8) ‖ signature (65),
// integers big-endian, as unpadded base64url.
export const GRANT_SIZE = 114;
export const GRANT_ENCODED_LEN = 152;
// MAX_GRANT_LIFE_SECS is the longest a grant may live, from its signedAt to
// its expiresAt: the layout's [read] grant_max_secs ceiling and the bound on
// a share.
export const MAX_GRANT_LIFE_SECS = 604800n;

const GRANT_READ = 1;
const GRANT_READ_OBJECT = 2;
const GRANT_TEXT = /^[A-Za-z0-9_-]{152}$/;

// Grant is a signed Read (object false) or ReadObject statement: a bearer
// token that lets whoever holds it download one file, or an object and its
// pieces, until expiresAt, billed to the signer's account. It names no
// reader. hash is the file's data hash or the object id. The SDK signs,
// encodes and decodes grants and verifies none: the relayer and the layout
// check them.
export interface Grant {
  object: boolean;
  hash: Uint8Array;
  signedAt: bigint;
  expiresAt: bigint;
  signature: Uint8Array;
}

const statementOfGrant = (g: Omit<Grant, "signature">): Statement =>
  g.object
    ? { kind: "ReadObject", objectId: g.hash, signedAt: g.signedAt, expiresAt: g.expiresAt }
    : { kind: "Read", dataHash: g.hash, signedAt: g.signedAt, expiresAt: g.expiresAt };

// signGrant signs g's Read or ReadObject statement under d with key.
export function signGrant(d: Domain, g: Omit<Grant, "signature">, key: Uint8Array): Grant {
  return { object: g.object, hash: g.hash, signedAt: g.signedAt, expiresAt: g.expiresAt, signature: sign(d, statementOfGrant(g), key) };
}

// encodeGrant is g's 152 characters, as a link's ?grant= carries them.
export function encodeGrant(g: Grant): string {
  const b = Buffer.alloc(GRANT_SIZE);
  b[0] = g.object ? GRANT_READ_OBJECT : GRANT_READ;
  b.set(g.hash, 1);
  b.writeBigUInt64BE(g.signedAt, 33);
  b.writeBigUInt64BE(g.expiresAt, 41);
  b.set(g.signature, 49);
  return b.toString("base64url");
}

// decodeGrant parses a grant from exactly its 152 characters: padding, the
// standard alphabet, whitespace, another length and a type other than 1 or 2
// are refused, so a grant pasted with a stray character never reads as a
// neighbouring one. It checks the form alone, never the signature.
export function decodeGrant(s: string): Grant {
  // Node's base64url decoder skips what it does not know, so the text is
  // checked before it is decoded.
  if (!GRANT_TEXT.test(s)) {
    throw new UsageError(`a read grant is ${GRANT_ENCODED_LEN} base64url characters, without padding or spaces`);
  }
  const b = Buffer.from(s, "base64url");
  if (b.length !== GRANT_SIZE || (b[0] !== GRANT_READ && b[0] !== GRANT_READ_OBJECT)) {
    throw new UsageError("a read grant's type is 1 (a file) or 2 (an object)");
  }
  return {
    object: b[0] === GRANT_READ_OBJECT,
    hash: new Uint8Array(b.subarray(1, 33)),
    signedAt: b.readBigUInt64BE(33),
    expiresAt: b.readBigUInt64BE(41),
    signature: new Uint8Array(b.subarray(49)),
  };
}
