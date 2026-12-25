import { describe, expect, it } from "vitest";
import { UsageError } from "../src/errors.js";
import { KV_LABEL, accountBytes, accountText, bytesOf, streamId } from "../src/kv/keys.js";
import { hex, unhex, vector } from "./support/vectors.js";

interface KvVectors {
  label: string;
  accounts: { text: string; hex: string }[];
  streams: { owner: string; name: string; id: string }[];
}

const kv = vector<KvVectors>("testdata/conformance/kv.json");

describe("account bytes and stream ids, against kv.json", () => {
  it("names the label", () => {
    expect(KV_LABEL).toBe(kv.label);
  });

  // TS-03: streamId equals every kv.json vector, names passed as bytes (a
  // 0x00 byte included).
  it.each(kv.streams.map((s) => [`${s.owner} ${s.name.slice(0, 18)}`, s] as const))("stream %s", (_n, s) => {
    expect("0x" + hex(streamId(s.owner, unhex(s.name.slice(2))))).toBe(s.id);
  });

  it("takes a string name as UTF-8", () => {
    const s = kv.streams.find((v) => v.name === "0x6f7264657273")!;
    expect("0x" + hex(streamId(s.owner, "orders"))).toBe(s.id);
    expect(bytesOf("orders")).toEqual(unhex("6f7264657273"));
    const b = unhex("610062");
    expect(bytesOf(b)).toBe(b);
  });

  it.each(kv.accounts.map((a) => [a.text, a] as const))("account %s", (_t, a) => {
    expect("0x" + hex(accountBytes(a.text))).toBe(a.hex);
    expect(accountText(unhex(a.hex.slice(2)))).toBe(a.text);
  });

  // TS-03 (GO-03's forms): the uppercase UUID round-trips to lowercase.
  it("round-trips an uppercase account to lowercase", () => {
    const b = accountBytes("01938A8E-0000-7000-8000-00000000000A");
    expect(b).toHaveLength(16);
    expect(accountText(b)).toBe("01938a8e-0000-7000-8000-00000000000a");
  });

  // TS-03 (GO-03's bad forms): each throws UsageError.
  it.each([
    ["empty", ""],
    ["without hyphens", "01938a8e00007000800000000000000a"],
    ["35 characters", "01938a8e-0000-7000-8000-00000000000"],
    ["not hex", "01938a8e-0000-7000-8000-00000000000g"],
    ["a hyphen misplaced", "01938a8e0-000-7000-8000-00000000000a"],
  ])("refuses an account %s", (_n, s) => {
    expect(() => accountBytes(s)).toThrow(UsageError);
    expect(() => streamId(s, "a")).toThrow(UsageError);
  });

  it("refuses account bytes that are not 16", () => {
    expect(() => accountText(new Uint8Array(15))).toThrow(UsageError);
  });
});
