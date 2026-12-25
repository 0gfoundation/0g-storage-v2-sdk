import { concat, getBytes, keccak256 } from "ethers";
import { UsageError } from "../errors.js";

// KV_LABEL is the upload label every KV record's file carries.
export const KV_LABEL = "zg-kv";

// The domain a stream id hashes before the owner and the name.
const STREAM_DOMAIN = new TextEncoder().encode("zg-kv-stream");

// Bytes is a key, a value or a name as a caller gives it: its bytes, or text
// taken as its UTF-8 bytes.
export type Bytes = Uint8Array | string;

// bytesOf is b's bytes: b itself, or a string's UTF-8 bytes.
export function bytesOf(b: Bytes): Uint8Array {
  return typeof b === "string" ? new TextEncoder().encode(b) : b;
}

// An account id as text: 8-4-4-4-12 hex digits, either case.
const ACCOUNT_TEXT = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/;

// accountBytes is an account id's 16 bytes from its UUID text; any other
// form is a UsageError.
export function accountBytes(uuid: string): Uint8Array {
  if (!ACCOUNT_TEXT.test(uuid)) throw new UsageError(`an account id is 8-4-4-4-12 hex UUID text, not ${JSON.stringify(uuid)}`);
  return new Uint8Array(Buffer.from(uuid.replaceAll("-", ""), "hex"));
}

// accountText is an account id's UUID text, lowercase, from its 16 bytes.
export function accountText(b: Uint8Array): string {
  if (b.length !== 16) throw new UsageError(`an account id is 16 bytes, not ${b.length}`);
  const h = Buffer.from(b).toString("hex");
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}

// streamId is the id of the owner's stream of that name (K1):
// keccak256("zg-kv-stream" ‖ owner's 16 bytes ‖ name).
export function streamId(owner: string, name: Bytes): Uint8Array {
  return getBytes(keccak256(concat([STREAM_DOMAIN, accountBytes(owner), bytesOf(name)])));
}
