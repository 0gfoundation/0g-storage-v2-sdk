import type { Response } from "undici";
import type { DownloadOptions, Sink } from "./download.js";
import { RelayerError, StorageError, isRelayerTransient } from "./errors.js";
import { RelayedDownload, noSuchFile, type Streams } from "./relayeddownload.js";
import type { HotTicket, RelayerClient } from "./relayer.js";
import type { Tuning } from "./tuning.js";

// FREE_PATH is what a hot download that cannot be made says of the free
// path: the user chose to pay for speed, so nothing is tried in its place.
const FREE_PATH = "without hot, the relayer serves the same file free, at its capped rate";

// downloadHot writes the file with dataHash to sink as hot nodes serve it
// (hot-storage-design.md §11.2), on tickets the relayer signs for the user
// key, each byte served billed to the key's account: each chunk
// checked by the node against its leaf, and the whole checked against
// dataHash as it goes, as a relayed download is. sized, when given, sees
// the file's size, which the first ticket names, before any byte is asked
// for, and may refuse it by throwing. A stream the node cuts resumes where
// it was cut, against the first answer's ETag; a node that fails is left
// for the next in rank (§3.5). A download that cannot be made (a 402 for
// the user's standing, no hot node left to try, or hotProviders nodes
// failing it) throws naming why and the free path, with the status and
// reason of its cause, so a 402 is an InsufficientBalanceError. Bytes reach
// sink before the whole file is checked: to a path, the caller writes
// beside it and renames once this succeeds.
export async function downloadHot(r: RelayerClient, dataHash: Uint8Array, sink: Sink, t: Tuning, opts: DownloadOptions = {}, sized?: (size: bigint) => void): Promise<void> {
  const first = await ticket(r, dataHash, [], opts.signal);
  sized?.(first.fileSize);
  await new RelayedDownload(new HotTickets(r, dataHash, t, first), "the hot nodes", dataHash, sink, t, opts, first.fileSize, first.chunkSize).run();
}

// ticket asks for a ticket to the file with dataHash from the hot node of a
// provider not in avoid: a 404 is a NoSuchFileError, and a refusal for the
// user's standing (402) or for want of a hot node (NO_HOT_NODE) names the
// free path.
async function ticket(r: RelayerClient, dataHash: Uint8Array, avoid: bigint[], signal?: AbortSignal): Promise<HotTicket> {
  try {
    return await r.hotTicket(dataHash, avoid, signal);
  } catch (e) {
    if (e instanceof RelayerError && (e.status === 402 || e.answer.reason === "NO_HOT_NODE")) throw unavailable("no hot download", e);
    throw noSuchFile(e, dataHash);
  }
}

// unavailable is a hot download that cannot be made, for why, naming the
// free path. A relayer's or node's refusal keeps its status, answer and
// reason, so publicError throws it as the class it would throw the cause.
function unavailable(why: string, cause: unknown): Error {
  const message = `${why}: ${cause instanceof Error ? cause.message : String(cause)}; ${FREE_PATH}`;
  if (cause instanceof RelayerError) return new RelayerError(cause.status, { ...cause.answer, message }, cause.retryAfterMs, cause.date, { cause });
  return new StorageError(message, { cause });
}

// HotTickets are a hot download's streams: each from the node of the
// ticket it holds; the bytes that ticket has brought; and the providers
// whose nodes failed the download.
class HotTickets implements Streams {
  private got = 0n;
  private readonly avoid: bigint[] = [];

  constructor(
    private readonly r: RelayerClient,
    private readonly dataHash: Uint8Array,
    private readonly t: Tuning,
    private ticket: HotTicket,
  ) {}

  open(from: bigint, etag: string | undefined, signal: AbortSignal): Promise<Response> {
    return this.r.hotStream(this.ticket.url, from, etag, signal);
  }

  // failed decides what follows a failed stream (§3.5). A stream the node
  // cut, having brought bytes, resumes against the same URL at once. A node
  // that cut one before a byte, answered nothing, refused the ticket (401)
  // or answered what may pass later (a 503, say) is left: the download
  // resumes on a new ticket for the next node in rank, which avoids every
  // provider that failed it, until hotProviders have. A ticket refused as
  // expired once it brought bytes, or once the signing clock (the
  // relayer's, as best known) has passed its expiry, is renewed for the
  // same node, which is not counted as failing; so is one refused as spent
  // (416 TICKET_EXHAUSTED) once it brought bytes, as streams of one ticket
  // share its cap (D21). A fresh ticket refused as spent, before it
  // brought a byte, is the node's failure and left as above. The download
  // fails on any other refusal (a 404, say); on a node's answer other than
  // the one asked for (a status other than 200 or 206, another length,
  // another ETag on a resume, or a body past its range); on the sink's own
  // error; on a stream cut with no ETag to resume against (the caller's
  // check, before it asks here); once hotProviders have failed it (naming
  // the free path); when the relayer refuses the new ticket; and when the
  // new ticket names another file or chunk size (a malformed answer).
  async failed(err: unknown, cut: boolean, got: bigint, signal?: AbortSignal): Promise<void> {
    this.got += got;
    if (cut && got > 0n) return;
    const refused = err instanceof RelayerError && (isRelayerTransient(err) || err.status === 401 || err.answer.reason === "TICKET_EXHAUSTED");
    if (!cut && !refused) throw err;
    const expired = refused && err.answer.reason === "TICKET_EXPIRED" && (this.got > 0n || this.r.clock() >= this.ticket.expiresAt.getTime());
    const spent = refused && err.answer.reason === "TICKET_EXHAUSTED" && this.got > 0n;
    if (!expired && !spent) {
      this.avoid.push(this.ticket.providerId);
      if (this.avoid.length >= this.t.hotProviders) throw unavailable(`hot nodes tried: ${this.avoid.length}, the last failing`, err);
    }
    const next = await ticket(this.r, this.dataHash, this.avoid, signal);
    if (next.fileSize !== this.ticket.fileSize || next.chunkSize !== this.ticket.chunkSize) {
      throw new StorageError(`the relayer's answer is malformed: a new ticket names a ${next.fileSize}-byte file of ${next.chunkSize}-byte chunks, ` +
        `the first a ${this.ticket.fileSize}-byte file of ${this.ticket.chunkSize}-byte chunks`);
    }
    this.ticket = next;
    this.got = 0n;
  }
}
