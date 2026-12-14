import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { loadShellModules } from "../src/lib/modules";
import { Hardness } from "../src/vendor/hardness/hardness.js";
import { haveWasm, wasmPath } from "./nodeWorker";
import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";

const probePath = fileURLToPath(new URL("./fixtures/probe.wasm", import.meta.url));

describe.skipIf(!haveWasm || !existsSync(probePath))("modules of the catalogue", () => {
  it("leaves out a module that does not load, and the shell starts with the others", async () => {
    const asked: string[] = [];
    const fetcher = async (url: string) => {
      asked.push(url);
      if (url.endsWith("/bon")) return new Response(readFileSync(probePath), { headers: { "Content-Type": "application/wasm" } });
      if (url.endsWith("/absent")) return new Response("not found", { status: 404 });
      return new Response("pas un module");
    };

    const loaded = await loadShellModules(
      [
        { name: "sonde", description: "Sonde", sha256: "bon" },
        { name: "parti", description: "", sha256: "absent" },
        { name: "faux", description: "", sha256: "abime" },
      ],
      fetcher,
    );

    expect(asked).toEqual(["/api/shell-modules/bon", "/api/shell-modules/absent", "/api/shell-modules/abime"]);
    expect(Object.keys(loaded.modules)).toEqual(["sonde"]);
    expect(loaded.failed).toEqual(["parti", "faux"]);

    // The shell runs the module it was given under its name, policy included.
    const shell = await Hardness.load(readFileSync(wasmPath), { modules: loaded.modules as any, config: { deny: ["wasm"] } as any });
    const run = (script: string) => (shell.callRaw({ op: "exec", actor: "human", script } as any) as any).result;

    expect(run("sonde args du catalogue")).toMatchObject({ exit_code: 0, stdout: "du\ncatalogue\n" });
    expect(run("help sonde").stdout).toContain("Sonde");
    expect(run("parti").exit_code).toBe(127);
  });

  it("refuses by its name a module the policy denies", async () => {
    const loaded = await loadShellModules([{ name: "sonde", description: "", sha256: "bon" }], async () => new Response(readFileSync(probePath)));
    const shell = await Hardness.load(readFileSync(wasmPath), { modules: loaded.modules as any, config: { deny: ["sonde"] } as any });
    const result = (shell.callRaw({ op: "exec", actor: "agent", script: "sonde args x" } as any) as any).result;

    expect(result.exit_code).not.toBe(0);
    expect(result.stdout).toBe("");
  });

  it("starts with no module at all", async () => {
    expect(await loadShellModules(null)).toEqual({ modules: {}, failed: [] });
  });
});
