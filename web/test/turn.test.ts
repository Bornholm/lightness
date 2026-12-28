import { describe, expect, it, vi } from "vitest";
import { ApiError, type StepHandlers, type StepKnown } from "../src/lib/api";
import type { SaveState } from "../src/lib/publisher";
import type { ToolOutcome } from "../src/lib/tools";
import { PEOPLE_PATIENCE_MS, TurnRunner, type Confirmation, type ConfirmRequest, type TurnApi, type TurnDeps } from "../src/lib/turn";
import type { Interaction, Message, ProducedFile, Tool, ToolCall, ToolStatus, Turn } from "../src/lib/types";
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
const call = (id: string, name: string, side: ToolCall["side"] = "local", args = "{}", extension?: string): ToolCall => ({
  id,
  name,
  arguments: args,
  side,
  ...(extension ? { extension } : {}),
});
const turn = (status: Turn["status"]): Turn => ({ id: "t1", number: 1, status, model_id: "m", provider_id: "p" });

type Step = { deltas?: string[]; messages: Message[]; status: Turn["status"]; interactions?: Interaction[] } | ApiError;
type Invoke = { status?: ToolStatus; files?: ProducedFile[] } | ApiError;

class FakeApi implements TurnApi {
  log: string[] = [];
  steps: Step[];
  invokes: Invoke[] = [];
  constructor(steps: Step[]) {
    this.steps = steps;
  }
  async startTurn(content: string) {
    this.log.push(`start ${content}`);
    return { turn: turn("running"), message: msg("user", { content }) };
  }
  known: (StepKnown | undefined)[] = [];
  async step(_id: string, handlers: StepHandlers, signal?: AbortSignal, known?: StepKnown) {
    this.log.push("step");
    this.known.push(known);
    const step = this.steps.shift();
    if (!step) throw new Error("no more steps");
    if (step instanceof ApiError) throw step;
    if (signal?.aborted) throw new DOMException("aborted", "AbortError");
    for (const d of step.deltas ?? []) handlers.onDelta(d);
    for (const m of step.messages) handlers.onMessage(m);
    for (const i of step.interactions ?? []) handlers.onInteraction?.(i);
    return { turn: turn(step.status) };
  }
  async postToolResult(_t: string, callID: string, content: string, status: Extract<ToolStatus, "ok" | "error">) {
    this.log.push(`result ${callID} ${status} ${content}`);
    return { message: msg("tool", { tool_call_id: callID, content, tool_status: status }), replayed: false };
  }
  async invokeTool(_t: string, callID: string, _signal?: AbortSignal, confirmed?: boolean) {
    this.log.push(`invoke ${callID}${confirmed ? " confirmed" : ""}`);
    const next = this.invokes.shift() ?? {};
    if (next instanceof ApiError) throw next;
    return {
      message: msg("tool", { tool_call_id: callID, content: "server", tool_status: next.status ?? ("ok" as const) }),
      replayed: false,
      files: next.files,
    };
  }
  async declineTool(_t: string, callID: string) {
    this.log.push(`decline ${callID}`);
    return { message: msg("tool", { tool_call_id: callID, content: "declined", tool_status: "refused" as const }), replayed: false };
  }
  async stopTurn() {
    this.log.push("stop");
    return { turn: turn("interrupted") };
  }
}

function setup(
  api: FakeApi,
  runLocal: (name: string, args: string) => Promise<ToolOutcome>,
  opts: { interrupt?: () => Promise<boolean>; deps?: Partial<TurnDeps> } = {},
) {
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
  const view = {
    drafts: [] as (string | null)[],
    messages: [] as Message[],
    turns: [] as Turn["status"][],
    interactions: [] as Interaction[],
    files: [] as ProducedFile[],
  };
  const runner = new TurnRunner(
    { api, shell: { interrupt: opts.interrupt ?? (async () => false) }, publisher, runLocal, holder: "tab", ...opts.deps },
    {
      message: (m) => view.messages.push(m),
      draft: (d) => view.drafts.push(d),
      turn: (t) => view.turns.push(t.status),
      running: () => {},
      interaction: (i) => view.interactions.push(i),
      files: (_c, files) => view.files.push(...files),
    },
  );
  return { runner, publisher, view };
}

describe("TurnRunner", () => {
  it("says which answer it has, and takes on a turn whose answer it never had", async () => {
    const read = msg("assistant", { tool_calls: [call("c1", "read_file")] });
    const api = new FakeApi([
      // The end of the step was lost: its message comes twice.
      { messages: [read, read], status: "running" },
      { messages: [msg("assistant", { content: "Terminé." })], status: "done" },
    ]);
    let ran = 0;
    const { runner } = setup(api, async () => ({ content: `${++ran}`, status: "ok" }));
    await runner.send("lis");
    expect(ran).toBe(1);
    expect(api.known).toEqual([
      { holder: "tab", after: 0 },
      { holder: "tab", after: read.seq },
    ]);

    // A page that opens finds an answer whose call has no result: it asks
    // for it again, and runs the call.
    const first = msg("assistant", { tool_calls: [call("c1", "read_file")] });
    const result = msg("tool", { tool_call_id: "c1" });
    const second = msg("assistant", { tool_calls: [call("c2", "read_file")] });
    const later = new FakeApi([{ messages: [second], status: "running" }, { messages: [msg("assistant")], status: "done" }]);
    const opened = setup(later, async () => ({ content: `${++ran}`, status: "ok" }));
    opened.runner.adopt(turn("running"));
    await opened.runner.resume([msg("user"), first, result, second]);
    expect(ran).toBe(2);
    expect(later.known).toEqual([
      { holder: "tab", after: first.seq },
      { holder: "tab", after: second.seq },
    ]);
  });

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

  it("does not wait long for the upload of a file a person adds, and says so", async () => {
    vi.useFakeTimers();
    try {
      const api = new FakeApi([
        { messages: [msg("assistant", { tool_calls: [call("c1", "shell_exec")] })], status: "running" },
        { messages: [msg("assistant", { content: "Vu." })], status: "done" },
      ]);
      const { runner, publisher } = setup(api, async () => ({ content: "ok", status: "ok" }));
      const people = publisher as unknown as { agentPending: boolean; state: SaveState; publish: () => Promise<boolean> };
      people.agentPending = false;
      people.state = { kind: "saving", revision: 1, upload: { path: "charte.pdf", sent: 10, total: 100 } };
      people.publish = () => new Promise<boolean>(() => {});

      const sent = runner.send("regarde");
      await vi.advanceTimersByTimeAsync(PEOPLE_PATIENCE_MS + 10);
      await sent;

      expect(api.log.find((l) => l.startsWith("result c1"))).toMatch(/^result c1 ok ok\n\[note: a file the user added \(charte\.pdf\) is still uploading; the changes of this call, if any, are saved/);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not wait for a small upload either, which shows no progress", async () => {
    vi.useFakeTimers();
    try {
      const api = new FakeApi([
        { messages: [msg("assistant", { tool_calls: [call("c1", "shell_exec")] })], status: "running" },
        { messages: [msg("assistant", { content: "Vu." })], status: "done" },
      ]);
      const { runner, publisher } = setup(api, async () => ({ content: "ok", status: "ok" }));
      const small = publisher as unknown as { agentPending: boolean; uploading: boolean; state: SaveState; publish: () => Promise<boolean> };
      small.agentPending = false;
      small.uploading = true;
      small.state = { kind: "saving", revision: 1 };
      small.publish = () => new Promise<boolean>(() => {});

      const sent = runner.send("regarde");
      await vi.advanceTimersByTimeAsync(PEOPLE_PATIENCE_MS + 10);
      await sent;

      expect(api.log.find((l) => l.startsWith("result c1"))).toMatch(/^result c1 ok ok\n\[note: a file the user added is still uploading;/);
    } finally {
      vi.useRealTimers();
    }
  });

  it("waits for a slow publication that is no upload, and says it failed", async () => {
    vi.useFakeTimers();
    try {
      const api = new FakeApi([
        { messages: [msg("assistant", { tool_calls: [call("c1", "shell_exec")] })], status: "running" },
        { messages: [msg("assistant", { content: "Vu." })], status: "done" },
      ]);
      const { runner, publisher } = setup(api, async () => ({ content: "ok", status: "ok" }));
      const slow = publisher as unknown as { agentPending: boolean; state: SaveState; publish: () => Promise<boolean> };
      slow.agentPending = false;
      slow.state = { kind: "saving", revision: 1 };
      slow.publish = () =>
        new Promise<boolean>((resolve) =>
          setTimeout(() => {
            slow.state = { kind: "unsaved", revision: 1, reason: "le serveur est injoignable", code: "network" };
            resolve(false);
          }, PEOPLE_PATIENCE_MS * 3),
        );

      const sent = runner.send("regarde");
      await vi.advanceTimersByTimeAsync(PEOPLE_PATIENCE_MS + 10);
      expect(api.log.some((l) => l.startsWith("result c1"))).toBe(false);
      await vi.advanceTimersByTimeAsync(PEOPLE_PATIENCE_MS * 3);
      await sent;

      const result = api.log.find((l) => l.startsWith("result c1"))!;
      expect(result).toContain("could not be saved: le serveur est injoignable");
      expect(result).not.toContain("still uploading");
    } finally {
      vi.useRealTimers();
    }
  });

  it("waits for the publication when the agent changed a file", async () => {
    const api = new FakeApi([
      { messages: [msg("assistant", { tool_calls: [call("c1", "write_file")] })], status: "running" },
      { messages: [msg("assistant", { content: "Vu." })], status: "done" },
    ]);
    const { runner, publisher } = setup(api, async () => ({ content: "ok", status: "ok" }));
    let release: (saved: boolean) => void = () => {};
    const agent = publisher as unknown as { agentPending: boolean; publish: () => Promise<boolean> };
    agent.agentPending = true;
    agent.publish = () => new Promise<boolean>((resolve) => (release = resolve));

    const sent = runner.send("écris");
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(api.log.some((l) => l.startsWith("result c1"))).toBe(false);
    release(true);
    await sent;

    expect(api.log).toContain("result c1 ok ok");
  });

  it("hands the model a script the shell stopped past its timeout, and goes on", async () => {
    const api = new FakeApi([
      { messages: [msg("assistant", { tool_calls: [call("c1", "shell_exec")] })], status: "running" },
      { messages: [msg("assistant", { content: "Le script a été arrêté." })], status: "done" },
    ]);
    const { runner, view } = setup(api, async () => {
      throw new HardnessInterrupted("the script ran past its timeout");
    });

    await runner.send("lance amatl");

    expect(api.log).toEqual([
      "start lance amatl",
      "step",
      "publish",
      "result c1 error error: the script ran past its timeout. The shell was restarted from the state before the call: nothing this call wrote was kept.",
      "step",
    ]);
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

const interaction = (status: Interaction["status"], extra: Partial<Interaction> = {}): Interaction => ({
  id: "t1/1/q1",
  turn_id: "t1",
  call_id: "q1",
  extension: "qcm",
  tool: "ask",
  renderer_version: "1.0.0",
  blocking: true,
  request: {},
  status,
  ...extra,
});

describe("TurnRunner and interactions (EXT-04)", () => {
  it("runs the other calls of an answer that waits, then stops until the answer resumes it once", async () => {
    const api = new FakeApi([
      {
        messages: [msg("assistant", { tool_calls: [call("q1", "qcm_ask", "interaction", "{}", "qcm"), call("c1", "write_file")] })],
        interactions: [interaction("pending")],
        status: "waiting_interaction",
      },
      { messages: [msg("assistant", { content: "Merci." })], status: "done" },
    ]);
    const { runner, view } = setup(api, async () => ({ content: "wrote", status: "ok" }));

    await runner.send("qcm");
    // The local call ran, the request was left to the user, no step was asked.
    expect(api.log).toEqual(["start qcm", "step", "publish", "result c1 ok wrote"]);
    expect(view.interactions.map((i) => i.status)).toEqual(["pending"]);
    expect(runner.turn?.status).toBe("waiting_interaction");
    expect(runner.looping).toBe(false);

    // The answer makes the turn run: resume drives it to its end.
    runner.adopt(turn("running"));
    await Promise.all([runner.resume(), runner.resume()]);
    expect(api.log.filter((l) => l === "step")).toHaveLength(2);
    expect(runner.turn?.status).toBe("done");
  });

  it("keeps driving when the answer lands while the other calls still run", async () => {
    const api = new FakeApi([
      {
        messages: [msg("assistant", { tool_calls: [call("q1", "qcm_ask", "interaction", "{}", "qcm"), call("c1", "shell_exec")] })],
        status: "waiting_interaction",
      },
      { messages: [msg("assistant", { content: "Fin." })], status: "done" },
    ]);
    let runner!: TurnRunner;
    ({ runner } = setup(api, async () => {
      // The user answers while the script runs.
      runner.adopt(turn("running"));
      return { content: "ok", status: "ok" };
    }));
    await runner.send("go");
    expect(api.log.filter((l) => l === "step")).toHaveLength(2);
    expect(runner.turn?.status).toBe("done");
  });

  it("does nothing on resume when the turn does not run", async () => {
    const api = new FakeApi([]);
    const { runner } = setup(api, async () => ({ content: "", status: "ok" }));
    runner.adopt(turn("waiting_interaction"));
    await runner.resume();
    expect(api.log).toEqual([]);
  });

  it("stops a turn that waits: the server closes it", async () => {
    const api = new FakeApi([]);
    const { runner } = setup(api, async () => ({ content: "", status: "ok" }));
    runner.adopt(turn("waiting_interaction"));
    await runner.stop();
    expect(api.log).toEqual(["stop"]);
    expect(runner.turn?.status).toBe("interrupted");
  });

  it("runs a local tool of an extension in its frame, and asks for the compaction before each step", async () => {
    const api = new FakeApi([
      { messages: [msg("assistant", { tool_calls: [call("c1", "notes_count", "local", "{}", "notes")] })], status: "running" },
      { messages: [msg("assistant", { content: "Fait." })], status: "done" },
    ]);
    const ran: string[] = [];
    const { runner } = setup(api, async () => ({ content: "shell", status: "ok" }), {
      deps: {
        runExtension: async (c) => {
          ran.push(`${c.extension}:${c.name}`);
          return { content: "3", status: "ok" };
        },
        beforeStep: async () => {
          api.log.push("compaction");
        },
      },
    });
    await runner.send("compte");
    expect(ran).toEqual(["notes:notes_count"]);
    expect(api.log).toEqual(["start compte", "compaction", "step", "publish", "result c1 ok 3", "compaction", "step"]);
  });
});

describe("TurnRunner and server actions (SRV-04, AC-11)", () => {
  const external: Tool = {
    spec: { name: "mail_send", description: "", parameters: {} },
    side: "server",
    remote: { name: "mail_send", plugin: "mail", effects: ["transmit"], destinations: ["smtp.exemple.fr"] },
    confirm: true,
  };
  const steps = (): Step[] => [
    { messages: [msg("assistant", { tool_calls: [call("c1", "mail_send", "server")] })], status: "running" },
    { messages: [msg("assistant", { content: "Fin." })], status: "done" },
  ];
  const deps = (decisions: Confirmation[], asked: ConfirmRequest[]): Partial<TurnDeps> => ({
    tool: (name) => (name === "mail_send" ? external : undefined),
    confirm: async (request) => {
      asked.push(request);
      const decision = decisions.shift();
      if (!decision) throw new Error("no more decisions");
      return decision;
    },
  });

  it("invokes an action that needs it only once the user allowed it", async () => {
    const api = new FakeApi(steps());
    const asked: ConfirmRequest[] = [];
    const { runner } = setup(api, async () => ({ content: "", status: "ok" }), { deps: deps(["allow"], asked) });
    await runner.send("envoie");
    expect(asked).toHaveLength(1);
    expect(asked[0].retry).toBe(false);
    expect(api.log).toEqual(["start envoie", "step", "invoke c1 confirmed", "step"]);
  });

  it("records the refusal and does not invoke", async () => {
    const api = new FakeApi(steps());
    const { runner, view } = setup(api, async () => ({ content: "", status: "ok" }), { deps: deps(["decline"], []) });
    await runner.send("envoie");
    expect(api.log).toEqual(["start envoie", "step", "decline c1", "step"]);
    expect(view.messages.find((m) => m.tool_call_id === "c1")?.tool_status).toBe("refused");
  });

  it("never sends again on its own after a lost connection: it asks the user again", async () => {
    const api = new FakeApi(steps());
    api.invokes = [new ApiError(0, { code: "network", message: "coupé" }), { status: "unknown" }];
    const asked: ConfirmRequest[] = [];
    const { runner, view } = setup(api, async () => ({ content: "", status: "ok" }), { deps: deps(["allow", "allow"], asked) });
    await runner.send("envoie");
    // One invoke per decision of the user, and the second ask says why.
    expect(api.log.filter((l) => l.startsWith("invoke"))).toEqual(["invoke c1 confirmed", "invoke c1 confirmed"]);
    expect(asked.map((a) => a.retry)).toEqual([false, true]);
    expect(view.messages.find((m) => m.tool_call_id === "c1")?.tool_status).toBe("unknown");
  });

  it("does not ask again when the user declines after a lost connection", async () => {
    const api = new FakeApi(steps());
    api.invokes = [new ApiError(0, { code: "network", message: "coupé" })];
    const { runner } = setup(api, async () => ({ content: "", status: "ok" }), { deps: deps(["allow", "decline"], []) });
    await runner.send("envoie");
    expect(api.log).toEqual(["start envoie", "step", "invoke c1 confirmed", "decline c1", "step"]);
  });

  it("shows an unknown result as it is and goes on, without replay", async () => {
    const api = new FakeApi([
      { messages: [msg("assistant", { tool_calls: [call("c1", "render_pdf", "server")] })], status: "running" },
      { messages: [msg("assistant", { content: "Fin." })], status: "done" },
    ]);
    api.invokes = [{ status: "unknown" }];
    const { runner, view } = setup(api, async () => ({ content: "", status: "ok" }));
    await runner.send("pdf");
    expect(api.log.filter((l) => l.startsWith("invoke"))).toEqual(["invoke c1"]);
    expect(view.messages.find((m) => m.tool_call_id === "c1")?.tool_status).toBe("unknown");
    expect(runner.turn?.status).toBe("done");
  });

  it("hands the files a server tool produced to the view", async () => {
    const api = new FakeApi([
      { messages: [msg("assistant", { tool_calls: [call("c1", "render_pdf", "server")] })], status: "running" },
      { messages: [msg("assistant", { content: "Fin." })], status: "done" },
    ]);
    api.invokes = [{ files: [{ name: "rapport.pdf", media_type: "application/pdf", data: "JVBERi0=" }] }];
    const { runner, view } = setup(api, async () => ({ content: "", status: "ok" }));
    await runner.send("pdf");
    expect(view.files.map((f) => f.name)).toEqual(["rapport.pdf"]);
  });

  it("a stop while the user decides closes the turn and invokes nothing", async () => {
    const api = new FakeApi(steps());
    let asking!: () => void;
    const asked = new Promise<void>((resolve) => (asking = resolve));
    const { runner } = setup(api, async () => ({ content: "", status: "ok" }), {
      deps: {
        tool: () => external,
        confirm: (request) =>
          new Promise((_, reject) => {
            asking();
            request.signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
          }),
      },
    });
    const sending = runner.send("envoie");
    await asked;
    await runner.stop();
    await sending;
    expect(api.log).toEqual(["start envoie", "step", "stop"]);
  });
});
