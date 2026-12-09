import { defineConfig } from "tsup";

// One entry, built twice: ESM (dist/index.js) and CommonJS (dist/index.cjs),
// each with its type declarations. Dependencies stay external but noble's,
// which ship as ES modules only: bundled, the CommonJS build loads them
// without Node's require(esm), experimental before 22.13.
export default defineConfig({
  entry: ["src/index.ts"],
  noExternal: [/^@noble\//],
  format: ["esm", "cjs"],
  dts: true,
  target: "node22",
  platform: "node",
  clean: true,
  sourcemap: true,
});
