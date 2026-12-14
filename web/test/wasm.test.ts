// WebAssembly modules a script runs from the files of the workspace, in the
// real module of the shell. The probe is a Go program built for WASI: see
// internal/testkit/wasmprobe.

import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { haveWasm, NodeWorker } from "./nodeWorker";

const probePath = fileURLToPath(new URL("./fixtures/probe.wasm", import.meta.url));
const haveProbe = haveWasm && existsSync(probePath);

async function box(config: object | null = null) {
  const worker = await NodeWorker.start(null, config);
  const data = readFileSync(probePath).toString("base64");
  await worker.call({ op: "write_bytes", actor: "human", path: "probe.wasm", data });
  const exec = async (actor: string, script: string) => (await worker.call({ op: "exec", actor, script })).result;
  expect((await exec("human", "chmod +x probe.wasm")).exit_code).toBe(0);
  return { worker, exec };
}

describe.skipIf(!haveProbe)("WebAssembly modules of the workspace", () => {
  it("runs a module with its arguments, its input and its exit status", async () => {
    const { exec } = await box();

    const args = await exec("human", "./probe.wasm args un 'deux mots'");
    expect(args).toMatchObject({ exit_code: 0, stdout: "un\ndeux mots\n" });

    const piped = await exec("agent", "echo salut | ./probe.wasm upper | tr -d '\\n'");
    expect(piped).toMatchObject({ exit_code: 0, stdout: "SALUT" });

    expect((await exec("human", "./probe.wasm exit 7")).exit_code).toBe(7);
  });

  it("applies write after read to what a module writes", async () => {
    const { worker, exec } = await box();
    await worker.call({ op: "write_file", actor: "human", path: "rapport.md", content: "version humaine" });
    // The application publishes the human's version: what follows is measured against it.
    await worker.call({ op: "war_take" });

    // The agent never read the file: its module cannot replace it.
    const refused = await exec("agent", "./probe.wasm write rapport.md écrasé");
    expect(refused.exit_code).not.toBe(0);
    expect((await exec("human", "cat rapport.md")).stdout).toBe("version humaine");

    // A read through the module counts, and a new file needs none.
    expect((await exec("agent", "./probe.wasm cat rapport.md")).stdout).toBe("version humaine");
    expect((await exec("agent", "./probe.wasm write rapport.md écrasé && ./probe.wasm write neuf.md créé")).exit_code).toBe(0);
    expect((await exec("human", "cat rapport.md neuf.md")).stdout).toBe("écrasécréé");

    // What the module wrote is reported as written by the agent.
    const { mutations } = await worker.call({ op: "war_take" });
    expect(mutations["/home/user/rapport.md"]).toMatchObject({ origin: "agent" });
    expect(mutations["/home/user/neuf.md"]).toMatchObject({ origin: "agent" });
  });

  it("gives a module no network and nothing outside the files of the workspace", async () => {
    const { exec } = await box();

    expect((await exec("agent", "./probe.wasm dial 127.0.0.1:80")).exit_code).not.toBe(0);
    expect((await exec("agent", "./probe.wasm cat /etc/passwd")).exit_code).not.toBe(0);
  });

  it("refuses a module when the policy does not name the wasm command", async () => {
    for (const config of [{ deny: ["wasm"] }, { allow: ["chmod", "echo", "cat"] }, { allow: ["chmod", "wasm"], deny: ["wasm"] }]) {
      const { exec } = await box(config);
      const result = await exec("agent", "./probe.wasm args refusé");
      expect(result.exit_code, JSON.stringify(config)).not.toBe(0);
      expect(result.stdout, JSON.stringify(config)).toBe("");
    }

    // Named in the allow list, it runs.
    const { exec } = await box({ allow: ["chmod", "wasm"] });
    expect((await exec("agent", "./probe.wasm args admis")).stdout).toBe("admis\n");
  });

  it("does not run a file that is not executable, nor one that is no module", async () => {
    const { exec } = await box();

    expect((await exec("human", "chmod -x probe.wasm; ./probe.wasm args x")).exit_code).not.toBe(0);
    expect((await exec("human", "echo pas-un-module > faux.wasm; chmod +x faux.wasm; ./faux.wasm")).exit_code).not.toBe(0);
  });
});
