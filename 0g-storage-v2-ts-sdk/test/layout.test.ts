import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { GetLayoutResponseSchema } from "../src/gen/layout/v1/layout_pb.js";
import { MAX_CHUNKS_PER_FILE, MAX_LABEL_SIZE, MAX_MESSAGE_SIZE, Placement, firstReplica, nodesOf, project, type Layout } from "../src/layout.js";
import { vector } from "./support/vectors.js";

interface JsonNode { provider_id: number | bigint; endpoint: string }
interface PlacementVectors {
  layouts: {
    name: string;
    layout: { epoch: number; r: number; chunk_size: number; segments: { start_pos: number | bigint; stripes: JsonNode[][] }[] };
    cases: { position: number | bigint; stripe: number; replicas: (number | bigint)[] }[];
  }[];
}

const toLayout = (j: PlacementVectors["layouts"][number]["layout"]): Layout => ({
  epoch: BigInt(j.epoch),
  r: j.r,
  chunkSize: BigInt(j.chunk_size),
  maxFileSize: 0n,
  segments: j.segments.map((s) => ({
    startPos: BigInt(s.start_pos),
    stripes: s.stripes.map((st) => st.map((n) => ({ providerId: BigInt(n.provider_id), endpoint: n.endpoint, operatorAddress: "" }))),
  })),
});

describe("project, against placement.json", () => {
  for (const l of vector<PlacementVectors>("testdata/conformance/placement.json").layouts) {
    it.each(l.cases.map((c) => [String(c.position), c] as const))(`${l.name}: position %s`, (_p, c) => {
      const got = project(toLayout(l.layout), BigInt(c.position));
      expect(got.stripe).toBe(c.stripe);
      expect(got.replicas.map((n) => n.providerId)).toEqual(c.replicas.map(BigInt));
    });
  }
});

describe("firstReplica, against reads.json", () => {
  const { first_replica } = vector<{ first_replica: { position: number | bigint; r: number; first: number }[] }>("testdata/conformance/reads.json");
  it.each(first_replica.map((c) => [String(c.position), c.r, c] as const))("position %s of %i", (_p, _r, c) => {
    expect(firstReplica(BigInt(c.position), c.r)).toBe(c.first);
  });
});

describe("the limits, against limits.json", () => {
  it("match Go's", () => {
    const limits = vector<{ max_message_size: number; max_chunks_per_file: number }>("testdata/conformance/limits.json");
    expect(MAX_MESSAGE_SIZE).toBe(limits.max_message_size);
    expect(MAX_CHUNKS_PER_FILE).toBe(limits.max_chunks_per_file);
  });
  // LB-02: the upload label bound, as Go's layout.MaxLabelSize.
  it("MAX_LABEL_SIZE matches limits.json", () => {
    const limits = vector<{ max_label_size: number }>("testdata/conformance/limits.json");
    expect(MAX_LABEL_SIZE).toBe(32);
    expect(MAX_LABEL_SIZE).toBe(limits.max_label_size);
  });
});

const layoutAt = (epoch: bigint, ids: number[][]) => create(GetLayoutResponseSchema, {
  epoch, r: ids[0]!.length, chunkSize: 1024n,
  segments: [{ startPos: 0n, stripes: ids.map((s) => ({ nodes: s.map((id) => ({ providerId: BigInt(id), endpoint: `127.0.0.1:${9000 + id}`, operatorAddress: "" })) })) }],
});

describe("Placement", () => {
  it("never moves the cache to an older epoch", async () => {
    const answers = [layoutAt(5n, [[1, 2]]), layoutAt(3n, [[3, 4]])];
    const seen: bigint[] = [];
    const p = new Placement({ getLayout: async () => answers.shift()!, nextTokens: async () => { throw new Error("unused"); } }, (l) => seen.push(l.epoch));
    await p.refresh();
    await p.refresh();
    expect((await p.resolve(0n)).epoch).toBe(5n);
    expect((await p.resolve(0n)).replicas.map((n) => n.providerId)).toEqual([1n, 2n]);
    expect(seen).toEqual([5n, 5n]);
  });
  it("fetches the layout on first use", async () => {
    let calls = 0;
    const p = new Placement({ getLayout: async () => { calls++; return layoutAt(1n, [[1, 2, 3]]); }, nextTokens: async () => { throw new Error("unused"); } });
    expect((await p.resolve(7n)).replicas).toHaveLength(3);
    await p.resolve(8n);
    expect(calls).toBe(1);
  });
  it("carries the largest file the layout takes, which an object's piece size follows from", async () => {
    const p = new Placement({ getLayout: async () => create(GetLayoutResponseSchema, { ...layoutAt(1n, [[1]]), maxFileSize: 10n << 30n }), nextTokens: async () => { throw new Error("unused"); } });
    expect((await p.refresh()).maxFileSize).toBe(10n << 30n);
  });
  it("lists each node once", () => {
    const l: Layout = { epoch: 1n, r: 2, chunkSize: 1n, maxFileSize: 0n, segments: [
      { startPos: 0n, stripes: [[n(1), n(2)], [n(2), n(3)]] },
      { startPos: 10n, stripes: [[n(3), n(1)]] },
    ] };
    expect(nodesOf(l).map((x) => x.providerId)).toEqual([1n, 2n, 3n]);
  });
});

function n(id: number) {
  return { providerId: BigInt(id), endpoint: `h:${id}`, operatorAddress: "" };
}
