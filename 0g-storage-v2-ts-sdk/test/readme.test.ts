import { readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { vector } from "./support/vectors.js";

// The README is pinned to the account model: a key registered with
// registerKey, balance() as the account's standing and the account's
// refusals; the allowance names a sponsorship's cap among its bounds.
describe("the README", () => {
  // Apps install the release they read about: the install line names the
  // package's own version, which ts-publish checks the release tag against.
  it("installs the package's own version", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    const pkg = JSON.parse(await readFile(fileURLToPath(new URL("../package.json", import.meta.url)), "utf8")) as { name: string; version: string };
    expect(guide).toContain(`npm install ${pkg.name}@${pkg.version}\n`);
  });

  // The signing check spells out the relay vector it uses, domain and all,
  // and links to no file of the private source repository, which a reader
  // on npm cannot open.
  it("spells out its signing vector, linking into no private file", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    const upload = vector<{ cases: { name: string; verifying_contract: string; digest: string; signature: string }[] }>("testdata/conformance/relay.json").cases.find((c) => c.name === "upload");
    expect(upload).toBeDefined();
    for (const want of [upload!.verifying_contract, upload!.digest, upload!.signature]) {
      expect(guide).toContain(want);
    }
    expect(guide).not.toContain("0gfoundation/0g-storage-v2/");
  });

  it("teaches registerKey and the account's standing", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    for (const want of ["registerKey(", "balance()", "allowanceMicros", "absent when no cap or budget is set", "InsufficientBalanceError", "resetsAt", "consoleUrl", "no_funds", "sponsorship's cap", "TICKET_EXHAUSTED"]) {
      expect(guide).toContain(want);
    }
    // process.env gives string | undefined, which mgmtKey (a string) refuses
    // under strict type-checking: the example reads it into a checked const.
    expect(guide).not.toContain("mgmtKey: process.env");
  });

  // The raw-HTTP <video> example asks again for the same node once its
  // ticket brought bytes: a replayed or looping video spends a ticket
  // (twice the file), which is no node's failure, so even with one hot node
  // playback goes on; a node that sends nothing is avoided. Three tickets
  // in a row on which playback never moves on end it, bytes or not, so an
  // error that recurs after the first frame stops after three.
  it("renews a spent ticket in its <video> example, avoiding only nodes that sent nothing, three tickets without playback at most", async () => {
    const guide = await readFile(fileURLToPath(new URL("../README.md", import.meta.url)), "utf8");
    const start = guide.indexOf('const video = document.querySelector("video");');
    expect(start).toBeGreaterThan(0);
    const snippet = guide.slice(start, guide.indexOf("```", start));
    const play = async (events: string[]) => {
      const handlers: Record<string, (() => unknown)[]> = {};
      const video = {
        src: "", currentTime: 0,
        addEventListener: (type: string, h: () => unknown) => { (handlers[type] ??= []).push(h); },
        play: async () => {},
      };
      const asked: unknown[][] = [];
      const hotTicket = async (_signer: unknown, _hash: string, avoid: unknown[] = []) => {
        asked.push(avoid);
        return { url: `https://hot.example/${asked.length}`, providerId: 7, expiresAt: Date.now() / 1000 + 3600 };
      };
      const AsyncFunction = Object.getPrototypeOf(async () => {}).constructor as new (...args: string[]) => (...args: unknown[]) => Promise<void>;
      await new AsyncFunction("document", "hotTicket", "signer", "dataHash", snippet)({ querySelector: () => video }, hotTicket, {}, "ab");
      for (const e of events) {
        if (e === "timeupdate") video.currentTime += 1; // playback moves on
        for (const h of handlers[e] ?? []) await h();
      }
      return asked;
    };
    const replayed = await play(Array.from({ length: 5 }, () => ["loadeddata", "timeupdate", "error"]).flat());
    expect(replayed).toEqual([[], [], [], [], [], []]);
    expect(await play(["error", "error", "error", "error"])).toEqual([[], [7], [7]]);
    const stuck = await play(Array.from({ length: 5 }, () => ["loadeddata", "error"]).flat());
    expect(stuck).toEqual([[], [], []]);
    // Playback moving on gives the ticket that played a fresh count.
    expect(await play(["loadeddata", "error", "loadeddata", "timeupdate", "error", "error", "error"])).toEqual([[], [], [], [7]]);
  });
});
