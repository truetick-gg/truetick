import { defineConfig } from "vitest/config";
export default defineConfig({
  esbuild: { jsx: "automatic" },
  test: {
    // jsdom costs ~0.5 s of setup per file: on CI it was 159 s of a 373 s run
    // (run 36202963355) while the tests themselves took 76 s. Only component
    // and hook tests need a DOM, so node is the default and they opt in here;
    // a .ts test that renders or touches window/AudioContext opts in with a
    // `// @vitest-environment jsdom` first line.
    environment: "node",
    environmentMatchGlobs: [
      ["**/*.test.tsx", "jsdom"],
      ["**/use*.test.ts", "jsdom"],
    ],
    setupFiles: ["./vitest.setup.ts"],
    globals: true,
  },
  resolve: { alias: { "@": new URL(".", import.meta.url).pathname } },
});
