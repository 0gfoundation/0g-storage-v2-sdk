import { TypedDataEncoder, concat, id, keccak256, toBeHex, toUtf8Bytes } from "ethers";
import { describe, expect, it } from "vitest";
import { UsageError } from "../src/errors.js";
import { agree, digest, parsePayer, payerText, separator, sign, structHash, typedData, type Domain, type Statement } from "../src/relayauth.js";
import { recoverSigner } from "./support/sigs.js";
import { hex, unhex, vector } from "./support/vectors.js";

interface RelayCase {
  name: string;
  chain_id: number;
  verifying_contract: string;
  kind: Statement["kind"];
  owner?: string;
  label?: string;
  data_hash: string;
  paid_by?: string;
  file_size: number | bigint;
  signed_at: number | bigint;
  expires_at?: number | bigint;
  grantee?: string;
  daily_byte_cap?: number | bigint;
  object?: boolean;
  separator: string;
  struct_hash: string;
  digest: string;
  signature: string;
  verdict: { ok: boolean; signer?: string };
}
// PayerCase is who pays for a public file as text, and what it reads as;
// ok false, text no publish takes.
interface PayerCase {
  name: string;
  text: string;
  ok: boolean;
  account: string;
  signed_at: number;
  signature: string;
}
const relay = vector<{ key: string; signer: string; cases: RelayCase[]; payers: PayerCase[] }>("testdata/conformance/relay.json");

const unhex0x = (s: string) => unhex(s.replace(/^0x/, ""));
const domainOf = (c: RelayCase): Domain => ({ chainId: BigInt(c.chain_id), verifyingContract: c.verifying_contract });
function statementOf(c: RelayCase): Statement {
  switch (c.kind) {
    case "Upload":
      return {
        kind: "Upload", owner: c.owner ?? "", label: unhex0x(c.label ?? ""),
        dataHash: unhex0x(c.data_hash), fileSize: BigInt(c.file_size), signedAt: BigInt(c.signed_at),
      };
    case "Delete":
      return { kind: "Delete", label: unhex0x(c.label ?? ""), dataHash: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at) };
    case "Standing":
    case "List":
    case "ListUploadGrants":
    case "ListLogReaders":
      return { kind: c.kind, signedAt: BigInt(c.signed_at) };
    case "GrantUpload":
      return {
        kind: "GrantUpload", grantee: c.grantee ?? "", label: unhex0x(c.label ?? ""),
        dailyByteCap: BigInt(c.daily_byte_cap ?? 0), signedAt: BigInt(c.signed_at),
      };
    case "RevokeUpload":
      return { kind: "RevokeUpload", grantee: c.grantee ?? "", label: unhex0x(c.label ?? ""), signedAt: BigInt(c.signed_at) };
    case "ListUploads":
      return { kind: "ListUploads", label: unhex0x(c.label ?? ""), signedAt: BigInt(c.signed_at) };
    case "GrantLogReader":
    case "RevokeLogReader":
      return { kind: c.kind, reader: c.grantee ?? "", label: unhex0x(c.label ?? ""), signedAt: BigInt(c.signed_at) };
    case "Read":
      return { kind: "Read", dataHash: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at), expiresAt: BigInt(c.expires_at ?? 0) };
    case "ReadObject":
      return { kind: "ReadObject", objectId: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at), expiresAt: BigInt(c.expires_at ?? 0) };
    case "Publish":
    case "PublishObject":
      return { kind: c.kind, dataHash: unhex0x(c.data_hash), paidBy: c.paid_by ?? "", signedAt: BigInt(c.signed_at) };
    case "PayForDownloads":
      return { kind: c.kind, owner: c.owner ?? "", dataHash: unhex0x(c.data_hash), object: c.object ?? false, signedAt: BigInt(c.signed_at) };
    case "StopPaying":
      return { kind: c.kind, owner: c.owner ?? "", dataHash: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at) };
    default:
      return { kind: c.kind, dataHash: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at) };
  }
}

// The statements the vectors' key signed as they stand: every case
// recovering to it but the high-S twin, which it never signs.
const SIGNED = [
  "upload", "delete", "hot-download", "standing", "list", "empty-file", "widest-values",
  "publish", "publish-object", "publish-paid-by-owner", "publish-object-paid-by-account", "unpublish", "end-read-grants", "read", "read-object",
  "upload-own", "upload-owner", "upload-labelled", "upload-owner-labelled", "delete-labelled", "delete-unlabelled",
  "grant-upload", "revoke-upload", "list-upload-grants", "list-uploads",
  "grant-log-reader", "revoke-log-reader", "list-log-readers",
  "pay-for-downloads", "pay-for-downloads-object", "stop-paying",
];

describe("relay statements, against Go's vectors", () => {
  it("holds the cases Go's tests pin, and no KV call", () => {
    expect(relay.cases.map((c) => c.name)).toEqual(
      expect.arrayContaining([...SIGNED, "high-s", "recovery-id-27", "upload-verified-as-delete", "list-verified-as-standing", "pay-for-downloads-verified-as-object"]),
    );
    // A Delete names a label besides its data hash: it is crossed with no kind.
    expect(relay.cases.filter((c) => c.name.startsWith("delete-verified-as-"))).toEqual([]);
    expect(relay.cases.filter((c) => c.name.includes("kv-") || (c.kind as string) === "KVCall")).toEqual([]);
  });

  // A signature over one content statement, checked as another, recovers
  // someone else: every ordered pair of the seven kinds that name a data
  // hash alone (a grant's with its expiry).
  it("holds every cross pair of the seven content kinds", () => {
    const kinds = ["hot-download", "publish", "publish-object", "unpublish", "end-read-grants", "read", "read-object"];
    for (const a of kinds) {
      for (const b of kinds.filter((k) => k !== a)) {
        const c = relay.cases.find((x) => x.name === `${a}-verified-as-${b}`);
        expect(c, `${a}-verified-as-${b}`).toBeDefined();
        expect(recoverSigner(digest(domainOf(c!), statementOf(c!)), unhex0x(c!.signature))).not.toBe(relay.signer);
      }
    }
  });

  it.each(relay.cases.map((c) => [c.name, c] as const))("%s hashes as Go hashes it", (_name, c) => {
    expect("0x" + hex(separator(domainOf(c)))).toBe(c.separator);
    expect("0x" + hex(structHash(statementOf(c)))).toBe(c.struct_hash);
    expect("0x" + hex(digest(domainOf(c), statementOf(c)))).toBe(c.digest);
  });

  it.each(relay.cases.filter((c) => SIGNED.includes(c.name)).map((c) => [c.name, c] as const))("%s is signed to Go's bytes", (_name, c) => {
    expect("0x" + hex(sign(domainOf(c), statementOf(c), unhex0x(relay.key)))).toBe(c.signature);
  });

  it.each(relay.cases.map((c) => [c.name, c] as const))("%s reaches its verdict", (_name, c) => {
    const signer = recoverSigner(digest(domainOf(c), statementOf(c)), unhex0x(c.signature));
    expect(signer).toBe(c.verdict.ok ? c.verdict.signer : undefined);
  });
});

describe("an Upload and a Delete", () => {
  // LB-07: an Upload names its owner ("" for the signer's own account) and
  // its label, a Delete its label, each hashed as keccak256 of its bytes.
  it("hash their owner and label under the final types", () => {
    const h = new Uint8Array(32).fill(0x9f);
    const owner = "0193a8f0-6c1e-7a00-8000-00000000000a";
    const label = toUtf8Bytes("zg-kv");
    const upload = keccak256(concat([
      id("Upload(string owner,bytes label,bytes32 dataHash,uint64 fileSize,uint64 signedAt)"),
      keccak256(toUtf8Bytes(owner)), keccak256(label), h, toBeHex(7n, 32), toBeHex(1_800_000_000n, 32),
    ]));
    expect("0x" + hex(structHash({ kind: "Upload", owner, label, dataHash: h, fileSize: 7n, signedAt: 1_800_000_000n }))).toBe(upload);
    const del = keccak256(concat([id("Delete(bytes label,bytes32 dataHash,uint64 signedAt)"), keccak256(label), h, toBeHex(1_800_000_000n, 32)]));
    expect("0x" + hex(structHash({ kind: "Delete", label, dataHash: h, signedAt: 1_800_000_000n }))).toBe(del);
  });

  // TS-07: typedData is what a wallet signs for a statement: an Upload with
  // owner and label hashes to relay.json's digest.
  it("give a wallet the typed data of their digest", () => {
    const c = relay.cases.find((x) => x.name === "upload-owner-labelled")!;
    expect(TypedDataEncoder.hash(...typedData(domainOf(c), statementOf(c)))).toBe(c.digest);
  });

  // An absent owner is the signer's own account and an absent label none.
  it("read an absent owner and label as empty", () => {
    const c = relay.cases.find((x) => x.name === "upload-own")!;
    const own: Statement = { kind: "Upload", dataHash: unhex0x(c.data_hash), fileSize: 7n, signedAt: BigInt(c.signed_at) };
    expect("0x" + hex(digest(domainOf(c), own))).toBe(c.digest);
    const d = relay.cases.find((x) => x.name === "delete-unlabelled")!;
    expect("0x" + hex(digest(domainOf(d), { kind: "Delete", dataHash: unhex0x(d.data_hash), signedAt: BigInt(d.signed_at) }))).toBe(d.digest);
  });
});

describe("a HotDownload", () => {
  // A Delete's signature never recovers its signer as a HotDownload of the
  // same content and time.
  it("is hashed under its own type, never as a Delete", () => {
    const c = relay.cases.find((x) => x.name === "delete")!;
    const del = statementOf(c);
    const hot: Statement = { kind: "HotDownload", dataHash: unhex0x(c.data_hash), signedAt: BigInt(c.signed_at) };
    expect(hex(structHash(hot))).not.toBe(hex(structHash(del)));
    const sig = sign(domainOf(c), del, unhex0x(relay.key));
    expect(recoverSigner(digest(domainOf(c), hot), sig)).not.toBe(relay.signer);
    expect(recoverSigner(digest(domainOf(c), hot), sign(domainOf(c), hot, unhex0x(relay.key)))).toBe(relay.signer);
  });
});

describe("a Standing and a List", () => {
  // Neither names content: each hashes its type and signedAt alone, as Go's
  // relayauth does, so only the type hash tells the two apart.
  it("hashes keccak256(typeHash ‖ signedAt)", () => {
    for (const kind of ["Standing", "List"] as const) {
      const want = keccak256(concat([id(`${kind}(uint64 signedAt)`), toBeHex(1_762_002_700n, 32)]));
      expect("0x" + hex(structHash({ kind, signedAt: 1_762_002_700n }))).toBe(want);
    }
  });

  it("recovers its signer as itself alone, never as the other", () => {
    const d = domainOf(relay.cases.find((x) => x.name === "upload")!);
    const key = unhex0x(relay.key);
    const standing: Statement = { kind: "Standing", signedAt: 9n };
    const list: Statement = { kind: "List", signedAt: 9n };
    expect(recoverSigner(digest(d, standing), sign(d, standing, key))).toBe(relay.signer);
    expect(recoverSigner(digest(d, list), sign(d, list, key))).toBe(relay.signer);
    expect(recoverSigner(digest(d, standing), sign(d, list, key))).not.toBe(relay.signer);
    expect(recoverSigner(digest(d, list), sign(d, standing, key))).not.toBe(relay.signer);
  });
});

describe("sign", () => {
  it("puts V last, in {0, 1}, and recovers to the key's address", () => {
    const c = relay.cases.find((x) => x.name === "upload")!;
    const sig = sign(domainOf(c), statementOf(c), unhex0x(relay.key));
    expect(sig).toHaveLength(65);
    expect(sig[64]).toBeLessThanOrEqual(1);
    expect(recoverSigner(digest(domainOf(c), statementOf(c)), sig)).toBe(relay.signer);
  });
});

describe("the visibility statements", () => {
  // Each is keccak256 of its own type's hash, the data hash, a publish's
  // payer and signedAt, as Go's relayauth hashes it (private-reads-design.md
  // §8.4, paid-by-design.md §3).
  const PUBLISHES = ["Publish", "PublishObject"] as const;
  const PLAIN = ["Unpublish", "EndReadGrants"] as const;
  const h = new Uint8Array(32).fill(0x9f);
  const visibility = (kind: (typeof PUBLISHES)[number] | (typeof PLAIN)[number], signedAt: bigint): Statement =>
    kind === "Publish" || kind === "PublishObject" ? { kind, dataHash: h, paidBy: "", signedAt } : { kind, dataHash: h, signedAt };

  it("hashes keccak256(typeHash ‖ dataHash ‖ signedAt) under its own type", () => {
    for (const kind of PLAIN) {
      const want = keccak256(concat([id(`${kind}(bytes32 dataHash,uint64 signedAt)`), h, toBeHex(1_762_000_000n, 32)]));
      expect("0x" + hex(structHash({ kind, dataHash: h, signedAt: 1_762_000_000n }))).toBe(want);
    }
  });

  it("hashes a publish's payer, as keccak256 of its text, between the data hash and signedAt", () => {
    for (const kind of PUBLISHES) {
      for (const paidBy of ["", "owner", "0193a8f0-6c1e-7a00-8000-00000000000a"]) {
        const want = keccak256(concat([
          id(`${kind}(bytes32 dataHash,string paidBy,uint64 signedAt)`), h, keccak256(toUtf8Bytes(paidBy)), toBeHex(1_762_000_000n, 32),
        ]));
        expect("0x" + hex(structHash({ kind, dataHash: h, paidBy, signedAt: 1_762_000_000n }))).toBe(want);
      }
    }
  });

  it("recovers its signer as itself alone", () => {
    const d = domainOf(relay.cases.find((x) => x.name === "upload")!);
    const key = unhex0x(relay.key);
    const all: Statement[] = [...[...PUBLISHES, ...PLAIN].map((kind) => visibility(kind, 9n)), { kind: "Delete", dataHash: h, signedAt: 9n }];
    for (const s of all) {
      const sig = sign(d, s, key);
      for (const other of all) {
        const got = recoverSigner(digest(d, other), sig);
        if (other === s) expect(got).toBe(relay.signer);
        else expect(got).not.toBe(relay.signer);
      }
    }
  });
});

describe("the grant statements", () => {
  // A Read names a file's data hash, a ReadObject an object id; each binds
  // its expiry after signedAt (private-reads-design.md §6.1).
  const h = new Uint8Array(32).fill(0x9f);

  it("a grant statement hashes keccak256(typeHash ‖ hash ‖ signedAt ‖ expiresAt)", () => {
    const tail = [h, toBeHex(1_762_000_000n, 32), toBeHex(1_762_086_400n, 32)];
    const read = keccak256(concat([id("Read(bytes32 dataHash,uint64 signedAt,uint64 expiresAt)"), ...tail]));
    const object = keccak256(concat([id("ReadObject(bytes32 objectId,uint64 signedAt,uint64 expiresAt)"), ...tail]));
    expect("0x" + hex(structHash({ kind: "Read", dataHash: h, signedAt: 1_762_000_000n, expiresAt: 1_762_086_400n }))).toBe(read);
    expect("0x" + hex(structHash({ kind: "ReadObject", objectId: h, signedAt: 1_762_000_000n, expiresAt: 1_762_086_400n }))).toBe(object);
  });

  it("a Read is never a ReadObject", () => {
    const d = domainOf(relay.cases.find((x) => x.name === "upload")!);
    const key = unhex0x(relay.key);
    const read: Statement = { kind: "Read", dataHash: h, signedAt: 9n, expiresAt: 10n };
    const sig = sign(d, read, key);
    expect(recoverSigner(digest(d, read), sig)).toBe(relay.signer);
    expect(recoverSigner(digest(d, { kind: "ReadObject", objectId: h, signedAt: 9n, expiresAt: 10n }), sig)).not.toBe(relay.signer);
    expect(recoverSigner(digest(d, { kind: "Delete", dataHash: h, signedAt: 9n }), sig)).not.toBe(relay.signer);
  });
});

describe("the upload grant statements", () => {
  // GR-23: a GrantUpload names its grantee, label and daily cap, a
  // RevokeUpload its grantee and label, a ListUploadGrants its time alone;
  // the grantee and the label are hashed as keccak256 of their bytes.
  const grantee = "0193a8f0-6c1e-7a00-8000-00000000000b";
  const label = toUtf8Bytes("zg-kv");

  it("hash under the overview's types", () => {
    const at = toBeHex(1_800_000_000n, 32);
    const grant = keccak256(concat([
      id("GrantUpload(string grantee,bytes label,uint64 dailyByteCap,uint64 signedAt)"),
      keccak256(toUtf8Bytes(grantee)), keccak256(label), toBeHex(2_097_152n, 32), at,
    ]));
    expect("0x" + hex(structHash({ kind: "GrantUpload", grantee, label, dailyByteCap: 2_097_152n, signedAt: 1_800_000_000n }))).toBe(grant);
    const revoke = keccak256(concat([
      id("RevokeUpload(string grantee,bytes label,uint64 signedAt)"), keccak256(toUtf8Bytes(grantee)), keccak256(label), at,
    ]));
    expect("0x" + hex(structHash({ kind: "RevokeUpload", grantee, label, signedAt: 1_800_000_000n }))).toBe(revoke);
    const list = keccak256(concat([id("ListUploadGrants(uint64 signedAt)"), at]));
    expect("0x" + hex(structHash({ kind: "ListUploadGrants", signedAt: 1_800_000_000n }))).toBe(list);
  });

  // An absent label is none and an absent cap uncapped.
  it("read an absent label and cap as empty and 0", () => {
    const g = relay.cases.find((x) => x.name === "grant-upload")!;
    const d = domainOf(g);
    expect(hex(digest(d, { kind: "GrantUpload", grantee, signedAt: 9n })))
      .toBe(hex(digest(d, { kind: "GrantUpload", grantee, label: new Uint8Array(), dailyByteCap: 0n, signedAt: 9n })));
    expect(hex(digest(d, { kind: "RevokeUpload", grantee, signedAt: 9n })))
      .toBe(hex(digest(d, { kind: "RevokeUpload", grantee, label: new Uint8Array(), signedAt: 9n })));
  });

  it("a ListUploadGrants is never a List", () => {
    const d = domainOf(relay.cases.find((x) => x.name === "upload")!);
    const sig = sign(d, { kind: "ListUploadGrants", signedAt: 9n }, unhex0x(relay.key));
    expect(recoverSigner(digest(d, { kind: "List", signedAt: 9n }), sig)).not.toBe(relay.signer);
  });
});

describe("the ListUploads statement", () => {
  // LU-16: a ListUploads names its label and time alone; the label is
  // hashed as keccak256 of its bytes, and the case Go signed verifies here.
  it("signs ListUploads", () => {
    const label = toUtf8Bytes("zg-kv");
    const want = keccak256(concat([
      id("ListUploads(bytes label,uint64 signedAt)"), keccak256(label), toBeHex(1_800_000_000n, 32),
    ]));
    expect("0x" + hex(structHash({ kind: "ListUploads", label, signedAt: 1_800_000_000n }))).toBe(want);
    const c = relay.cases.find((x) => x.name === "list-uploads")!;
    const d = domainOf(c);
    const st: Statement = { kind: "ListUploads", label, signedAt: 1_800_000_000n };
    expect("0x" + hex(digest(d, st))).toBe(c.digest);
    const sig = sign(d, st, unhex0x(relay.key));
    expect(recoverSigner(digest(d, st), sig)).toBe(relay.signer);
    expect(recoverSigner(digest(d, { kind: "ListUploads", label: toUtf8Bytes("zg-kw"), signedAt: 1_800_000_000n }), sig))
      .not.toBe(relay.signer);
  });
});

describe("the log-reader statements", () => {
  // LG-04: a GrantLogReader and a RevokeLogReader name their reader and
  // label, a ListLogReaders its time alone; the reader and the label are
  // hashed as keccak256 of their bytes, and each case Go signed verifies here.
  const reader = "0193a8f0-6c1e-7a00-8000-00000000000b";
  const label = toUtf8Bytes("zg-kv");
  const at = 1_800_000_000n;

  it("hash under the spec's types", () => {
    for (const kind of ["GrantLogReader", "RevokeLogReader"] as const) {
      const want = keccak256(concat([
        id(`${kind}(string reader,bytes label,uint64 signedAt)`), keccak256(toUtf8Bytes(reader)), keccak256(label), toBeHex(at, 32),
      ]));
      expect("0x" + hex(structHash({ kind, reader, label, signedAt: at }))).toBe(want);
    }
    const list = keccak256(concat([id("ListLogReaders(uint64 signedAt)"), toBeHex(at, 32)]));
    expect("0x" + hex(structHash({ kind: "ListLogReaders", signedAt: at }))).toBe(list);
  });

  it.each([
    ["grant-log-reader", { kind: "GrantLogReader", reader, label, signedAt: at }],
    ["revoke-log-reader", { kind: "RevokeLogReader", reader, label, signedAt: at }],
    ["list-log-readers", { kind: "ListLogReaders", signedAt: at }],
  ] as const)("%s recovers its signer", (name, st: Statement) => {
    const c = relay.cases.find((x) => x.name === name)!;
    expect("0x" + hex(digest(domainOf(c), st))).toBe(c.digest);
    expect(recoverSigner(digest(domainOf(c), st), unhex0x(c.signature))).toBe(relay.signer);
  });

  it("a GrantLogReader is never a RevokeLogReader or an upload grant, nor a ListLogReaders a List", () => {
    const d = domainOf(relay.cases.find((x) => x.name === "upload")!);
    const key = unhex0x(relay.key);
    const sig = sign(d, { kind: "GrantLogReader", reader, label, signedAt: 9n }, key);
    expect(recoverSigner(digest(d, { kind: "RevokeLogReader", reader, label, signedAt: 9n }), sig)).not.toBe(relay.signer);
    expect(recoverSigner(digest(d, { kind: "RevokeUpload", grantee: reader, label, signedAt: 9n }), sig)).not.toBe(relay.signer);
    const list = sign(d, { kind: "ListLogReaders", signedAt: 9n }, key);
    for (const kind of ["List", "ListUploadGrants"] as const) {
      expect(recoverSigner(digest(d, { kind, signedAt: 9n }), list)).not.toBe(relay.signer);
    }
  });
});

describe("who pays for a public file, as text", () => {
  // The text an agreement is passed on as is one string: Go's CLI prints it
  // and an SDK takes it, and the other way round.
  it.each(relay.payers.map((p) => [p.name, p] as const))("%s reads as Go reads it, and writes back as it was", (_name, p) => {
    if (!p.ok) {
      expect(() => parsePayer(p.text)).toThrow(UsageError);
      return;
    }
    const got = parsePayer(p.text);
    expect({ account: got.account, signedAt: got.signedAt, signature: hex(got.signature) })
      .toEqual({ account: p.account, signedAt: BigInt(p.signed_at), signature: p.signature.replace(/^0x/, "") });
    expect(payerText(got)).toBe(p.text);
  });

  // An agreement is the payer's signature over the owner, the file and
  // whether it is the object: a whole one as Go makes it.
  it("agrees as Go agrees", () => {
    const c = relay.cases.find((x) => x.name === "pay-for-downloads")!;
    const p = relay.payers.find((x) => x.name === "agreement")!;
    const s = statementOf(c) as Statement & { kind: "PayForDownloads" };
    expect(payerText(agree(domainOf(c), p.account, s, unhex0x(relay.key)))).toBe(p.text);
  });
});
