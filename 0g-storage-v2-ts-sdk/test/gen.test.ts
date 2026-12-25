import { readFile, readdir } from "node:fs/promises";
import { describe, expect, it } from "vitest";
import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { GetLayoutResponseSchema, LayoutService } from "../src/gen/layout/v1/layout_pb.js";
import { StorageUnit } from "../src/gen/storage/v1/storage_pb.js";
import { KvAdmin, KvNode } from "../src/gen/kvinstance/v1/instance_pb.js";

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
  // TS-01: the kvinstance stubs carry every KvNode call and the KvAdmin service.
  it("names the KV node's calls", () => {
    expect(Object.keys(KvNode.method).sort()).toEqual(["deletable", "forget", "get", "outcome", "params", "scan", "status", "stream", "write"]);
    expect(KvAdmin.typeName).toBe("kvinstance.v1.KvAdmin");
  });
  // RM-02, TS-01: the SDK generates the layout, storage and kvinstance protos.
  it("generates the layout, storage and kvinstance protos", async () => {
    const pkg = JSON.parse(await readFile(new URL("../package.json", import.meta.url), "utf8"));
    const paths = [...pkg.scripts.gen.matchAll(/--path \S+\/proto\/(\S+)/g)].map((m) => m[1]);
    expect(paths).toEqual(["layout/v1/layout.proto", "storage/v1/storage.proto", "kvinstance/v1/instance.proto"]);
    expect((await readdir(new URL("../src/gen", import.meta.url))).sort()).toEqual(["kvinstance", "layout", "storage"]);
  });
});
