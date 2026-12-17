import { keccak_256 } from "@noble/hashes/sha3.js";
import { getBytes, isAddress } from "ethers";
import { UsageError } from "../errors.js";

// The KV instance API's limits, as every peer derives them from kvlimits
// (testdata/conformance/limits.json): a Commit data part and a Get part
// carry at most KV_MAX_PART_SIZE value bytes, a scan page at most
// KV_MAX_SCAN_LIMIT keys.
export const KV_MAX_PART_SIZE = 1 << 20;
export const KV_MAX_SCAN_LIMIT = 1000;
// The largest message the client sends or reads: gRPC's default, which a
// part, a scan page and a Commit header stay within (kvlimits' test pins
// the first two, the instance's first-message limit the third).
export const KV_MAX_MESSAGE_SIZE = 4 << 20;

// Bytes is a key or a value: bytes, or a string taken as its UTF-8 bytes.
export type Bytes = Uint8Array | string;

export const bytesOf = (b: Bytes): Uint8Array => (typeof b === "string" ? new TextEncoder().encode(b) : b);

// streamId is the id of creator's stream name, as the layout derives it:
// keccak256(creator ‖ name)[:16]. creator is the address of the principal's
// key that created it, an instance's operator for a stream it created.
export function streamId(creator: string, name: string): Uint8Array {
  if (!isAddress(creator)) throw new UsageError(`creator ${JSON.stringify(creator)} is not an address`);
  const name8 = new TextEncoder().encode(name);
  const pre = new Uint8Array(20 + name8.length);
  pre.set(getBytes(creator), 0);
  pre.set(name8, 20);
  return keccak_256(pre).slice(0, 16);
}

// streamBytes is a stream id as the API takes it: 16 bytes.
export function streamBytes(stream: Uint8Array): Uint8Array {
  if (!(stream instanceof Uint8Array) || stream.length !== 16) throw new UsageError("a stream id is 16 bytes");
  return stream;
}
