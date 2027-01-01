import type { Response } from "undici";
import type { DownloadOptions, Sink } from "./sink.js";
import { RelayerError, StorageError, isRelayerTransient } from "./errors.js";
import { RelayedDownload, noSuchFile, type Sources } from "./relayeddownload.js";
import type { HotAsk, HotTicket, RelayerClient } from "./relayer.js";
import { sleep } from "./retry.js";
import type { Tuning } from "./tuning.js";

// downloadHot writes the file with dataHash to sink as hot nodes serve it
// (hot-storage-design.md §11.2), on tickets the layout signs, asked for
// with access (the grant, owner and object list every ask carries), each
// ask signed with the client's key when it has one and anonymous otherwise
// (private-reads-design.md §12.1), each byte served billed to the file's
// account or the key's: each chunk
// checked by the node against its leaf, and the whole checked against
// dataHash as it goes, as a relayed download is. sized, when given, sees
// the file's size, which the first ticket names, before any byte is asked
// for, and may refuse it by throwing. A download the node cuts resumes where
// it was cut, against the first answer's ETag; a node that fails is left
// for the next in rank (§3.5). A download that cannot be made (a 402 for
// the user's standing, no hot node left to try, or hotProviders nodes
// failing it) throws naming why, with the status and reason of its cause,
// so a 402 is an InsufficientBalanceError; there is no other path to try.
// Bytes reach sink before the whole file is checked: to a path, the caller
// writes beside it and renames once this succeeds.
export async function downloadHot(r: RelayerClient, dataHash: Uint8Array, sink: Sink, t: Tuning, opts: DownloadOptions = {}, sized?: (size: bigint) => void,
  access: Access = {}): Promise<void> {
  const first = await ticket(r, dataHash, { ...access, avoid: [] }, t, opts.signal);
  sized?.(first.fileSize);
  await new RelayedDownload(new HotTickets(r, dataHash, t, access, first), "the hot nodes", dataHash, sink, t, opts, first.fileSize, first.chunkSize).run();
}

// Access is what every ticket ask of one download carries beside its avoid.
export type Access = Omit<HotAsk, "avoid">;

// ticket asks for a ticket to the file with dataHash from the hot node of a
// provider not in ask.avoid: a 404 is a NoSuchFileError; a 501, a deployment
// that runs no hot storage (private-reads-design.md §9.5), serves no
// downloads; an owner or a payer who cannot pay (402 OWNER_CANNOT_PAY) is thrown as it
// came, for publicError to make an OwnerCannotPayError; a grant refused
// READ_GRANT_INVALID names the deployment's grant_max_secs among the causes;
// and a refusal for the user's standing (any other 402) or for want of a hot
// node (NO_HOT_NODE) says no hot download can be made. NO_HOT_NODE to an ask
// that avoids no provider (a first ticket, or one renewed for the same node)
// is asked again, backing off, at least its Retry-After, until hotWaitMs
// ends (§12.1); to one avoiding a provider it is final: the relayer has no
// node left to offer. No error names the grant, which opens the file.
async function ticket(r: RelayerClient, dataHash: Uint8Array, ask: HotAsk, t: Tuning, signal?: AbortSignal): Promise<HotTicket> {
  const deadline = Date.now() + t.hotWaitMs;
  let backoff = t.controlPlaneBackoffMs;
  for (;;) {
    try {
      return await r.hotTicket(dataHash, ask, signal);
    } catch (e) {
      const waits = ask.avoid.length === 0 && e instanceof RelayerError && e.answer.reason === "NO_HOT_NODE";
      const pause = waits ? Math.max(backoff, e.retryAfterMs) : Infinity;
      if (Date.now() + pause > deadline) throw ticketError(e, dataHash);
      await sleep(pause, signal);
      backoff = Math.min(2 * backoff, t.controlPlaneMaxBackoffMs);
    }
  }
}

// ticketError is the error a failed ticket ask throws, as ticket says.
function ticketError(e: unknown, dataHash: Uint8Array): unknown {
  if (!(e instanceof RelayerError)) return e;
  if (e.status === 501) return unavailable("this deployment serves no downloads", e);
  if (e.answer.reason === "OWNER_CANNOT_PAY") return e;
  if (e.answer.reason === "READ_GRANT_INVALID") {
    return unavailable("the grant is not this file's, is malformed, or lasts longer than the deployment's [read] grant_max_secs", e);
  }
  if (e.status === 402 || e.answer.reason === "NO_HOT_NODE") return unavailable("no hot download", e);
  return noSuchFile(e, dataHash);
}

// unavailable is a hot download that cannot be made, for why. A relayer's
// or node's refusal keeps its status, answer and reason, so publicError
// throws it as the class it would throw the cause.
function unavailable(why: string, cause: unknown): Error {
  const message = `${why}: ${cause instanceof Error ? cause.message : String(cause)}`;
  if (cause instanceof RelayerError) return new RelayerError(cause.status, { ...cause.answer, message }, cause.retryAfterMs, cause.date, { cause });
  return new StorageError(message, { cause });
}

// HotTickets are a hot download's sources: each the node of the ticket it
// holds; the bytes that ticket has brought; the providers whose nodes
// failed the download, each once, the failures counted toward
// hotProviders, and whether each provider's last failure was down (no
// answer); and since when, and how often, the download has waited out a
// down node the relayer named again, or a node's 429 on the ticket; and
// what each renewal asks with beside them.
class HotTickets implements Sources {
  private got = 0n;
  private readonly avoid: bigint[] = [];
  private failures = 0;
  private readonly down = new Map<bigint, boolean>();
  private waitSince: number | undefined;
  private waits = 0;
  private busySince: number | undefined;
  private busy = 0;

  constructor(
    private readonly r: RelayerClient,
    private readonly dataHash: Uint8Array,
    private readonly t: Tuning,
    private readonly access: Access,
    private ticket: HotTicket,
  ) {}

  open(from: bigint, etag: string | undefined, signal: AbortSignal): Promise<Response> {
    return this.r.hotStream(this.ticket.url, from, etag, signal);
  }

  // failed decides what follows a failed request (§3.5). A download the
  // node cut, having brought bytes, resumes against the same URL at once. A
  // node that cut one before a byte, answered nothing, refused the ticket (401)
  // or answered what may pass later (a 503, say) is left: the download
  // resumes on a new ticket for the next node in rank, which avoids every
  // provider that failed it, until hotProviders failures are counted. A
  // node that answered a refusal is live, and counts each time the relayer
  // names it again, so a download against a node that answers takes at
  // most that many tickets. A new ticket naming a provider the download
  // asked to avoid means the layout ignored avoid, as for an outside reader
  // (private-reads-design.md §8.1, §12.1): while that node is down, giving
  // no answer, as it was when first left, its failures are not counted; the
  // download backs off, at least the last Retry-After, from
  // controlPlaneBackoffMs doubling to controlPlaneMaxBackoffMs, and asks
  // again, until another provider is named or hotWaitMs passes since the
  // first such wait; bytes from the ticket's node end the wait. A node's
  // 429, the reader at its download cap, is waited out for its Retry-After,
  // or the backoff if longer, and the same ticket asked again until
  // hotWaitMs passes since the first 429 in a row; then it counts as that
  // node's failure. A ticket refused as expired once it brought bytes, or
  // once the signing clock (the relayer's, as best known) has passed its
  // expiry, is renewed for the same node, which is not counted as failing;
  // so is one refused as spent (416 TICKET_EXHAUSTED) once it brought
  // bytes, as downloads on one ticket share its cap (D21). A fresh ticket
  // refused as spent, before it brought a byte, is the node's failure and
  // left as above. The download
  // fails on any other refusal (a 404, say); on a node's answer other than
  // the one asked for (a status other than 200 or 206, another length,
  // another ETag on a resume, or a body past its range); on the sink's own
  // error; on a download cut with no ETag to resume against (the caller's
  // check, before it asks here); once hotProviders failures are counted;
  // when the relayer refuses the new ticket; and when the new ticket names
  // another file or chunk size (a malformed answer).
  async failed(err: unknown, cut: boolean, got: bigint, signal?: AbortSignal): Promise<void> {
    this.got += got;
    if (got > 0n) this.waitSince = this.busySince = undefined;
    if (cut && got > 0n) return;
    const refused = err instanceof RelayerError && (isRelayerTransient(err) || err.status === 401 || err.answer.reason === "TICKET_EXHAUSTED");
    if (!cut && !refused) throw err;
    if (refused && err.status === 429) {
      // The node holds the reader at its download cap (§9.1): the same
      // ticket is asked again after the answer's Retry-After until the hot
      // wait ends, and then counts as the node's failure.
      if (this.busySince === undefined) {
        this.busySince = Date.now();
        this.busy = 0;
      }
      const pause = Math.max(this.backoff(this.busy), err.retryAfterMs);
      if (Date.now() - this.busySince + pause <= this.t.hotWaitMs) {
        this.busy++;
        return sleep(pause, signal);
      }
    }
    this.busySince = undefined;
    const expired = refused && err.answer.reason === "TICKET_EXPIRED" && (this.got > 0n || this.r.clock() >= this.ticket.expiresAt.getTime());
    const spent = refused && err.answer.reason === "TICKET_EXHAUSTED" && this.got > 0n;
    if (!expired && !spent) {
      const p = this.ticket.providerId;
      // Cut before a byte (one that brought bytes resumed above), or no answer.
      const down = cut || (err instanceof RelayerError && err.status === 0);
      if (down && this.down.get(p) && this.avoid.includes(p)) {
        // The relayer named a node again that the download asked to avoid,
        // as the layout does for an outside reader until the node's
        // live_secs pass; while it answers nothing it is not counted.
        if (this.waitSince === undefined) {
          this.waitSince = Date.now();
          this.waits = 0;
        }
        const pause = Math.max(this.backoff(this.waits), err instanceof RelayerError ? err.retryAfterMs : 0);
        if (Date.now() - this.waitSince + pause > this.t.hotWaitMs) {
          throw unavailable(`hot node ${p} named again past the ${this.t.hotWaitMs} ms hot wait, the last failing`, err);
        }
        this.waits++;
        await sleep(pause, signal);
      } else {
        this.waitSince = undefined;
        this.down.set(p, down);
        if (!this.avoid.includes(p)) this.avoid.push(p);
        if (++this.failures >= this.t.hotProviders) throw unavailable(`hot node failures: ${this.failures}, the last`, err);
      }
    }
    const next = await ticket(this.r, this.dataHash, { ...this.access, avoid: [...this.avoid] }, this.t, signal);
    if (next.fileSize !== this.ticket.fileSize || next.chunkSize !== this.ticket.chunkSize) {
      throw new StorageError(`the relayer's answer is malformed: a new ticket names a ${next.fileSize}-byte file of ${next.chunkSize}-byte chunks, ` +
        `the first a ${this.ticket.fileSize}-byte file of ${this.ticket.chunkSize}-byte chunks`);
    }
    this.ticket = next;
    this.got = 0n;
  }

  // backoff is the n-th pause of a wait: controlPlaneBackoffMs doubled n
  // times, at most controlPlaneMaxBackoffMs.
  private backoff(n: number): number {
    return Math.min(this.t.controlPlaneBackoffMs * 2 ** Math.min(n, 30), this.t.controlPlaneMaxBackoffMs);
  }
}
