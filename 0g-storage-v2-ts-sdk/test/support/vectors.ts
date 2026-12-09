import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const common = fileURLToPath(new URL("../../../0g-storage-common/", import.meta.url));

// vector reads a JSON file under 0g-storage-common, the vectors the Go and
// Rust tests share. Integers beyond 2^53 (provider ids, positions) arrive as
// bigints, read from their source text, so none loses precision.
export function vector<T>(path: string): T {
  return JSON.parse(readFileSync(common + path, "utf8"), (_key, value: unknown, ctx?: { source?: string }) =>
    typeof value === "number" && !Number.isSafeInteger(value) && ctx?.source !== undefined && /^-?[0-9]+$/.test(ctx.source)
      ? BigInt(ctx.source)
      : value,
  ) as T;
}

export const hex = (b: Uint8Array): string => Buffer.from(b).toString("hex");
export const unhex = (s: string): Uint8Array => new Uint8Array(Buffer.from(s, "hex"));
