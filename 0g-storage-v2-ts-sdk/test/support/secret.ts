import { inspect } from "node:util";

// views are the ways an app's logs show an object: a pino-style copy of its
// enumerable properties (for…in) stringified, util.inspect at any depth, and
// JSON. Bigints are written as strings, as loggers do.
export function views(o: object): string[] {
  const json = (v: unknown) => JSON.stringify(v, (_k, x: unknown) => (typeof x === "bigint" ? x.toString() : x)) ?? "";
  const copy: Record<string, unknown> = {};
  for (const k in o) copy[k] = (o as Record<string, unknown>)[k];
  return [json(copy), inspect(o, { depth: Infinity }), json(o)];
}

// holdsKey is whether text spells key: as hex, or as its 32 bytes in order,
// as inspect prints a Uint8Array or JSON writes one ({"0":…,"1":…}).
export function holdsKey(text: string, key: Uint8Array): boolean {
  if (text.toLowerCase().includes(Buffer.from(key).toString("hex"))) return true;
  const ints = (text.replace(/"\d+":/g, " ").match(/\d+/g) ?? []).map(Number);
  outer: for (let i = 0; i + key.length <= ints.length; i++) {
    for (let j = 0; j < key.length; j++) if (ints[i + j] !== key[j]) continue outer;
    return true;
  }
  return false;
}
