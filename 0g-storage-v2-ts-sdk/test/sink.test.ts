import { createWriteStream, existsSync } from "node:fs";
import { mkdtemp, readFile, readdir, stat } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Writable } from "node:stream";
import { describe, expect, it } from "vitest";
import { intoPath, streamSink, writeAll } from "../src/sink.js";
import { uncaughtDuring } from "./support/uncaught.js";

const bytes = (n: number, seed = 1) => Uint8Array.from({ length: n }, (_, i) => (i * 7 + seed) % 256);

describe("intoPath", () => {
  it("writes to a path only once the whole file is written", async () => {
    const dir = await mkdtemp(join(tmpdir(), "sink-"));
    const path = join(dir, "out");
    await intoPath(path, async (sink) => {
      await sink.write(new Uint8Array([1, 2, 3]));
      await expect(stat(path)).rejects.toThrow(/ENOENT/);
      await sink.write(new Uint8Array([4]));
    });
    expect(new Uint8Array(await readFile(path))).toEqual(new Uint8Array([1, 2, 3, 4]));
  });

  it("leaves nothing at the path when the fill fails part way", async () => {
    const dir = await mkdtemp(join(tmpdir(), "sink-"));
    await expect(intoPath(join(dir, "out"), async (sink) => {
      await sink.write(bytes(10));
      throw new Error("stopped");
    })).rejects.toThrow("stopped");
    expect(await readdir(dir)).toEqual([]);
  });

  it("writes an empty file", async () => {
    const dir = await mkdtemp(join(tmpdir(), "sink-"));
    await intoPath(join(dir, "empty"), async () => {});
    expect(await readFile(join(dir, "empty"))).toHaveLength(0);
  });
});

describe("writeAll", () => {
  it("writes a chunk whole when the file takes it in parts", async () => {
    const got: number[] = [];
    // A disk filling up takes part of a write; the rest must follow.
    const fh = { write: async (b: Uint8Array, off: number, len: number) => {
      const n = Math.min(len, 3);
      got.push(...b.subarray(off, off + n));
      return { bytesWritten: n };
    } };
    await writeAll(fh, bytes(8));
    expect(got).toEqual([...bytes(8)]);
  });
});

describe("streamSink", () => {
  it("fails, rather than waits for ever, when the stream is destroyed part way", async () => {
    let written = 0;
    const w: Writable = new Writable({ write(_chunk, _enc, cb) { cb(); if (++written === 2) w.destroy(); } });
    const sink = streamSink(w);
    await expect((async () => { for (let i = 0; i < 4; i++) await sink.write(bytes(10, i)); })()).rejects.toThrow("closed");
  }, 2_000);

  it.skipIf(!existsSync("/dev/full"))("returns ENOSPC from a file stream on a full disk, and nothing else is thrown", async () => {
    let got: unknown;
    const uncaught = await uncaughtDuring(async () => {
      const sink = streamSink(createWriteStream("/dev/full"));
      got = await (async () => { for (let i = 0; i < 4; i++) await sink.write(bytes(10, i)); })().catch((e: unknown) => e);
    });
    expect((got as NodeJS.ErrnoException).code).toBe("ENOSPC");
    expect(uncaught).toEqual([]);
  });
});
