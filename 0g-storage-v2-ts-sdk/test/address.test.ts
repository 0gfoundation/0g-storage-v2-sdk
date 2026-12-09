import { describe, expect, it } from "vitest";
import { parseLayoutAddress } from "../src/address.js";
import { UsageError } from "../src/errors.js";
import { vector } from "./support/vectors.js";

const table = vector<{ accepted: [string, string][]; refused: string[] }>("layoutaddr/testdata/addresses.json");

describe("parseLayoutAddress, against the table Go and Rust share", () => {
  it.each(table.accepted)("reads %j as %j", (addr, want) => {
    expect(parseLayoutAddress(addr)).toBe(want);
  });
  it.each(table.refused.map((a) => [a]))("refuses %j", (addr) => {
    expect(() => parseLayoutAddress(addr)).toThrow(UsageError);
  });
});
