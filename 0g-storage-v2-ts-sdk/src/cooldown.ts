import { isUnanswered } from "./errors.js";
import { nodeKey, type NodeRef } from "./layout.js";

// WriteCooldown remembers the nodes chunks gave up on, unanswered after
// their retries and retry window: for ms after, a chunk whose position's
// chain holds such a node re-tokens at once, once (uploadChunk). A write the
// node answers, however, forgets it, and so does a layout that no longer
// names it. One unanswered write puts no node here. At 0 ms it is off.
export class WriteCooldown {
  private readonly cooling = new Map<string, number>();

  constructor(private readonly ms: number) {}

  // note records how a write of node ended: err undefined for an answer.
  // Answered, whatever the answer, the node leaves the cooldown; one
  // unanswered changes nothing.
  note(node: NodeRef, err: unknown): void {
    if (err !== undefined && isUnanswered(err)) return;
    this.cooling.delete(nodeKey(node));
  }

  // gaveUp puts node in the cooldown: a chunk gave up on it unanswered.
  gaveUp(node: NodeRef): void {
    if (this.ms > 0) this.cooling.set(nodeKey(node), Date.now());
  }

  // cooled is the first of replicas a chunk gave up on within ms, if any;
  // an older giving up is dropped.
  cooled(replicas: readonly NodeRef[]): NodeRef | undefined {
    for (const node of replicas) {
      const key = nodeKey(node);
      const at = this.cooling.get(key);
      if (at !== undefined && Date.now() - at < this.ms) return node;
      this.cooling.delete(key);
    }
    return undefined;
  }

  prune(keep: readonly NodeRef[]): void {
    const named = new Set(keep.map(nodeKey));
    for (const key of this.cooling.keys()) if (!named.has(key)) this.cooling.delete(key);
  }
}
