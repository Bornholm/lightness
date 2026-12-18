import { existsSync, readFileSync } from "node:fs";
import { gzipSync } from "node:zlib";
import { fileURLToPath, pathToFileURL } from "node:url";
import { tar } from "./tar";
import { describe, expect, it } from "vitest";
import { loadShellModules, shellTools } from "../src/lib/modules";
import { Hardness } from "../src/vendor/hardness/hardness.js";
import { haveWasm, wasmPath } from "./nodeWorker";

const probePath = fileURLToPath(new URL("./fixtures/probe.wasm", import.meta.url));
const probeURL = pathToFileURL(probePath).href;
const distURL = new URL("../../internal/http/dist/", import.meta.url).href;
const toolsPath = fileURLToPath(new URL("hardness-tools.wasm", distURL));

const runner = (shell: Hardness, actor = "agent") => (script: string) => (shell.callRaw({ op: "exec", actor, script } as any) as any).result;

describe("modules of the catalogue", () => {
  it("fetches no code before a script runs one, only the bases, and leaves out a module whose base does not load", async () => {
    const asked: string[] = [];
    const archive = gzipSync(tar("lang/lib.txt", "bibliothèque"));
    const fetcher = async (url: string) => {
      asked.push(url);
      if (url.endsWith("/lib")) return new Response(archive);
      return new Response("not found", { status: 404 });
    };

    const loaded = await loadShellModules(
      [
        { name: "sonde", description: "Sonde", sha256: "code" },
        { name: "langue", description: "", sha256: "code", base_path: "/usr/local/lib", base_sha256: "lib" },
        { name: "orphelin", description: "", sha256: "code", base_path: "/opt/x", base_sha256: "absent" },
      ],
      fetcher,
      "https://lightness.example/app/",
    );

    expect(asked).toEqual(["https://lightness.example/api/shell-modules/lib", "https://lightness.example/api/shell-modules/absent"]);
    expect(loaded.modules).toEqual({
      sonde: { description: "Sonde", source: "https://lightness.example/api/shell-modules/code", lazy: true },
      langue: { description: undefined, source: "https://lightness.example/api/shell-modules/code", lazy: true },
    });
    expect(loaded.failed).toEqual(["orphelin"]);
    expect(loaded.base.map((b) => b.path)).toEqual(["/usr/local/lib"]);
  });

  it("starts with no module at all", async () => {
    expect(await loadShellModules(null)).toEqual({ modules: {}, base: [], failed: [] });
    expect(shellTools(null)).toEqual({});
  });
});

describe.skipIf(!haveWasm || !existsSync(probePath))("modules run by the shell of lightness", () => {
  const lazy = (description = "") => ({ description, source: probeURL, lazy: true });

  it("knows a module from the start and runs it once prepared", async () => {
    const shell = await Hardness.load(readFileSync(wasmPath), { modules: { sonde: lazy("Sonde") } as any });
    const run = runner(shell, "human");

    expect(run("help sonde").stdout).toContain("Sonde");
    expect(run("command -v sonde").exit_code).toBe(0);

    expect(await shell.prepare("sonde args du catalogue")).toEqual(["sonde"]);
    expect(run("sonde args du catalogue")).toMatchObject({ exit_code: 0, stdout: "du\ncatalogue\n" });
  });

  it("loads during the script a module whose name the script builds", async () => {
    const shell = await Hardness.load(readFileSync(wasmPath), { modules: { sonde: lazy() } as any });
    const run = runner(shell);

    expect(await shell.prepare("t=son; ${t}de args x")).toEqual([]);
    expect(run("t=son; ${t}de args construit")).toMatchObject({ exit_code: 0, stdout: "construit\n" });
  });

  it("reports a module that cannot be fetched, and the shell goes on", async () => {
    const missing = pathToFileURL(probePath + ".absent").href;
    const shell = await Hardness.load(readFileSync(wasmPath), { modules: { parti: { source: missing, lazy: true } } as any });
    const run = runner(shell);

    const result = run("parti; echo après");
    expect(result.stdout).toBe("après\n");
    expect(result.stderr).toContain("parti");
    expect(run("echo encore").stdout).toBe("encore\n");
  });

  it("refuses by its name a module the policy denies, without loading it", async () => {
    const shell = await Hardness.load(readFileSync(wasmPath), { modules: { sonde: lazy() } as any, config: { deny: ["sonde"] } as any });
    const result = runner(shell)("sonde args x");

    expect(result.exit_code).not.toBe(0);
    expect(result.stdout).toBe("");
  });

  it("hands the base of a module to the shell, which the module reads", async () => {
    const archive = gzipSync(tar("lang/lib.txt", "bibliothèque"));
    const loaded = await loadShellModules([{ name: "sonde", description: "", sha256: "code", base_path: "/usr/local/lib", base_sha256: "lib" }], async () => new Response(archive));

    const shell = await Hardness.load(readFileSync(wasmPath), { modules: { sonde: { ...loaded.modules.sonde!, source: probeURL } } as any, base: loaded.base as any });
    const run = runner(shell);

    await shell.prepare("sonde");
    expect(run("sonde cat /usr/local/lib/lang/lib.txt")).toMatchObject({ exit_code: 0, stdout: "bibliothèque" });
    // Python must not write its compiled modules into the workspace.
    expect(run("sonde env PYTHONDONTWRITEBYTECODE").stdout).toBe("1\n");
  });
});

describe.skipIf(!haveWasm || !existsSync(toolsPath))("tools of hardness", () => {
  it("are commands of the shell, fetched once on first use", async () => {
    const tools = shellTools("hardness-tools.wasm", distURL);
    expect(Object.keys(tools)).toEqual(expect.arrayContaining(["unzip", "zip", "tar", "gzip", "file", "od", "xxd"]));
    expect(new Set(Object.values(tools).map((tool) => tool.source))).toEqual(new Set([pathToFileURL(toolsPath).href]));

    const shell = await Hardness.load(readFileSync(wasmPath), { modules: tools as any });
    const run = runner(shell);

    expect(run("command -v unzip").exit_code).toBe(0);

    const script = "printf 'bonjour\\n' > a.txt && zip -q a.zip a.txt && rm a.txt && unzip -q a.zip && cat a.txt && file a.zip && printf 'A' | xxd";
    expect((await shell.prepare(script)).sort()).toEqual(["file", "unzip", "xxd", "zip"]);
    const result = run(script);
    expect(result).toMatchObject({ exit_code: 0 });
    expect(result.stdout).toContain("bonjour\n");
    expect(result.stdout).toContain("a.zip: Zip archive data");
    expect(result.stdout).toContain("00000000: 41");

    // One compilation served every name: gzip was compiled with zip.
    expect(await shell.prepare("printf x | gzip | gunzip")).toEqual([]);
    expect(run("printf x | gzip | gunzip").stdout).toBe("x");
  });
});
