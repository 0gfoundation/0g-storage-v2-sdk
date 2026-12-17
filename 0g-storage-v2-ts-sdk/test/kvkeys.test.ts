import { describe, expect, it } from "vitest";
import { KV_MAX_PART_SIZE, KV_MAX_SCAN_LIMIT, streamId } from "../src/kv/keys.js";
import { hex, vector } from "./support/vectors.js";

describe("the KV keys and limits, against the vectors Go and Rust share", () => {
  it("names a stream as the layout does: keccak256(creator ‖ name)[:16]", () => {
    const streams = vector<{ keys: { streams: { creator: string; name: string; id: string }[] } }>("testdata/conformance/kv.json").keys.streams;
    expect(streams.length).toBeGreaterThan(0);
    for (const s of streams) expect(hex(streamId(s.creator, s.name))).toBe(s.id);
  });

  it("refuses a creator that is not an address", () => {
    expect(() => streamId("0x1234", "s")).toThrow(/creator/);
  });

  it("holds the part size and the scan page of limits.json", () => {
    const limits = vector<{ kv_max_part_size: number; kv_max_scan_limit: number }>("testdata/conformance/limits.json");
    expect(KV_MAX_PART_SIZE).toBe(limits.kv_max_part_size);
    expect(KV_MAX_SCAN_LIMIT).toBe(limits.kv_max_scan_limit);
  });
});
