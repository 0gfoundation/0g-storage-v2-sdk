import { secp256k1 } from "@noble/curves/secp256k1.js";
import { TypedDataEncoder, getBytes, type TypedDataField } from "ethers";

// The statements a user signs for a relayer to carry (relayer-design.md §3),
// as Go's relayauth package encodes and signs them: EIP-712 typed data, so a
// wallet can show what it signs,
//
//   EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)
//     name "0G Storage", version "1", the chain's id, StoragePayouts
//   Upload(bytes32 dataHash,uint64 fileSize,uint64 signedAt)
//   Delete(bytes32 dataHash,uint64 signedAt)
//   HotDownload(bytes32 dataHash,uint64 signedAt)
//   Standing(uint64 signedAt)
//   List(uint64 signedAt)
//
// signed by the user's key as 65 bytes, R ‖ S ‖ V with V in {0, 1}. A
// HotDownload has a Delete's fields: only its type hash tells it apart. A
// Standing and a List name no content, so they too differ in their type
// hashes alone.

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

// Statement is what a user signs: an Upload covers every call of one upload,
// a Delete the deletion of the user's file with dataHash, a HotDownload a
// ticket to a paid download of dataHash, billed to the signer
// (hot-storage-design.md §3.1), a Standing the read of the signer's account's
// standing and a List the listing of its files (storage-accounts-design.md
// §6). signedAt is unix seconds.
export type Statement =
  | { kind: "Upload"; dataHash: Uint8Array; fileSize: bigint; signedAt: bigint }
  | { kind: "Delete"; dataHash: Uint8Array; signedAt: bigint }
  | { kind: "HotDownload"; dataHash: Uint8Array; signedAt: bigint }
  | { kind: "Standing"; signedAt: bigint }
  | { kind: "List"; signedAt: bigint };

const TYPES: Record<Statement["kind"], TypedDataField[]> = {
  Upload: [{ name: "dataHash", type: "bytes32" }, { name: "fileSize", type: "uint64" }, { name: "signedAt", type: "uint64" }],
  Delete: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  HotDownload: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  Standing: [{ name: "signedAt", type: "uint64" }],
  List: [{ name: "signedAt", type: "uint64" }],
};

const domainOf = (d: Domain) => ({ name: NAME, version: VERSION, chainId: d.chainId, verifyingContract: d.verifyingContract });
// Each statement is hashed under its own type alone: a type set holding more
// than one would leave ethers no primary type.
const typesOf = (s: Statement) => ({ [s.kind]: TYPES[s.kind] });
function valueOf(s: Statement): Record<string, unknown> {
  switch (s.kind) {
    case "Upload":
      return { dataHash: s.dataHash, fileSize: s.fileSize, signedAt: s.signedAt };
    case "Delete":
    case "HotDownload":
      return { dataHash: s.dataHash, signedAt: s.signedAt };
    case "Standing":
    case "List":
      return { signedAt: s.signedAt };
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

// digest is what is signed: keccak256(0x1901 ‖ separator ‖ structHash).
export function digest(d: Domain, s: Statement): Uint8Array {
  return getBytes(TypedDataEncoder.hash(domainOf(d), typesOf(s), valueOf(s)));
}

// sign signs s under d with key: R ‖ S ‖ V, V in {0, 1}. Signing is
// deterministic (RFC 6979), so it equals Go's bytes for the same inputs.
export function sign(d: Domain, s: Statement, key: Uint8Array): Uint8Array {
  const rec = secp256k1.sign(digest(d, s), key, { prehash: false, format: "recovered" });
  const sig = new Uint8Array(65);
  sig.set(rec.subarray(1), 0); // noble puts V first; the statement has it last
  sig[64] = rec[0]!;
  return sig;
}
