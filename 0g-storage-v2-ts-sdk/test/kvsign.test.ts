import { create, toBinary } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { StreamRequestSchema } from "../src/gen/kvinstance/v1/instance_pb.js";
import { KvSigner, domainText, sameDomain } from "../src/kv/sign.js";
import { hex, unhex, vector } from "./support/vectors.js";

interface Case { name: string; chain_id: number; verifying_contract: string; instance: string; method: string; body_hash: string; body: string; signed_at: number; signature: string }
const relay = vector<{ key: string; cases: Case[] }>("testdata/conformance/relay.json");
const drop = relay.cases.find((c) => c.name === "kv-drop-stream")!;
const key = unhex(relay.key.slice(2));
const domain = { chainId: BigInt(drop.chain_id), verifyingContract: drop.verifying_contract };

describe("KvSigner", () => {
  it("sets relay.json's kv-drop-stream entries for the bytes it is given", () => {
    const body = toBinary(StreamRequestSchema, create(StreamRequestSchema, { stream: unhex("00112233445566778899aabbccddeeff") }));
    expect("0x" + hex(body)).toBe(drop.body); // the bytes connect sends: no map field, fields in order
    const s = new KvSigner(key, domain, drop.instance, () => drop.signed_at * 1000 + 999);
    const { headers, signedAt } = s.sign(drop.method, body);
    expect(signedAt).toBe(BigInt(drop.signed_at));
    expect(headers).toEqual({
      "x-0g-signature": drop.signature,
      "x-0g-signed-at": String(drop.signed_at),
      "x-0g-body-sha256": drop.body_hash,
      "x-0g-instance": drop.instance.toLowerCase(),
    });
  });

  it("hashes an empty first message as the empty string", () => {
    const s = new KvSigner(key, domain, drop.instance, () => 0);
    expect(s.sign("/kvinstance.v1.Instance/Status", new Uint8Array()).headers["x-0g-body-sha256"]).toBe(
      "0xe3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    );
  });

  it("corrects its clock from a refusal's date, and says whether signedAt moved", () => {
    let now = 1_000_000_000_000;
    const s = new KvSigner(key, domain, drop.instance, () => now);
    const first = s.sign("/m", new Uint8Array()).signedAt;
    expect(first).toBe(1_000_000_000n);
    const ahead = new Date(now + 600_000).toUTCString();
    expect(s.correct(ahead, first)).toBe(true);
    expect(s.sign("/m", new Uint8Array()).signedAt).toBe(1_000_000_600n);
    now += 1_000; // the clock runs on from the corrected skew
    expect(s.sign("/m", new Uint8Array()).signedAt).toBe(1_000_000_601n);
    // A date that changes nothing, and one that does not parse, give no new signedAt.
    expect(s.correct(new Date(now + 600_000).toUTCString(), 1_000_000_601n)).toBe(false);
    expect(s.correct("not a date", 1n)).toBe(false);
    // A date repeated (a proxy's and the instance's) is read by its first value.
    const repeated = new Date(now + 1_200_000).toUTCString();
    expect(s.correct(`${repeated}, ${new Date(now).toUTCString()}`, 0n)).toBe(true);
    expect(s.sign("/m", new Uint8Array()).signedAt).toBe(BigInt(Math.floor(Date.parse(repeated) / 1000)));
    expect(s.correct(null, 1n)).toBe(false);
  });
});

describe("an instance's x-0g-domain", () => {
  it("is compared by chain id and address, whatever the address's case", () => {
    expect(domainText(domain)).toBe(`16602:${drop.verifying_contract}`);
    expect(sameDomain(`16602:${drop.verifying_contract.toLowerCase()}`, domain)).toBe(true);
    expect(sameDomain(`16602:${drop.verifying_contract.toUpperCase().replace("0X", "0x")}`, domain)).toBe(true);
    expect(sameDomain(`16601:${drop.verifying_contract}`, domain)).toBe(false);
    expect(sameDomain("16602:0x0000000000000000000000000000000000000001", domain)).toBe(false);
    expect(sameDomain("garbage", domain)).toBe(false);
  });
});
