import { connect, createServer, type AddressInfo, type Server, type Socket } from "node:net";

// Proxy forwards TCP to a target until froze is set; from then on it passes
// no byte either way and closes neither socket, as a connection whose peer
// went silent.
export class Proxy {
  froze = false;
  private readonly sockets: Socket[] = [];
  private readonly server: Server;
  private constructor(target: string) {
    const at = target.lastIndexOf(":");
    this.server = createServer((client) => {
      const upstream = connect(Number(target.slice(at + 1)), target.slice(0, at));
      this.sockets.push(client, upstream);
      for (const [from, to] of [[client, upstream], [upstream, client]] as const) {
        from.on("data", (b) => { if (!this.froze) to.write(b); });
        from.on("error", () => {});
      }
    });
  }

  static async start(target: string): Promise<Proxy> {
    const p = new Proxy(target);
    await new Promise<void>((r) => p.server.listen(0, "127.0.0.1", r));
    return p;
  }

  get endpoint(): string { return `127.0.0.1:${(this.server.address() as AddressInfo).port}`; }
  close(): Promise<void> {
    for (const s of this.sockets) s.destroy();
    return new Promise((r) => this.server.close(() => r()));
  }
}
