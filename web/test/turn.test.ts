import { describe, expect, it } from "vitest";
import { ApiError, type StepHandlers } from "../src/lib/api";
import type { SaveState } from "../src/lib/publisher";
import type { ToolOutcome } from "../src/lib/tools";
import { TurnRunner, type TurnApi } from "../src/lib/turn";
import type { Message, ToolCall, ToolStatus, Turn } from "../src/lib/types";
import { HardnessInterrupted } from "../src/vendor/hardness/hardness.js";

let seq = 0;
const msg = (role: Message["role"], extra: Partial<Message> = {}): Message => ({
  id: `m${++seq}`,
  seq,
  turn_id: "t1",
  role,
  content: "",
  created_at: "",
  ...extra,
});
const call = (id: string, name: string, side: "local" | "server" = "local", args = "{}"): ToolCall => ({ id, name, arguments: args, side });
const turn = (status: Turn["status"]): Turn => ({ id: "t1", number: 1, status, model_id: "m", provider_id: "p" });

type Step = { deltas?: string[]; messages: Message[]; status: Turn["status"] } | ApiError;

class FakeApi implements TurnApi {
  log: string[] = [];
  steps: Step[];
  constructor(steps: Step[]) {
    this.steps = steps;
  }
  async startTurn(content: string) {
    this.log.push(`start ${content}`);
    return { turn: turn("running"), message: msg("user", { content }) };
  }
  async step(_id: string, handlers: StepHandlers, signal?: AbortSignal) {
    this.log.push("step");
    const step = this.steps.shift();
    if (!step) throw new Error("no more steps");
    if (step instanceof ApiError) throw step;
    if (signal?.aborted) throw new DOMException("aborted", "AbortError");
    for (const d of step.deltas ?? []) handlers.onDelta(d);
    for (const m of step.messages) handlers.onMessage(m);
    return { turn: turn(step.status) };
  }
  async postToolResult(_t: string, callID: string, content: string, status: Extract<ToolStatus, "ok" | "error">) {
    this.log.push(`result ${callID} ${status} ${content}`);
    return { message: msg("tool", { tool_call_id: callID, content, tool_status: status }), replayed: false };
  }
  async invokeTool(_t: string, callID: string) {
    this.log.push(`invoke ${callID}`);
    return { message: msg("tool", { tool_call_id: callID, content: "server", tool_status: "ok" as const }), replayed: false };
  }
  async stopTurn() {
    this.log.push("stop");
    return { turn: turn("interrupted") };
  }
}

function setup(api: FakeApi, runLocal: (name: string, args: string) => Promise<ToolOutcome>, opts: { interrupt?: () => Promise<boolean> } = {}) {
  const publisher = {
    committed: 0,
    state: { kind: "saved", revision: 1 } as SaveState,
    publishes: 0,
    async publish() {
      this.publishes++;
      api.log.push("publish");
      return true;
    },
    async idle() {},
  };
  const view = { drafts: [] as (string | null)[], messages: [] as Message[], turns: [] as Turn["status"][] };
  const runner = new TurnRunner(
    { api, shell: { interrupt: opts.interrupt ?? (async () => false) }, publisher, runLocal, holder: "tab" },
    {
      message: (m) => view.messages.push(m),
      draft: (d) => view.drafts.push(d),
      turn: (t) => view.turns.push(t.status),
      running: () => {},
    },
  );
  return { runner, publisher, view };
}

describe("TurnRunner", () => {
  it("runs local calls, publishes, posts results, invokes server calls and loops until done", async () => {
    const api = new FakeApi([
      {
        deltas: ["J'", "écris."],
        messages: [
          msg("assistant", { content: "J'écris.", tool_calls: [call("c1", "write_file"), call("c2", "load_skill", "server"), call("c3", "format_disk")] }),
          msg("tool", { tool_call_id: "c3", tool_status: "refused" }),
        ],
        status: "running",
      },
      { messages: [msg("assistant", { content: "Terminé." })], status: "done" },
    ]);
    const ran: string[] = [];
    const { runner, view } = setup(api, async (name) => {
      ran.push(name);
      return { content: "wrote 8 bytes", status: "ok" };
    });

    await runner.send("écris notes.md: bonjour");

    expect(ran).toEqual(["write_file"]);
    expect(api.log).toEqual(["start écris notes.md: bonjour", "step", "publish", "result c1 ok wrote 8 bytes", "invoke c2", "step"]);
    expect(view.drafts).toContain("J'écris.");
    expect(view.drafts.at(-1)).toBeNull();
    expect(view.turns.at(-1)).toBe("done");
  });

  it("throws the errors of the server for the page to show", async () => {
    const api = new FakeApi([new ApiError(403, { code: "model_not_allowed", message: "Ce modèle n'est plus disponible pour vous." })]);
    const { runner } = setup(api, async () => ({ content: "", status: "ok" }));
    await expect(runner.send("bonjour")).rejects.toMatchObject({ code: "model_not_allowed" });
  });

  it("stops: interrupts the script, posts no result, closes the turn on the server", async () => {
    const api = new FakeApi([
      { messages: [msg("assistant", { tool_calls: [call("c1", "shell_exec", "local", '{"script":"sleep 100"}')] })], status: "running" },
    ]);
    let reject!: (err: unknown) => void;
    let started!: () => void;
    const running = new Promise<void>((resolve) => (started = resolve));
    const { runner, publisher } = setup(
      api,
      () => {
        started();
        return new Promise((_, r) => (reject = r));
      },
      {
        interrupt: async () => {
          reject(new HardnessInterrupted("interrupted"));
          return true;
        },
      },
    );

    const sending = runner.send("shell: sleep 100");
    await running;
    const outcome = await runner.stop();
    await sending;

    expect(outcome).toEqual({ interrupted: true, alreadySaved: false });
    expect(publisher.publishes).toBe(0);
    expect(api.log).toEqual(["start shell: sleep 100", "step", "stop"]);
    expect(runner.turn?.status).toBe("interrupted");
  });

  it("says the changes before the stop were already saved", async () => {
    const api = new FakeApi([
      { messages: [msg("assistant", { tool_calls: [call("c1", "write_file"), call("c2", "shell_exec")] })], status: "running" },
    ]);
    let reject!: (err: unknown) => void;
    let second!: () => void;
    const secondStarted = new Promise<void>((resolve) => (second = resolve));
    let calls = 0;
    const { runner, publisher } = setup(
      api,
      async () => {
        if (++calls === 1) return { content: "wrote", status: "ok" };
        second();
        return new Promise<ToolOutcome>((_, r) => (reject = r));
      },
      {
        interrupt: async () => {
          reject(new HardnessInterrupted("interrupted"));
          return true;
        },
      },
    );
    publisher.publish = async function () {
      this.publishes++;
      this.committed++;
      return true;
    };

    const sending = runner.send("go");
    await secondStarted;
    const outcome = await runner.stop();
    await sending;
    expect(outcome).toEqual({ interrupted: true, alreadySaved: true });
  });
});
