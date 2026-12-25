import { TypedDataEncoder, computeAddress, getBytes, hexlify, isHexString, keccak256, type TypedDataDomain, type TypedDataField } from "ethers";
import { TESTNET } from "../client.js";
import { UsageError } from "../errors.js";
import { signDigest, typedData, type Domain } from "../relayauth.js";
import { KV_LABEL } from "./keys.js";

// The statements a client signs to call a KV node (K8), as Go's kvauth
// encodes them: EIP-712 typed data in the KV domain,
//
//   EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)
//     name "0G Storage KV", version "1", the relayer domain's chain and StoragePayouts
//   ZgKvRead(string method,bytes32 stream,bytes32 argsHash,uint64 at,uint64 issuedAt)
//   ZgKvOwner(string method,bytes16 owner,bytes32 argsHash,uint64 issuedAt)
//
// A ZgKvRead signs Get, Scan, Outcome and Stream; a ZgKvOwner signs Status,
// Deletable and Forget. method is the RPC name and argsHash the keccak256 of
// the call's other arguments (below). kvauth.json holds Go, Rust and TS to
// the same bytes.

export const KV_NAME = "0G Storage KV";
export const KV_DOMAIN_VERSION = "1";

// KvDomain is the relayer's domain shape: the KV domain is on the same chain
// and StoragePayouts, under its own name.
export type KvDomain = Domain;

// KV_TESTNET_DOMAIN is the testnet's KV domain, the client's default.
export const KV_TESTNET_DOMAIN: KvDomain = Object.freeze({ chainId: BigInt(TESTNET.chainId), verifyingContract: TESTNET.storagePayouts });

// KvSigner signs a client's statements: an ethers Signer fits, so a wallet
// can sign and show what it signs.
export interface KvSigner {
  getAddress(): Promise<string>;
  signTypedData(domain: TypedDataDomain, types: Record<string, TypedDataField[]>, value: Record<string, unknown>): Promise<string>;
}

// TypedData is what a signer is asked to sign, in signTypedData's order.
export type TypedData = ReturnType<typeof typedData>;

// kvKeySigner signs with a secp256k1 private key (32 bytes, or their hex
// with or without 0x): deterministically (RFC 6979), with V in {0, 1}, as
// Go's kvauth signs.
export function kvKeySigner(privateKey: Uint8Array | string): KvSigner {
  const text = typeof privateKey === "string" && !privateKey.startsWith("0x") ? "0x" + privateKey : privateKey;
  if (typeof text === "string" ? !isHexString(text, 32) : text.length !== 32) {
    throw new UsageError("a private key is 32 bytes, or their hex");
  }
  const key = getBytes(text);
  const address = computeAddress(hexlify(key));
  return {
    getAddress: async () => address,
    signTypedData: async (domain, types, value) => hexlify(signDigest(getBytes(TypedDataEncoder.hash(domain, types, value)), key)),
  };
}

// Each method's argsHash: keccak256 of the call's big-endian arguments not
// already in its statement, where a byte string is its u16 length and its
// bytes. A byte string past 65,535 bytes has no encoding: a UsageError.
const u16 = (n: number) => { const b = Buffer.alloc(2); b.writeUInt16BE(n); return b; };
const u32 = (n: number) => { const b = Buffer.alloc(4); b.writeUInt32BE(n); return b; };
const u64 = (n: bigint) => { const b = Buffer.alloc(8); b.writeBigUInt64BE(n); return b; };
function lenBytes(v: Uint8Array): Uint8Array {
  if (v.length > 0xffff) throw new UsageError(`a ${v.length}-byte argument is longer than a u16 length`);
  return Buffer.concat([u16(v.length), v]);
}
const hash = (parts: Uint8Array[]) => getBytes(keccak256(Buffer.concat(parts)));

export const argsHash = {
  // get: len ‖ key.
  get: (key: Uint8Array) => hash([lenBytes(key)]),
  // scan: len ‖ from ‖ len ‖ to ‖ len ‖ prefix ‖ limit u32 ‖ reverse u8 ‖ len ‖ cursor.
  scan: (from: Uint8Array, to: Uint8Array, prefix: Uint8Array, limit: number, reverse: boolean, cursor: Uint8Array) =>
    hash([lenBytes(from), lenBytes(to), lenBytes(prefix), u32(limit), Uint8Array.of(reverse ? 1 : 0), lenBytes(cursor)]),
  // outcome: owner[16] ‖ position u64.
  outcome: (owner: Uint8Array, position: bigint) => hash([owner, u64(position)]),
  // stream: owner[16].
  stream: (owner: Uint8Array) => hash([owner]),
  // status: nothing.
  status: () => hash([]),
  // deletable: from u64 ‖ limit u32.
  deletable: (from: bigint, limit: number) => hash([u64(from), u32(limit)]),
  // forget: n u32 ‖ positions u64….
  forget: (positions: bigint[]) => hash([u32(positions.length), ...positions.map(u64)]),
};

// KvRead is a ZgKvRead: a call on one stream read at `at` (0: the stream's
// applied position). KvOwner is a ZgKvOwner: a call on the owner's (16
// bytes) state. issuedAt is unix seconds.
export interface KvRead { method: string; stream: Uint8Array; argsHash: Uint8Array; at: bigint; issuedAt: bigint }
export interface KvOwner { method: string; owner: Uint8Array; argsHash: Uint8Array; issuedAt: bigint }

const READ_TYPES = {
  ZgKvRead: [
    { name: "method", type: "string" }, { name: "stream", type: "bytes32" }, { name: "argsHash", type: "bytes32" },
    { name: "at", type: "uint64" }, { name: "issuedAt", type: "uint64" },
  ],
};
const OWNER_TYPES = {
  ZgKvOwner: [
    { name: "method", type: "string" }, { name: "owner", type: "bytes16" }, { name: "argsHash", type: "bytes32" },
    { name: "issuedAt", type: "uint64" },
  ],
};
const kvDomainOf = (d: KvDomain): TypedDataDomain => ({ name: KV_NAME, version: KV_DOMAIN_VERSION, chainId: d.chainId, verifyingContract: d.verifyingContract });

// readTypedData and ownerTypedData are what a signer signs for r or o.
export function readTypedData(d: KvDomain, r: KvRead): TypedData {
  return [kvDomainOf(d), READ_TYPES, { method: r.method, stream: r.stream, argsHash: r.argsHash, at: r.at, issuedAt: r.issuedAt }];
}
export function ownerTypedData(d: KvDomain, o: KvOwner): TypedData {
  return [kvDomainOf(d), OWNER_TYPES, { method: o.method, owner: o.owner, argsHash: o.argsHash, issuedAt: o.issuedAt }];
}

// signatureOf is a signer's 65 bytes, R ‖ S ‖ V with V in {0, 1, 27, 28};
// anything else is a UsageError.
async function signatureOf(signer: KvSigner, t: TypedData): Promise<Uint8Array> {
  const text = await signer.signTypedData(...t);
  const sig = isHexString(text, 65) ? getBytes(text) : undefined;
  if (sig === undefined || ![0, 1, 27, 28].includes(sig[64]!)) {
    throw new UsageError("a signer's signature is 65 bytes, R ‖ S ‖ V with V in {0, 1, 27, 28}");
  }
  return sig;
}

// signRead and signOwner sign r or o under d: 65 bytes, a wallet's V of 27
// or 28 passed through, since the node accepts V in {0, 1, 27, 28}.
export function signRead(signer: KvSigner, d: KvDomain, r: KvRead): Promise<Uint8Array> {
  return signatureOf(signer, readTypedData(d, r));
}
export function signOwner(signer: KvSigner, d: KvDomain, o: KvOwner): Promise<Uint8Array> {
  return signatureOf(signer, ownerTypedData(d, o));
}

// KvUpload is the upload a Write through a node carries: the record's file,
// owned by owner (UUID text), its data hash at the node's chunk size, its
// size, and signedAt in unix seconds.
export interface KvUpload { owner: string; dataHash: Uint8Array; size: bigint; signedAt: bigint }

const KV_LABEL_BYTES = new TextEncoder().encode(KV_LABEL);

// signUpload signs u's relayer Upload statement under the relayer domain d,
// labelled KV_LABEL. A wallet's V of 27 or 28 becomes 0 or 1: the node and
// the relayer accept V in {0, 1} only, so a wallet-signed Write would
// otherwise be refused.
export async function signUpload(signer: KvSigner, d: Domain, u: KvUpload): Promise<Uint8Array> {
  const sig = await signatureOf(
    signer,
    typedData(d, { kind: "Upload", owner: u.owner, label: KV_LABEL_BYTES, dataHash: u.dataHash, fileSize: u.size, signedAt: u.signedAt }),
  );
  if (sig[64]! >= 27) sig[64] = sig[64]! - 27;
  return sig;
}
