// Starts the development server (internal/devserver) for the browser test,
// and returns what stops it. The server writes its URL to a file; the tests
// read it from E2E_BASE_URL, and the URL that changes who the identity
// provider signs in from E2E_CONTROL_URL.

import { spawn } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../..", import.meta.url));

export default async function globalSetup(): Promise<() => Promise<void>> {
  // A server started by hand is used as is.
  if (process.env.E2E_BASE_URL) return async () => {};

  const dir = mkdtempSync(join(tmpdir(), "lightness-e2e-"));
  const urlFile = join(dir, "url");
  const controlFile = join(dir, "control");
  // The directory of definitions of the instance, which a test fills.
  const definitions = join(dir, "definitions");
  mkdirSync(definitions);

  const server = spawn("go", ["test", "./internal/devserver", "-run", "TestServe", "-count=1", "-timeout", "0", "-v"], {
    cwd: root,
    // The extensions of dist/test-extensions (the isolation probe) too.
    env: { ...process.env, LIGHTNESS_DEV: "1", LIGHTNESS_DEV_URL_FILE: urlFile, LIGHTNESS_DEV_CONTROL_FILE: controlFile, LIGHTNESS_DEV_DEFINITIONS_DIR: definitions, LIGHTNESS_DEV_TEST_EXTENSIONS: "1" },
    // Its own process group, so the test binary goes with it.
    detached: true,
    stdio: ["ignore", "pipe", "pipe"],
  });
  let output = "";
  server.stdout.on("data", (chunk) => (output += chunk));
  server.stderr.on("data", (chunk) => (output += chunk));

  const deadline = Date.now() + 180_000;
  let url = "";
  while (!url) {
    if (server.exitCode !== null) throw new Error(`the development server stopped:\n${output}`);
    if (Date.now() > deadline) throw new Error(`the development server did not start:\n${output}`);
    try {
      url = readFileSync(urlFile, "utf8").trim();
    } catch {
      await new Promise((resolve) => setTimeout(resolve, 250));
    }
  }
  process.env.E2E_BASE_URL = url;
  process.env.E2E_DEFINITIONS_DIR = definitions;
  // Written before the URL file: what switches the signed-in account.
  process.env.E2E_CONTROL_URL = readFileSync(controlFile, "utf8").trim();

  return async () => {
    if (server.exitCode === null && server.pid) {
      const exited = new Promise((resolve) => server.once("exit", resolve));
      process.kill(-server.pid, "SIGTERM");
      await Promise.race([exited, new Promise((resolve) => setTimeout(resolve, 10_000))]);
      if (server.exitCode === null) {
        try {
          process.kill(-server.pid, "SIGKILL");
        } catch (err) {
          // The group ended between the wait and the kill.
          if ((err as NodeJS.ErrnoException).code !== "ESRCH") throw err;
        }
      }
    }
    rmSync(dir, { recursive: true, force: true });
  };
}
