import { create, toBinary, type MessageInitShape, type MessageShape } from "@bufbuild/protobuf";
import { Code, ConnectError, type HandlerContext } from "@connectrpc/connect";
import { Outcome } from "../../src/gen/kv/v1/kv_pb.js";
import { CommitEventSchema, CommitPartSchema, CommitReplySchema, type CommitHeader } from "../../src/gen/kvinstance/v1/instance_pb.js";
import { RefusalSchema, type RefusalReason } from "../../src/gen/layout/v1/layout_pb.js";
import type { Admitted, FakeGate } from "./kvgate.js";
import type { FakeStore } from "./kvstore.js";

// Script is what a fake instance does with the next Commit that writes,
// instead of deciding it: answer an outcome (a refusal's reason with it),
// commit and answer unknown (a resolve then finds the commit), or break the
// call after its uploaded event; or decide it as usual.
export type Script = { outcome: Outcome; reason?: RefusalReason } | { unknown: true } | { breakAfterUploaded: true } | { pass: true };

// CommitHost is the fake instance a Commit runs in: its gate, its store,
// the headers its Commits sent, its script and its records' outcomes.
export interface CommitHost {
  admit(method: string, ctx: HandlerContext, first: Uint8Array): Admitted;
  gate: FakeGate;
  store: FakeStore;
  headers: CommitHeader[];
  script: Script[];
  records: Map<bigint, MessageInitShape<typeof CommitReplySchema>>;
  // A Commit waits for it before the gate answers, as an instance slow to
  // refuse would, while the client sends on.
  holdCommit?: Promise<void> | undefined;
}

// fakeCommit serves a Commit as the instance does (transactional-kv-design.md
// §3.1): the header through the gate, the writes and their data to the end
// part, then, unless it wrote nothing, an uploaded event, the ack and the
// reply; a header naming a record is a resolve, answered from the record. A
// read-level key's Commit is refused at its first write or its resolve
// (kv-remote-access-design.md §5.3).
export async function* fakeCommit(f: CommitHost, reqs: AsyncIterable<MessageShape<typeof CommitPartSchema>>, ctx: HandlerContext): AsyncGenerator<MessageInitShape<typeof CommitEventSchema>> {
  const it = reqs[Symbol.asyncIterator]();
  const first = (await it.next()).value as MessageShape<typeof CommitPartSchema> | undefined;
  if (first?.part.case !== "header") throw new ConnectError("no header", Code.InvalidArgument);
  if (f.holdCommit) await f.holdCommit;
  const { level, signer } = f.admit("Commit", ctx, toBinary(CommitPartSchema, first));
  const h = first.part.value;
  // A guarded instance takes a header only with its 16-byte salt (§4.2),
  // before the Commit takes any slot; an open one ignores it.
  if (signer !== undefined && h.salt.length !== 16) throw new ConnectError(`the Commit header's salt must be 16 bytes, got ${h.salt.length}`, Code.InvalidArgument);
  f.headers.push(h);
  const readOnly = () => f.gate.refuse(Code.PermissionDenied, "key level read does not allow a Commit that writes or resolves; it needs write");
  if (h.record !== 0n) {
    if (level === "read") throw readOnly();
    return yield reply(f.records.get(h.record) ?? { unknown: true });
  }
  const writes: { stream: Uint8Array; key: Uint8Array; value: Uint8Array | undefined; size: bigint; got: Uint8Array[] }[] = [];
  for (;;) {
    const p = (await it.next()).value as MessageShape<typeof CommitPartSchema> | undefined;
    if (!p) throw new ConnectError("the Commit ended before its end part", Code.Canceled);
    if (p.part.case === "end") break;
    if (p.part.case === "write") {
      if (level === "read") throw readOnly();
      const w = p.part.value;
      writes.push({ stream: w.stream, key: w.key, value: w.delete ? undefined : new Uint8Array(), size: w.size, got: [] });
    } else if (p.part.case === "data") writes.at(-1)!.got.push(p.part.value);
  }
  for (const w of writes) if (w.value) w.value = Buffer.concat(w.got);
  const next = f.script.shift();
  const script = next && "pass" in next ? undefined : next;
  if (writes.length === 0 && !script) return yield reply({ outcome: Outcome.COMMITTED, commit: h.snapshot });
  const record = BigInt(f.records.size + 1);
  f.records.set(record, { unknown: true });
  yield { event: { case: "uploaded", value: { record, declaration: new Uint8Array([7]) } } };
  if (script && "breakAfterUploaded" in script) throw new ConnectError("the instance went away", Code.Unavailable);
  const ack = (await it.next()).value as MessageShape<typeof CommitPartSchema> | undefined;
  if (ack?.part.case !== "ack" || ack.part.value.record !== record) throw new ConnectError("no ack", Code.Canceled);
  const out = decide(f.store, h, writes, script);
  f.records.set(record, out);
  yield reply(script && "unknown" in script ? { unknown: true, record } : out);
}

function decide(store: FakeStore, h: CommitHeader, writes: { stream: Uint8Array; key: Uint8Array; value: Uint8Array | undefined }[], script: Script | undefined): MessageInitShape<typeof CommitReplySchema> {
  if (script && "outcome" in script) {
    return { outcome: script.outcome, detail: "scripted", ...(script.reason !== undefined && { refusal: create(RefusalSchema, { reason: script.reason }) }) };
  }
  if (h.snapshot > store.last) return { outcome: Outcome.NEW_SEQUENCER };
  const c = store.conflict(h.snapshot, h.reads);
  if (c) return { outcome: Outcome.CONFLICT, conflictCommit: c.commit, conflictStream: c.stream, conflictKey: c.key };
  return { outcome: Outcome.COMMITTED, commit: store.write(writes) };
}

const reply = (r: MessageInitShape<typeof CommitReplySchema>): MessageInitShape<typeof CommitEventSchema> =>
  ({ event: { case: "reply", value: create(CommitReplySchema, r) } });
