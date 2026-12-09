import type { Cooldown } from "./cooldown.js";
import type { LayoutApi, Placement } from "./layout.js";
import type { NodeTransport } from "./transport.js";
import type { Tuning } from "./tuning.js";

// Env is what the flows run on: the layout's calls and its cached
// placement, the node transport, the reads' cooldown, and the tuning.
export interface Env {
  layout: LayoutApi;
  placement: Placement;
  transport: NodeTransport;
  cooldown: Cooldown;
  tuning: Tuning;
}
