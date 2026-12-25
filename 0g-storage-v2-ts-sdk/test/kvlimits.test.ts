import { describe, expect, it } from "vitest";
import {
  KV_HEADER_SIZE,
  KV_MAX_ENTRIES,
  KV_MAX_KEY_SIZE,
  KV_MAX_NAME_SIZE,
  KV_MAX_PART_SIZE,
  KV_MAX_RECORD,
  KV_MAX_SCAN_LIMIT,
  KV_MIN_RECORD,
  KV_VERSION,
} from "../src/kv/limits.js";
import { vector } from "./support/vectors.js";

describe("K1's constants, against limits.json", () => {
  // TS-02: every constant limits.json carries equals the TS one. The magic,
  // KV_BLIND and the codes are held by kvrecord.json's encodings (TS-04).
  const limits = vector<Record<string, number>>("testdata/conformance/limits.json");
  it.each([
    ["kv_version", KV_VERSION],
    ["kv_header_size", KV_HEADER_SIZE],
    ["kv_min_record", KV_MIN_RECORD],
    ["kv_max_record", KV_MAX_RECORD],
    ["kv_max_entries", KV_MAX_ENTRIES],
    ["kv_max_key_size", KV_MAX_KEY_SIZE],
    ["kv_max_name_size", KV_MAX_NAME_SIZE],
    ["kv_max_part_size", KV_MAX_PART_SIZE],
    ["kv_max_scan_limit", KV_MAX_SCAN_LIMIT],
  ] as const)("%s", (name, value) => {
    expect(limits[name]).toBeDefined();
    expect(value).toBe(limits[name]);
  });
});
