import { describe, expect, it } from "vitest";
import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { GetLayoutResponseSchema, LayoutService } from "../src/gen/layout/v1/layout_pb.js";
import { StorageUnit } from "../src/gen/storage/v1/storage_pb.js";

describe("the generated protobuf code", () => {
  it("round-trips a layout through its wire form", () => {
    const l = create(GetLayoutResponseSchema, {
      epoch: 7n, r: 2, chunkSize: 1024n,
      segments: [{ startPos: 0n, stripes: [{ nodes: [{ providerId: 1n, endpoint: "a:1", operatorAddress: "0x01" }, { providerId: 2n, endpoint: "b:2" }] }] }],
    });
    const back = fromBinary(GetLayoutResponseSchema, toBinary(GetLayoutResponseSchema, l));
    expect(back.segments[0]!.stripes[0]!.nodes.map((n) => n.providerId)).toEqual([1n, 2n]);
    expect(back.epoch).toBe(7n);
  });

  it("names the calls the SDK makes", () => {
    expect(Object.keys(LayoutService.method)).toEqual(expect.arrayContaining(["getLayout", "nextTokens", "submitUpload", "completeUpload", "getFile", "getFileByHash", "deleteFile"]));
    expect(Object.keys(StorageUnit.method)).toEqual(expect.arrayContaining(["write", "read"]));
  });
});
