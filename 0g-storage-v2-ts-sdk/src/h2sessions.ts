import type * as http2 from "node:http2";
import { Http2SessionManager } from "@connectrpc/connect-node";

// GuardedSessionManager is connect's HTTP/2 session manager whose every
// session keeps a no-op 'error' listener for its whole life.
//
// A ping's timeout destroys a session at once but the session emits its
// error only when its socket has closed, a few ticks later. A close (abort)
// or a new call in between moves the manager off that session and removes
// its 'error' listener, and abort adds its own no-op listener only to a
// session not yet destroyed. The late error then has no listener and ends
// the process. Every stream on the session already failed with that error,
// so swallowing it loses nothing.
export class GuardedSessionManager extends Http2SessionManager {
  private readonly guarded = new WeakSet<http2.Http2Session>();

  override async request(...args: Parameters<Http2SessionManager["request"]>): Promise<http2.ClientHttp2Stream> {
    const stream = await super.request(...args);
    const s = stream.session;
    if (s && !this.guarded.has(s)) {
      this.guarded.add(s);
      s.on("error", () => {});
    }
    return stream;
  }
}
