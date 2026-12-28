// Build of the workspace application. The server serves internal/http/dist
// under /app/ and the page loads /app/workspace.js and /app/workspace.css. The
// public page of a share loads /app/share.js and the same styles: those names
// are fixed, the rest may carry a hash.
import { defineConfig } from "vitest/config";
import preact from "@preact/preset-vite";

export default defineConfig({
  base: "/app/",
  plugins: [preact({ prerender: { enabled: false } })],
  build: {
    outDir: "../internal/http/dist",
    // The directory also holds lightness.wasm and the README.
    emptyOutDir: false,
    target: "es2022",
    cssCodeSplit: false,
    modulePreload: { polyfill: false },
    rolldownOptions: {
      input: { workspace: "src/main.tsx", share: "src/share.tsx" },
      output: {
        entryFileNames: "[name].js",
        chunkFileNames: "chunks/[name]-[hash].js",
        assetFileNames: (asset) =>
          asset.names?.some((name) => name.endsWith(".css")) ? "workspace.css" : "assets/[name]-[hash][extname]",
      },
    },
  },
  worker: {
    format: "es",
    rolldownOptions: {
      output: { entryFileNames: "worker/[name]-[hash].js", chunkFileNames: "worker/[name]-[hash].js" },
    },
  },
  test: {
    include: ["test/**/*.test.ts"],
    environment: "node",
  },
});
