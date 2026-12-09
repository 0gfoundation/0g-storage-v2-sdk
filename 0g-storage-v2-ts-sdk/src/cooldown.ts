import { isUnanswered } from "./errors.js";
import { nodeKey, type NodeRef } from "./layout.js";

// Cooldown remembers the nodes reads could not reach: for ms after, reads ask
// such a node after the other replicas, never skipping it. A read the node
// answers forgets it, and so does a layout that no longer names it.
export class Cooldown {
  private readonly unreachable = new Map<string, number>();

  constructor(private readonly ms: number) {}

  // note records how a read of node ended: err undefined for an answer.
  note(node: NodeRef, err: unknown): void {
    if (err !== undefined && isUnanswered(err)) this.unreachable.set(nodeKey(node), Date.now());
    else this.unreachable.delete(nodeKey(node));
  }

  // reachableFirst reorders order, indices into replicas, putting the nodes
  // found unreachable within ms after the others, each group in its order.
  reachableFirst(replicas: readonly NodeRef[], order: readonly number[]): number[] {
    const near: number[] = [];
    const far: number[] = [];
    for (const i of order) {
      const key = nodeKey(replicas[i]!);
      const at = this.unreachable.get(key);
      if (at !== undefined && Date.now() - at < this.ms) {
        far.push(i);
        continue;
      }
      this.unreachable.delete(key);
      near.push(i);
    }
    return [...near, ...far];
  }

  prune(keep: readonly NodeRef[]): void {
    const named = new Set(keep.map(nodeKey));
    for (const key of this.unreachable.keys()) if (!named.has(key)) this.unreachable.delete(key);
  }
}
