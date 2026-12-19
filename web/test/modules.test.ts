import { existsSync, readFileSync } from "node:fs";
import { gzipSync } from "node:zlib";
import { fileURLToPath, pathToFileURL } from "node:url";
import { tar } from "./tar";
import { describe, expect, it } from "vitest";
import { loadShellModules, mentions, shellTools } from "../src/lib/modules";
import { Shell, type WorkerLike } from "../src/lib/shell";
import { Hardness, HardnessInterrupted } from "../src/vendor/hardness/hardness.js";
import { haveWasm, wasmPath } from "./nodeWorker";

const probePath = fileURLToPath(new URL("./fixtures/probe.wasm", import.meta.url));
const probeURL = pathToFileURL(probePath).href;
const distURL = new URL("../../internal/http/dist/", import.meta.url).href;
const toolsPath = fileURLToPath(new URL("hardness-tools.wasm", distURL));

const runner = (shell: Hardness, actor = "agent") => (script: string) => (shell.callRaw({ op: "exec", actor, script } as any) as any).result;

describe("modules of the catalogue", () => {
  it("fetches nothing at the start: the code comes when a script runs a module, the base before the first script that names it", async () => {
    const asked: string[] = [];
    const codes: string[] = [];
    const archive = gzipSync(tar("lang/lib.txt", "bibliothèque"));
    let fail = true;
    const fetcher = async (url: string) => {
      if (url.endsWith("/code")) {
        codes.push(url);
        return new Response("wasm");
      }
      asked.push(url);
      if (url.endsWith("/lib")) return new Response(archive);
      if (url.endsWith("/flaky") && !(fail = !fail)) return new Response("busy", { status: 503 });
      if (url.endsWith("/flaky")) return new Response(archive);
      return new Response("not found", { status: 404 });
    };

    const loaded = loadShellModules(
      [
        { name: "sonde", description: "Sonde", sha256: "code" },
        { name: "langue", description: "", sha256: "code", base_path: "/usr/local/lib", base_sha256: "lib" },
        { name: "orphelin", description: "", sha256: "code", base_path: "/opt/x", base_sha256: "absent" },
        { name: "capricieux", description: "", sha256: "code", base_path: "/opt/y", base_sha256: "flaky" },
      ],
      fetcher,
      "https://lightness.example/app/",
    );

    expect(asked).toEqual([]);
    expect(codes).toEqual([]);
    expect(loaded.modules).toEqual({
      sonde: { description: "Sonde", source: "https://lightness.example/api/shell-modules/code", lazy: true },
      langue: { description: undefined, source: "https://lightness.example/api/shell-modules/code", lazy: true },
      orphelin: { description: undefined, source: "https://lightness.example/api/shell-modules/code", lazy: true },
      capricieux: { description: undefined, source: "https://lightness.example/api/shell-modules/code", lazy: true },
    });
    expect(loaded.bases.waiting).toEqual(["langue", "orphelin", "capricieux"]);

    const added: string[] = [];
    const add = async (path: string) => {
      added.push(path);
    };

    // A script that names no module with a base fetches nothing; a word
    // that only contains the name is not the name.
    await loaded.bases.prepare("sonde args x; echo langues; cat langue.txt", add);
    expect(asked).toEqual([]);
    // The code of the module named comes into the cache, and only it.
    expect(codes).toEqual(["https://lightness.example/api/shell-modules/code"]);

    await loaded.bases.prepare("echo début | langue cat /usr/local/lib/lang/lib.txt", add);
    expect(asked).toEqual(["https://lightness.example/api/shell-modules/lib"]);
    expect(added).toEqual(["/usr/local/lib"]);

    // Once in the shell, a base is not fetched again, nor the code.
    await loaded.bases.prepare("langue", add);
    expect(asked).toHaveLength(1);
    await loaded.bases.prepare("sonde; langue", add);
    expect(codes).toHaveLength(2);

    // A base that does not load stops the script, naming the module, and is
    // tried again by the next script.
    await expect(loaded.bases.prepare("orphelin", add)).rejects.toThrow(/« orphelin » \(HTTP 404\).*le script n'a pas été lancé/);
    await expect(loaded.bases.prepare("capricieux", add)).rejects.toThrow(/« capricieux » \(HTTP 503\)/);
    await loaded.bases.prepare("capricieux", add);
    expect(added).toEqual(["/usr/local/lib", "/opt/y"]);
    expect(loaded.bases.waiting).toEqual(["orphelin"]);
  });

  it("mounts the collections a module reads, each a base of its own, and tries again the one that failed", async () => {
    const asked: string[] = [];
    let flaky = true;
    const loaded = loadShellModules(
      [
        {
          name: "amatl",
          description: "",
          sha256: "code",
          base_path: "/usr/share/amatl/lib",
          base_sha256: "lib",
          collections: [
            { key: "cadoles", path: "/usr/share/amatl/cadoles", sha256: "c1", url: "/api/workspaces/w/shell-collections/cadoles/c1" },
            { key: "autre", path: "/usr/share/amatl/autre", sha256: "c2", url: "/api/workspaces/w/shell-collections/autre/c2" },
          ],
        },
      ],
      async (url) => {
        if (url.endsWith("/code")) return new Response("wasm");
        asked.push(url);
        if (url.endsWith("/autre/c2") && flaky) return new Response("busy", { status: 503 });
        return new Response(gzipSync(tar("a.txt", url)));
      },
      "https://lightness.example/app/",
    );
    expect(loaded.bases.waiting).toEqual(["amatl"]);

    const added: string[] = [];
    const add = async (path: string) => {
      added.push(path);
    };
    await expect(loaded.bases.prepare("amatl render html doc.md", add)).rejects.toThrow(/« amatl », collection « autre » \(HTTP 503\)/);
    expect(asked).toEqual([
      "https://lightness.example/api/shell-modules/lib",
      "https://lightness.example/api/workspaces/w/shell-collections/cadoles/c1",
      "https://lightness.example/api/workspaces/w/shell-collections/autre/c2",
    ]);
    expect(added).toEqual(["/usr/share/amatl/lib", "/usr/share/amatl/cadoles"]);
    expect(loaded.bases.waiting).toEqual(["amatl"]);

    // Only the base that failed is fetched again.
    flaky = false;
    await loaded.bases.prepare("amatl", add);
    expect(asked).toHaveLength(4);
    expect(added).toEqual(["/usr/share/amatl/lib", "/usr/share/amatl/cadoles", "/usr/share/amatl/autre"]);
    expect(loaded.bases.waiting).toEqual([]);
  });

  it("brings the code of a module into the cache before the script, and leaves a failure to the shell", async () => {
    const codes: string[] = [];
    let status = 503;
    const loaded = loadShellModules([{ name: "amatl", description: "", sha256: "code" }], async (url) => {
      codes.push(url);
      return new Response("wasm", { status });
    });
    const add = async () => {};

    // Without a base, the module still comes before the script; a failure
    // does not stop it, and the next script tries again.
    await loaded.bases.prepare("ls /usr/share/amatl", add);
    expect(codes).toHaveLength(1);
    status = 200;
    await loaded.bases.prepare("amatl --version", add);
    await loaded.bases.prepare("amatl --version", add);
    expect(codes).toHaveLength(2);
  });

  it("follows the rule of hardness for a name in a script", () => {
    expect(mentions("python3 -c 1", "python3")).toBe(true);
    expect(mentions("x=1;python3", "python3")).toBe(true);
    expect(mentions("cat python3.txt", "python3")).toBe(false);
    expect(mentions("./python3", "python3")).toBe(true);
    expect(mentions("my-python3", "python3")).toBe(false);
    expect(mentions("python31", "python3")).toBe(false);
  });

  it("stops the script before it runs when a base does not load, and on interrupt while one downloads", async () => {
    const execs: string[] = [];
    const worker: WorkerLike = {
      async call(request) {
        if (request.op === "exec") execs.push(String(request.script));
        if (request.op === "war_take") return { ok: true, mutations: {} };
        if (request.op === "war_state") return { ok: true, reads: {} };
        return { ok: true, cwd: "/home/user", result: { stdout: "", stderr: "", exit_code: 0, commands: [] } };
      },
      addBase: async () => {},
      async interrupt() {},
      snapshot: () => ({ cwd: "/home/user", entries: [] }),
    };

    let hang = false;
    const loaded = loadShellModules([{ name: "langue", description: "", sha256: "code", base_path: "/usr/local/lib", base_sha256: "lib" }], (_url, signal) =>
      hang
        ? new Promise((_resolve, reject) => signal?.addEventListener("abort", () => reject(signal.reason)))
        : Promise.resolve(new Response("busy", { status: 502 })),
    );
    const shell = new Shell(worker, { addMutations() {} }, {}, "/home/user", loaded.bases);

    await expect(shell.run({ op: "exec", script: "langue x" }, "agent")).rejects.toThrow(/« langue » \(HTTP 502\).*le script n'a pas été lancé/);
    expect(execs).toEqual([]);

    hang = true;
    const running = shell.run({ op: "exec", script: "langue x" }, "human");
    await new Promise((resolve) => setTimeout(resolve, 10));
    expect(shell.busy).toBe(true);
    expect(await shell.interrupt()).toBe(true);
    await expect(running).rejects.toBeInstanceOf(HardnessInterrupted);
    expect(execs).toEqual([]);
    expect(shell.busy).toBe(false);
    expect(loaded.bases.waiting).toEqual(["langue"]);

    // The shell goes on.
    await shell.run({ op: "exec", script: "echo suite" }, "human");
    expect(execs).toEqual(["echo suite"]);
  });

  it("starts with no module at all", () => {
    const loaded = loadShellModules(null);
    expect(loaded.modules).toEqual({});
    expect(loaded.bases.waiting).toEqual([]);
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

  it("hands the base of a module to the shell before the first script that names it, or after one that builds its name", async () => {
    const archive = gzipSync(tar("lang/lib.txt", "bibliothèque"));
    const asked: string[] = [];
    const loaded = loadShellModules([{ name: "sonde", description: "", sha256: "code", base_path: "/usr/local/lib", base_sha256: "lib" }], async (url) => {
      if (!url.endsWith("/code")) asked.push(url);
      return new Response(archive);
    });

    const module = await Hardness.load(readFileSync(wasmPath), { modules: { sonde: { ...loaded.modules.sonde!, source: probeURL } } as any });
    const worker: WorkerLike = {
      async call(request) {
        if (request.op === "exec") await module.prepare(String(request.script));
        return module.call(request as any);
      },
      addBase: (path, source) => module.addBase(path, source),
      async interrupt() {},
      snapshot: () => ({ cwd: "/home/user", entries: [] }),
    };
    const shell = new Shell(worker, { addMutations() {} }, {}, "/home/user", loaded.bases);

    expect((await shell.run({ op: "exec", script: "echo rien" }, "human")).result.stdout).toBe("rien\n");
    expect(asked).toEqual([]);

    // The name is built: the module runs without its base, which comes in
    // for the next scripts.
    const built = (await shell.run({ op: "exec", script: "t=son; ${t}de cat /usr/local/lib/lang/lib.txt" }, "human")).result;
    expect(built.exit_code).not.toBe(0);
    expect(built.stderr).toContain("lightness: Ce script construit le nom de sonde");
    expect(asked).toHaveLength(1);

    const named = (await shell.run({ op: "exec", script: "sonde cat /usr/local/lib/lang/lib.txt" }, "human")).result;
    expect(named).toMatchObject({ exit_code: 0, stdout: "bibliothèque" });
    expect(named.stderr).toBe("");
    expect(asked).toHaveLength(1);
    // Python must not write its compiled modules into the workspace.
    expect((await shell.run({ op: "exec", script: "sonde env PYTHONDONTWRITEBYTECODE" }, "human")).result.stdout).toBe("1\n");
  });

  it("names a module in a script exactly as hardness does", async () => {
    const scripts = ["python3 -c 1", "x=1;python3", "cat python3.txt", "./python3", "my-python3", "python31", "echo 'python3'", "a|python3|b", "python3.x", "(python3)", "$python3", "#python3"];
    for (const script of scripts) {
      // prepare compiles the module once: each script gets a new shell.
      const fresh = await Hardness.load(readFileSync(wasmPath), { modules: { python3: lazy() } as any });
      expect([script, (await fresh.prepare(script)).length > 0]).toEqual([script, mentions(script, "python3")]);
    }
  });

  it("fetches the base of a module the script names before running it", async () => {
    const archive = gzipSync(tar("lang/lib.txt", "bibliothèque"));
    const loaded = loadShellModules([{ name: "sonde", description: "", sha256: "code", base_path: "/usr/local/lib", base_sha256: "lib" }], async () => new Response(archive));
    const module = await Hardness.load(readFileSync(wasmPath), { modules: { sonde: { ...loaded.modules.sonde!, source: probeURL } } as any });
    await loaded.bases.prepare("sonde cat /usr/local/lib/lang/lib.txt", (path, source) => module.addBase(path, source));
    await module.prepare("sonde");
    expect(runner(module)("sonde cat /usr/local/lib/lang/lib.txt")).toMatchObject({ exit_code: 0, stdout: "bibliothèque" });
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
