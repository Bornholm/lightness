import { describe, expect, it } from "vitest";
import { Shell, type WorkerLike } from "../src/lib/shell";
import { runLocalTool } from "../src/lib/tools";
import { HardnessError } from "../src/vendor/hardness/hardness.js";

/** A module that crashes on the scripts it is told to, as one out of memory would. */
class CrashingWorker implements WorkerLike {
  requests: Record<string, unknown>[] = [];
  reads: Record<string, string> = {};

  async call(request: Record<string, unknown>) {
    this.requests.push(request);
    switch (request.op) {
      case "war_load":
        this.reads = request.reads as Record<string, string>;
        return { ok: true };
      case "war_take":
        return { ok: true, mutations: {} };
      case "war_state":
        return { ok: true, reads: this.reads };
      case "exec":
        if (String(request.script).includes("boom")) {
          // HardnessWorker starts a new module from the last complete state.
          this.reads = {};
          throw new HardnessError("the hardness module crashed: out of memory");
        }
        return { ok: true, cwd: "/home/user", result: { stdout: "ok\n", stderr: "", exit_code: 0, timed_out: false, cwd: "/home/user" } };
    }
    throw new Error(`unexpected ${request.op}`);
  }
  async interrupt() {}
  snapshot() {
    return { cwd: "/home/user", entries: [] };
  }
}

describe("Shell", () => {
  it("names the actor of every request", async () => {
    const worker = new CrashingWorker();
    const shell = new Shell(worker, { addMutations() {} }, {}, "/home/user");
    await shell.run({ op: "exec", script: "ls" }, "human");
    expect(worker.requests.find((r) => r.op === "exec")).toMatchObject({ actor: "human" });
  });

  it("after a crash, brings the reads back into the new module and reports the call as failed", async () => {
    const worker = new CrashingWorker();
    const reads = { "/home/user/a.md": "v1" };
    const shell = new Shell(worker, { addMutations() {} }, reads, "/home/user");
    await shell.loadReads(reads);

    const outcome = await runLocalTool(shell, "shell_exec", JSON.stringify({ script: "boom" }));
    expect(outcome.status).toBe("error");
    expect(outcome.crashed).toBe(true);
    expect(outcome.content).toMatch(/crashed/);
    expect(worker.reads).toEqual(reads);

    // The shell goes on.
    expect((await runLocalTool(shell, "shell_exec", JSON.stringify({ script: "echo ok" }))).content).toBe("ok\n[exit code 0]");
  });

  it("turns bad arguments into an error the model reads", async () => {
    const shell = new Shell(new CrashingWorker(), { addMutations() {} }, {}, "/home/user");
    expect(await runLocalTool(shell, "read_file", "pas du json")).toMatchObject({ status: "error" });
    expect(await runLocalTool(shell, "write_file", '{"path":"a"}')).toEqual({ content: 'error: missing string argument "content"', status: "error" });
  });
});
