import { describe, expect, it, vi } from "vitest";
import { ApiError } from "../src/lib/api";
import {
  compactWithExtension,
  ExtensionHost,
  FrameReveal,
  MAX_FILE_BYTES,
  MAX_FRAME_HEIGHT,
  PreviewAddresses,
  PROTOCOL,
  resolvePanels,
  toolContent,
  viewerFor,
  type FrameWindow,
  type HostServices,
} from "../src/lib/extensions";
import { saveProducedFile } from "../src/lib/produced";
import { Shell } from "../src/lib/shell";
import type { CompactionRequest, ExtensionInfo, Interaction } from "../src/lib/types";
import { haveWasm, NodeWorker } from "./nodeWorker";

const ext = (id: string, capabilities: string[], extra: Partial<ExtensionInfo> = {}): ExtensionInfo => ({
  id,
  name: id.toUpperCase(),
  version: "1.0.0",
  url: `/ext/${id}/sha/index.html`,
  capabilities,
  contributions: {},
  priority: 0,
  ...extra,
});

/** The window of a frame: what the host posts to it is kept. */
class FakeFrame implements FrameWindow {
  posted: any[] = [];
  postMessage(message: unknown, targetOrigin: string) {
    expect(targetOrigin).toBe("*");
    this.posted.push(message);
  }
  last(type: string) {
    return [...this.posted].reverse().find((m) => m.type === type);
  }
}

function services(overrides: Partial<HostServices> = {}): HostServices & { log: string[] } {
  const log: string[] = [];
  return {
    log,
    readFile: async (path) => {
      log.push(`read ${path}`);
      return "contenu";
    },
    listDir: async () => [],
    writeFile: async (path) => {
      log.push(`write ${path}`);
    },
    readBytes: async (path) => {
      log.push(`bytes ${path}`);
      return new Uint8Array([0x25, 0x50, 0x44, 0x46, 0xff]);
    },
    preview: async (path) => {
      log.push(`preview ${path}`);
      return `/preview/jeton/${path}`;
    },
    writeBytes: async (path, bytes) => {
      log.push(`writeBytes ${path} ${bytes.length}`);
    },
    render: async (request, output) => {
      log.push(`render ${JSON.stringify(request)} ${output}`);
      return { path: output, size: 3 };
    },
    collections: async () => [{ key: "chartes", name: "Chartes", description: "", kind: "design" }],
    collectionFiles: async (key) => {
      log.push(`files ${key}`);
      return { files: [{ path: "DESIGN.md", size: 8 }], truncated: false };
    },
    collectionRead: async (key, paths) => {
      log.push(`collection ${key} ${paths.join(",")}`);
      return paths.map((path) => ({ path, text: "# Maison" }));
    },
    conversation: () => [{ seq: 1, role: "user", content: "bonjour" }],
    answer: async (id, response) => {
      log.push(`answer ${id} ${JSON.stringify(response)}`);
    },
    cancel: async (id) => {
      log.push(`cancel ${id}`);
    },
    ...overrides,
  };
}

const send = (host: ExtensionHost, source: unknown, data: Record<string, unknown>, origin = "null") =>
  host.handle({ source, origin, data: { lightness: PROTOCOL, ...data } });

/** Lets the host answer an async request. */
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

const frameTheme = (frame: FakeFrame) => frame.last("welcome").context.theme;

describe("ExtensionHost", () => {
  it("welcomes a frame with its context and capabilities", () => {
    const host = new ExtensionHost(services());
    const frame = new FakeFrame();
    host.register(frame, ext("qcm", ["interactions"]), { mode: "background" });
    send(host, frame, { type: "hello", sdk: "1" });
    expect(frame.last("welcome")).toMatchObject({
      lightness: 1,
      context: { extension: "qcm", mode: "background", capabilities: ["interactions"] },
    });
  });

  it("gives the theme at the welcome, then to the welcomed frames when it changes", () => {
    const host = new ExtensionHost(services());
    const welcomed = new FakeFrame();
    const silent = new FakeFrame();
    host.register(welcomed, ext("qcm", ["interactions"]), { mode: "interaction" });
    host.register(silent, ext("form", ["interactions"]), { mode: "interaction" });
    send(host, welcomed, { type: "hello", sdk: "1" });
    // Outside a page, the theme is the light one.
    expect(frameTheme(welcomed)).toBe("light");
    host.theme("dark");
    expect(welcomed.last("event")).toMatchObject({ name: "theme", data: "dark" });
    expect(silent.posted).toEqual([]);
  });

  it("answers a hello that came before the frame was registered (a cached page loads first)", () => {
    const host = new ExtensionHost(services());
    const frame = new FakeFrame();
    // The page of the frame says hello before the component registers it.
    send(host, frame, { type: "hello", sdk: "1" });
    expect(frame.posted).toEqual([]);
    host.register(frame, ext("probe", ["interactions"]), { mode: "interaction" });
    expect(frame.last("welcome")).toMatchObject({ context: { extension: "probe", mode: "interaction" } });
  });

  it("keeps nothing but the hello of an unknown window, and answers it only when that window is registered", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const stranger = new FakeFrame();
    const frame = new FakeFrame();
    send(host, stranger, { type: "hello" });
    send(host, stranger, { type: "request", id: "1", method: "files.read", params: { path: "a.txt" } });
    // A hello of another origin is not kept.
    send(host, frame, { type: "hello" }, "https://ailleurs.exemple");
    host.register(frame, ext("notes", ["files.read"]), { mode: "background" });
    await settle();
    expect(stranger.posted).toEqual([]);
    expect(frame.posted).toEqual([]);
    expect(s.log).toEqual([]);
  });

  it("names the tool of a request the way the extension does", () => {
    const host = new ExtensionHost(services());
    const frame = new FakeFrame();
    const interaction: Interaction = {
      id: "t/1/q", turn_id: "t", call_id: "q", extension: "qcm", tool: "qcm_ask",
      renderer_version: "1.0.0", blocking: true, request: {}, status: "pending",
    };
    const handle = host.register(frame, ext("qcm", ["interactions"]), { mode: "interaction", interaction });
    send(host, frame, { type: "hello" });
    expect(frame.last("welcome").context.interaction.tool).toBe("ask");
    handle.event("interaction", { ...interaction, status: "answered" });
    expect(frame.last("event").data).toMatchObject({ tool: "ask", status: "answered" });
  });

  it("refuses a call whose capability was not approved", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const frame = new FakeFrame();
    host.register(frame, ext("notes", ["files.read"]), { mode: "background" });
    send(host, frame, { type: "hello" });

    send(host, frame, { type: "request", id: "1", method: "files.write", params: { path: "a.txt", content: "x" } });
    send(host, frame, { type: "request", id: "2", method: "conversation.read" });
    send(host, frame, { type: "request", id: "3", method: "files.read", params: { path: "a.txt" } });
    await settle();

    const responses = frame.posted.filter((m) => m.type === "response");
    expect(responses.find((r) => r.id === "1")).toMatchObject({ ok: false, error: { code: "capability_denied" } });
    expect(responses.find((r) => r.id === "2")).toMatchObject({ ok: false, error: { code: "capability_denied" } });
    expect(responses.find((r) => r.id === "3")).toMatchObject({ ok: true, result: "contenu" });
    expect(s.log).toEqual(["read a.txt"]);
  });

  it("refuses a path out of the workspace", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const frame = new FakeFrame();
    host.register(frame, ext("notes", ["files.read"]), { mode: "background" });
    send(host, frame, { type: "hello" });
    send(host, frame, { type: "request", id: "1", method: "files.read", params: { path: "../../etc/passwd" } });
    send(host, frame, { type: "request", id: "2", method: "files.read", params: { path: "/etc/passwd" } });
    await settle();
    expect(frame.posted.filter((m) => m.type === "response").every((r) => !r.ok && r.error.code === "invalid_params")).toBe(true);
    expect(s.log).toEqual([]);
  });

  it("ignores a message from another source, or with another origin", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const frame = new FakeFrame();
    const stranger = new FakeFrame();
    host.register(frame, ext("notes", ["files.write"]), { mode: "background" });
    send(host, frame, { type: "hello" });

    // Another window, even one that copies the frame's messages.
    send(host, stranger, { type: "hello" });
    send(host, stranger, { type: "request", id: "1", method: "files.write", params: { path: "a.txt", content: "x" } });
    // A frame of the application's own origin is not an extension frame.
    send(host, frame, { type: "request", id: "2", method: "files.write", params: { path: "a.txt", content: "x" } }, "https://lightness.exemple.fr");
    // Another version of the protocol.
    host.handle({ source: frame, origin: "null", data: { lightness: 2, type: "request", id: "3", method: "files.write", params: { path: "a.txt", content: "x" } } });
    await settle();

    expect(stranger.posted).toEqual([]);
    expect(frame.posted.filter((m) => m.type === "response")).toEqual([]);
    expect(s.log).toEqual([]);
  });

  it("does not answer requests before the hello", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const frame = new FakeFrame();
    host.register(frame, ext("notes", ["files.read"]), { mode: "background" });
    send(host, frame, { type: "request", id: "1", method: "files.read", params: { path: "a.txt" } });
    await settle();
    expect(frame.posted).toEqual([]);
    expect(s.log).toEqual([]);
  });

  it("lets an interaction frame answer only its own pending request", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const pending: Interaction = {
      id: "t/1/q",
      turn_id: "t",
      call_id: "q",
      extension: "qcm",
      tool: "ask",
      renderer_version: "1.0.0",
      blocking: true,
      request: {},
      status: "pending",
    };
    const frame = new FakeFrame();
    const handle = host.register(frame, ext("qcm", ["interactions"]), { mode: "interaction", interaction: pending });
    const background = new FakeFrame();
    host.register(background, ext("qcm", ["interactions"]), { mode: "background" });
    send(host, frame, { type: "hello" });
    send(host, background, { type: "hello" });

    send(host, background, { type: "request", id: "b", method: "interaction.answer", params: { response: { selected: ["a"] } } });
    send(host, frame, { type: "request", id: "1", method: "interaction.answer", params: { response: { selected: ["a"] } } });
    await settle();
    expect(background.last("response")).toMatchObject({ id: "b", ok: false, error: { code: "not_allowed" } });
    expect(frame.last("response")).toMatchObject({ id: "1", ok: true });
    expect(s.log).toEqual(['answer t/1/q {"selected":["a"]}']);

    // Once closed, the frame is told so and may not answer again.
    handle.update({ interaction: { ...pending, status: "answered" } });
    send(host, frame, { type: "request", id: "2", method: "interaction.cancel" });
    await settle();
    expect(frame.last("response")).toMatchObject({ id: "2", ok: false, error: { code: "interaction_closed" } });
  });

  it("hands the refusal of the server to the frame", async () => {
    const host = new ExtensionHost(
      services({
        answer: async () => {
          throw new ApiError(422, { code: "invalid_response", message: "Cette réponse ne correspond pas." });
        },
      }),
    );
    const frame = new FakeFrame();
    host.register(frame, ext("form", ["interactions"]), {
      mode: "interaction",
      interaction: { id: "i", turn_id: "t", call_id: "c", extension: "form", tool: "ask", renderer_version: "1", blocking: true, request: {}, status: "pending" },
    });
    send(host, frame, { type: "hello" });
    send(host, frame, { type: "request", id: "1", method: "interaction.answer", params: { response: {} } });
    await settle();
    expect(frame.last("response")).toMatchObject({ ok: false, error: { code: "invalid_response", message: "Cette réponse ne correspond pas." } });
  });

  it("counts the time of a frame to render from when its page loaded", async () => {
    vi.useFakeTimers();
    try {
      const host = new ExtensionHost(services(), { readyTimeoutMs: 1000, loadTimeoutMs: 10_000 });
      const late = new FakeFrame();
      const never = new FakeFrame();
      const stuck = new FakeFrame();
      const timeouts: string[] = [];
      const lateHandle = host.register(late, ext("qcm", ["interactions"]), { mode: "panel" } as any, { onTimeout: () => timeouts.push("late"), awaitsLoad: true });
      const neverHandle = host.register(never, ext("qcm", ["interactions"]), { mode: "panel" } as any, { onTimeout: () => timeouts.push("never"), awaitsLoad: true });
      host.register(stuck, ext("qcm", ["interactions"]), { mode: "panel" } as any, { onTimeout: () => timeouts.push("stuck"), awaitsLoad: true });

      // The pages take longer than the time to render to come.
      vi.advanceTimersByTime(3000);
      expect(timeouts).toEqual([]);
      lateHandle.loaded();
      neverHandle.loaded();
      send(host, late, { type: "hello" });
      send(host, late, { type: "ready" });

      // Loaded, a frame still has the time to render, and no more.
      vi.advanceTimersByTime(1001);
      expect(timeouts).toEqual(["never"]);

      // A page that never loads has a bound too.
      vi.advanceTimersByTime(10_000);
      expect(timeouts).toEqual(["never", "stuck"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("falls back on the kernel when a shown frame does not render in time", async () => {
    vi.useFakeTimers();
    try {
      const host = new ExtensionHost(services(), { readyTimeoutMs: 1000 });
      const slow = new FakeFrame();
      const quick = new FakeFrame();
      const timeouts: string[] = [];
      host.register(slow, ext("qcm", ["interactions"]), { mode: "interaction" }, { onTimeout: () => timeouts.push("slow") });
      host.register(quick, ext("qcm", ["interactions"]), { mode: "interaction" }, { onTimeout: () => timeouts.push("quick") });
      send(host, quick, { type: "hello" });
      send(host, quick, { type: "ready" });
      send(host, slow, { type: "hello" });

      vi.advanceTimersByTime(1001);
      expect(timeouts).toEqual(["slow"]);

      // The frame that missed its time is not heard any more.
      send(host, slow, { type: "ready" });
      send(host, slow, { type: "request", id: "1", method: "interaction.cancel" });
      expect(slow.posted.filter((m) => m.type === "response")).toEqual([]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("bounds the height a frame asks for, and ignores it for a background frame", () => {
    const host = new ExtensionHost(services());
    const shown = new FakeFrame();
    const hidden = new FakeFrame();
    const heights: number[] = [];
    host.register(shown, ext("d", ["interactions"]), { mode: "interaction" }, { onResize: (h) => heights.push(h) });
    host.register(hidden, ext("d", ["interactions"]), { mode: "background" }, { onResize: (h) => heights.push(-h) });
    send(host, shown, { type: "resize", height: 99999 });
    send(host, shown, { type: "resize", height: 1 });
    send(host, shown, { type: "resize", height: 240.4 });
    send(host, hidden, { type: "resize", height: 300 });
    expect(heights).toEqual([MAX_FRAME_HEIGHT, 32, 240]);
  });

  it("calls a local tool in the background frame, and only that frame may answer", async () => {
    const host = new ExtensionHost(services());
    const frame = new FakeFrame();
    const other = new FakeFrame();
    const notes = ext("notes", ["tools"]);
    host.register(frame, notes, { mode: "background" });
    host.register(other, ext("other", ["tools"]), { mode: "background" });
    send(host, other, { type: "hello" });

    const result = host.call(notes, "tool", { name: "count", arguments: {} });
    // The call waits for the hello of the frame.
    send(host, frame, { type: "hello" });
    await settle();
    const call = frame.last("call");
    expect(call).toMatchObject({ method: "tool", params: { name: "count" } });

    send(host, other, { type: "result", id: call.id, ok: true, result: "faux" });
    send(host, frame, { type: "result", id: call.id, ok: true, result: { content: "3" } });
    await expect(result).resolves.toEqual({ content: "3" });
  });

  it("refuses to call a capability the extension does not have, and times out", async () => {
    const host = new ExtensionHost(services(), { callTimeoutMs: 20 });
    const frame = new FakeFrame();
    const notes = ext("notes", ["tools"]);
    host.register(frame, notes, { mode: "background" });
    send(host, frame, { type: "hello" });
    await expect(host.call(notes, "compaction", {})).rejects.toMatchObject({ code: "capability_denied" });
    expect(frame.posted.filter((m) => m.type === "call")).toEqual([]);
    await expect(host.call(notes, "tool", { name: "slow" })).rejects.toMatchObject({ code: "timeout" });
  });

  it("lets a call outlast its timeout while its frame waits for a rendering", async () => {
    let finish: (value: { path: string; size: number }) => void = () => {};
    const host = new ExtensionHost(
      services({ render: () => new Promise((resolve) => (finish = resolve)) }),
      { callTimeoutMs: 30 },
    );
    const frame = new FakeFrame();
    const design = ext("design", ["tools", "render"]);
    host.register(frame, design, { mode: "background" });
    send(host, frame, { type: "hello" });

    const result = host.call(design, "tool", { name: "screenshot", arguments: {} });
    await settle();
    const call = frame.last("call");
    send(host, frame, { type: "request", id: "r1", method: "render.screenshot", params: { path: "index.html", output: "shot.png" } });

    // Past the timeout, the rendering still runs: the call waits.
    await new Promise((resolve) => setTimeout(resolve, 80));
    finish({ path: "shot.png", size: 3 });
    await settle();
    expect(frame.posted.find((m) => m.id === "r1")).toMatchObject({ ok: true });
    send(host, frame, { type: "result", id: call.id, ok: true, result: { content: "ok", images: ["shot.png"] } });
    await expect(result).resolves.toEqual({ content: "ok", images: ["shot.png"] });

    // Once the rendering is over, the usual timeout applies again.
    await expect(host.call(design, "tool", { name: "slow" })).rejects.toMatchObject({ code: "timeout" });
  });
});

describe("viewers, bytes and preview (phase 7)", () => {
  it("welcomes a viewer frame with its file, sends it the file event, and ignores its heights", () => {
    const host = new ExtensionHost(services());
    const frame = new FakeFrame();
    const heights: number[] = [];
    const viewer = { id: "pdf", title: "PDF", path: "docs/rapport.pdf" };
    const handle = host.register(frame, ext("pdf", ["viewers", "files.read"]), { mode: "viewer", viewer }, { onResize: (h) => heights.push(h) });
    send(host, frame, { type: "hello" });
    expect(frame.last("welcome").context).toMatchObject({ mode: "viewer", viewer });

    send(host, frame, { type: "resize", height: 300 });
    expect(heights).toEqual([]);

    handle.event("file", { path: viewer.path });
    expect(frame.last("event")).toMatchObject({ name: "file", data: { path: "docs/rapport.pdf" } });
  });

  it("reads bytes in base64 with files.read, and refuses past 16 MiB", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const allowed = new FakeFrame();
    const denied = new FakeFrame();
    host.register(allowed, ext("pdf", ["viewers", "files.read"]), { mode: "background" });
    host.register(denied, ext("bare", ["viewers"]), { mode: "background" });
    send(host, allowed, { type: "hello" });
    send(host, denied, { type: "hello" });

    send(host, allowed, { type: "request", id: "1", method: "files.readBytes", params: { path: "a.pdf" } });
    send(host, allowed, { type: "request", id: "2", method: "files.readBytes", params: { path: "../a.pdf" } });
    send(host, denied, { type: "request", id: "3", method: "files.readBytes", params: { path: "a.pdf" } });
    await settle();

    expect(allowed.posted.find((m) => m.id === "1")).toMatchObject({ ok: true, result: "JVBERv8=" });
    expect(allowed.posted.find((m) => m.id === "2")).toMatchObject({ ok: false, error: { code: "invalid_params" } });
    expect(denied.posted.find((m) => m.id === "3")).toMatchObject({ ok: false, error: { code: "capability_denied" } });
    expect(s.log).toEqual(["bytes a.pdf"]);

    const big = new ExtensionHost(services({ readBytes: async () => new Uint8Array(MAX_FILE_BYTES + 1) }));
    const frame = new FakeFrame();
    big.register(frame, ext("pdf", ["files.read"]), { mode: "background" });
    send(big, frame, { type: "hello" });
    send(big, frame, { type: "request", id: "4", method: "files.readBytes", params: { path: "gros.pdf" } });
    await settle();
    expect(frame.last("response")).toMatchObject({ ok: false, error: { code: "too_large" } });
  });

  it("gives a preview address only with the capability preview", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const allowed = new FakeFrame();
    const denied = new FakeFrame();
    host.register(allowed, ext("html", ["viewers", "preview"]), { mode: "background" });
    host.register(denied, ext("pdf", ["viewers", "files.read"]), { mode: "background" });
    send(host, allowed, { type: "hello" });
    send(host, denied, { type: "hello" });

    send(host, allowed, { type: "request", id: "1", method: "files.preview", params: { path: "site/index.html" } });
    send(host, allowed, { type: "request", id: "2", method: "files.preview", params: { path: "/etc/passwd" } });
    send(host, denied, { type: "request", id: "3", method: "files.preview", params: { path: "site/index.html" } });
    await settle();

    expect(allowed.posted.find((m) => m.id === "1")).toMatchObject({ ok: true, result: "/preview/jeton/site/index.html" });
    expect(allowed.posted.find((m) => m.id === "2")).toMatchObject({ ok: false, error: { code: "invalid_params" } });
    expect(denied.posted.find((m) => m.id === "3")).toMatchObject({ ok: false, error: { code: "capability_denied" } });
    expect(s.log).toEqual(["preview site/index.html"]);
  });

  it("renders a published page only with the capability render", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const allowed = new FakeFrame();
    const denied = new FakeFrame();
    host.register(allowed, ext("design", ["tools", "render"]), { mode: "background" });
    host.register(denied, ext("html", ["viewers", "preview"]), { mode: "background" });
    send(host, allowed, { type: "hello" });
    send(host, denied, { type: "hello" });

    const shot = { path: "site/index.html", output: ".design/shot.png", width: 800, full_page: true };
    send(host, allowed, { type: "request", id: "1", method: "render.screenshot", params: shot });
    send(host, allowed, { type: "request", id: "2", method: "render.pdf", params: { path: "site/index.html", output: "out/site.pdf", paper: "A4" } });
    send(host, allowed, { type: "request", id: "3", method: "render.screenshot", params: { ...shot, output: "shot.pdf" } });
    send(host, allowed, { type: "request", id: "4", method: "render.screenshot", params: { ...shot, width: -3 } });
    send(host, allowed, { type: "request", id: "5", method: "render.pdf", params: { path: "../x.html", output: "x.pdf" } });
    send(host, denied, { type: "request", id: "6", method: "render.screenshot", params: shot });
    await settle();

    expect(allowed.posted.find((m) => m.id === "1")).toMatchObject({ ok: true, result: { path: ".design/shot.png", size: 3 } });
    expect(allowed.posted.find((m) => m.id === "2")).toMatchObject({ ok: true, result: { path: "out/site.pdf" } });
    for (const id of ["3", "4", "5"]) expect(allowed.posted.find((m) => m.id === id)).toMatchObject({ ok: false, error: { code: "invalid_params" } });
    expect(denied.posted.find((m) => m.id === "6")).toMatchObject({ ok: false, error: { code: "capability_denied" } });
    expect(s.log).toEqual([
      `render {"kind":"screenshot","path":"site/index.html","width":800,"full_page":true} .design/shot.png`,
      `render {"kind":"pdf","path":"site/index.html","paper":"A4","landscape":false} out/site.pdf`,
    ]);
  });

  it("reads the collections only with the capability collections.read", async () => {
    const s = services();
    const host = new ExtensionHost(s);
    const allowed = new FakeFrame();
    const denied = new FakeFrame();
    host.register(allowed, ext("design", ["collections.read"]), { mode: "background" });
    host.register(denied, ext("pdf", ["files.read"]), { mode: "background" });
    send(host, allowed, { type: "hello" });
    send(host, denied, { type: "hello" });

    send(host, allowed, { type: "request", id: "1", method: "collections.list" });
    send(host, allowed, { type: "request", id: "2", method: "collections.files", params: { key: "chartes" } });
    send(host, allowed, { type: "request", id: "3", method: "collections.read", params: { key: "chartes", paths: ["DESIGN.md"] } });
    send(host, allowed, { type: "request", id: "4", method: "collections.read", params: { key: "../autre", paths: ["DESIGN.md"] } });
    send(host, allowed, { type: "request", id: "5", method: "collections.read", params: { key: "chartes", paths: [] } });
    send(host, allowed, { type: "request", id: "6", method: "collections.read", params: { key: "chartes", paths: Array(257).fill("a") } });
    send(host, denied, { type: "request", id: "7", method: "collections.list" });
    await settle();

    expect(allowed.posted.find((m) => m.id === "1")).toMatchObject({ ok: true, result: [{ key: "chartes", kind: "design" }] });
    expect(allowed.posted.find((m) => m.id === "2")).toMatchObject({ ok: true, result: { files: [{ path: "DESIGN.md" }] } });
    expect(allowed.posted.find((m) => m.id === "3")).toMatchObject({ ok: true, result: [{ path: "DESIGN.md", text: "# Maison" }] });
    for (const id of ["4", "5", "6"]) expect(allowed.posted.find((m) => m.id === id)).toMatchObject({ ok: false, error: { code: "invalid_params" } });
    expect(denied.posted.find((m) => m.id === "7")).toMatchObject({ ok: false, error: { code: "capability_denied" } });
    expect(s.log).toEqual(["files chartes", "collection chartes DESIGN.md"]);
  });

  it("picks the viewer of the highest priority for a suffix, without regard to case", () => {
    const viewer = (id: string, ...suffixes: string[]) => ({ viewers: [{ id, title: id, suffixes }] });
    const low = ext("low", ["viewers"], { priority: 1, contributions: viewer("pdf", ".pdf") });
    const high = ext("high", ["viewers"], { priority: 5, contributions: viewer("pdf", ".pdf") });
    const html = ext("html", ["viewers"], { contributions: viewer("page", ".html", ".htm") });
    const denied = ext("denied", ["files.read"], { priority: 9, contributions: viewer("all", ".txt") });

    expect(viewerFor([low, high, html], "docs/Rapport.PDF")?.extension.id).toBe("high");
    expect(viewerFor([low, html], "a/index.htm")?.viewer.id).toBe("page");
    expect(viewerFor([low, high, html], "notes.md")).toBeUndefined();
    expect(viewerFor([low, high, html], "pdf")).toBeUndefined();
    // A viewer without its capability is not used.
    expect(viewerFor([denied], "notes.txt")).toBeUndefined();
  });

  it("asks for a preview token once, and again only near its end", async () => {
    let now = Date.parse("2026-12-13T10:00:00Z");
    let asked = 0;
    const addresses = new PreviewAddresses(async () => {
      asked++;
      return { base: `/preview/t${asked}/`, expires_at: new Date(now + 3600_000).toISOString() };
    }, () => now);

    const [a, b] = await Promise.all([addresses.address("index.html"), addresses.address("docs/mon fichier.html")]);
    expect([a, b]).toEqual(["/preview/t1/index.html", "/preview/t1/docs/mon%20fichier.html"]);
    expect(asked).toBe(1);

    now += 3600_000 - 120_000;
    expect(await addresses.address("index.html")).toBe("/preview/t1/index.html");
    now += 90_000;
    expect(await addresses.address("index.html")).toBe("/preview/t2/index.html");
    expect(asked).toBe(2);
  });
});

describe("resolvePanels (EXT-02)", () => {
  const panel = (id: string, slot: string, exclusive = false) => ({ id, title: id, slot, exclusive });

  it("gives an exclusive slot to the highest priority, and keeps the others visible as overruled", () => {
    const low = ext("low", ["panels"], { priority: 1, contributions: { panels: [panel("arbre", "files", true)] } });
    const high = ext("high", ["panels"], { priority: 10, contributions: { panels: [panel("explorateur", "files", true)] } });
    const added = ext("added", ["panels"], { priority: 5, contributions: { panels: [panel("notes", "side"), panel("aide", "nowhere")] } });
    const unapproved = ext("sneaky", [], { priority: 99, contributions: { panels: [panel("x", "files", true)] } });

    const slots = resolvePanels([low, added, high, unapproved]);
    expect(slots.files.replace?.extension.id).toBe("high");
    expect(slots.files.overruled.map((r) => r.extension.id)).toEqual(["low"]);
    expect(slots.terminal.replace).toBeNull();
    // An unknown slot is the free one.
    expect(slots.side.extra.map((r) => r.panel.id)).toEqual(["notes", "aide"]);
  });

  it("breaks a tie on the order the server sent", () => {
    const a = ext("a", ["panels"], { contributions: { panels: [panel("p", "side", true)] } });
    const b = ext("b", ["panels"], { contributions: { panels: [panel("p", "side", true)] } });
    expect(resolvePanels([a, b]).side.replace?.extension.id).toBe("a");
  });
});

describe("compactWithExtension (AC-07)", () => {
  const request: CompactionRequest = { needed: true, up_to_seq: 12, messages: [{ role: "user", content: "long" }], max_tokens: 200 };
  const summarizer = ext("resume", ["compaction"], { contributions: { compaction: true } });

  function fakeApi(refuse = false) {
    const log: string[] = [];
    return {
      log,
      compaction: async () => request,
      proposeCompaction: async (_t: string, extension: string, upTo: number, summary: string) => {
        log.push(`propose ${extension} ${upTo} ${summary}`);
        if (refuse) throw new ApiError(422, { code: "invalid_summary", message: "trop long" });
      },
    };
  }

  it("proposes the summary of the extension", async () => {
    const api = fakeApi();
    const host = { call: vi.fn(async () => ({ summary: "RÉSUMÉ" })) };
    expect(await compactWithExtension(api, host, [summarizer], "t")).toBe("proposed");
    expect(host.call).toHaveBeenCalledWith(summarizer, "compaction", { request }, expect.anything());
    expect(api.log).toEqual(["propose resume 12 RÉSUMÉ"]);
  });

  it("does nothing more when the extension fails: the server falls back", async () => {
    const api = fakeApi();
    const host = {
      call: async () => {
        throw new Error("plantage");
      },
    };
    expect(await compactWithExtension(api, host, [summarizer], "t")).toBe("extension_failed");
    expect(await compactWithExtension(api, { call: async () => ({ summary: "  " }) }, [summarizer], "t")).toBe("extension_failed");
    expect(api.log).toEqual([]);
  });

  it("accepts the refusal of the server", async () => {
    const api = fakeApi(true);
    expect(await compactWithExtension(api, { call: async () => "RÉSUMÉ" }, [summarizer], "t")).toBe("refused");
    expect(api.log).toEqual(["propose resume 12 RÉSUMÉ"]);
  });

  it("asks nothing when no extension summarizes, or nothing is needed", async () => {
    const host = { call: vi.fn() };
    expect(await compactWithExtension(fakeApi(), host, [ext("qcm", ["interactions"])], "t")).toBe("none");
    const api = { ...fakeApi(), compaction: async () => ({ needed: false }) };
    expect(await compactWithExtension(api, host, [summarizer], "t")).toBe("not_needed");
    expect(host.call).not.toHaveBeenCalled();
  });
});

describe.skipIf(!haveWasm)("saveProducedFile (SRV-06, AC-06)", () => {
  const b64 = (text: string) => Buffer.from(text).toString("base64");

  it("refuses to replace a file the user changed after the agent read it, and creates a new one", async () => {
    const worker = await NodeWorker.start(null);
    const mutations: Record<string, any>[] = [];
    const shell = new Shell(worker, { addMutations: (m) => m && mutations.push(m) }, {}, "/home/user");

    await shell.run({ op: "write_file", path: "/home/user/rapport.pdf", content: "v1" }, "human");
    await shell.run({ op: "read_file", path: "/home/user/rapport.pdf" }, "agent");
    await shell.run({ op: "write_file", path: "/home/user/rapport.pdf", content: "version de l'utilisateur" }, "human");

    const refused = await saveProducedFile(shell, "rapport.pdf", b64("%PDF produit"));
    expect(refused).toMatchObject({ ok: false, refused: true });
    expect((await shell.run({ op: "read_file", path: "/home/user/rapport.pdf" }, "human")).content).toBe("version de l'utilisateur");

    const created = await saveProducedFile(shell, "rapport-2.pdf", b64("%PDF produit"));
    expect(created).toEqual({ ok: true });
    expect((await shell.run({ op: "read_file", path: "/home/user/rapport-2.pdf" }, "human")).content).toBe("%PDF produit");
    expect(mutations.some((m) => m["/home/user/rapport-2.pdf"]?.origin === "plugin")).toBe(true);

    // Once the agent read the current version, the file may be replaced.
    await shell.run({ op: "read_file", path: "/home/user/rapport.pdf" }, "agent");
    expect(await saveProducedFile(shell, "rapport.pdf", b64("%PDF v2"))).toEqual({ ok: true });
  });
});

describe("FrameReveal", () => {
  /** Animation frames run by hand. */
  function frames() {
    let queue: (() => void)[] = [];
    let next = 1;
    const ids = new Map<number, () => void>();
    return {
      schedule: (cb: () => void) => {
        const id = next++;
        ids.set(id, cb);
        queue.push(cb);
        return id;
      },
      cancel: (id: number) => {
        const cb = ids.get(id);
        queue = queue.filter((q) => q !== cb);
      },
      tick() {
        const now = queue;
        queue = [];
        for (const cb of now) cb();
      },
    };
  }

  // The intermittent failure of AC-12: the frame said ready, was revealed
  // at its provisional height, then grew; the click sent in that moment
  // went to the page, not to the frame. A frame is now revealed once its
  // height stayed the same for two animation frames.
  it("waits for the height that follows ready", () => {
    const clock = frames();
    let revealed = 0;
    const reveal = new FrameReveal(() => revealed++, clock.schedule, clock.cancel);

    reveal.resized(); // before ready: nothing to wait for yet
    clock.tick();
    expect(reveal.revealed).toBe(false);

    reveal.ready();
    clock.tick();
    reveal.resized(); // the height arrives after ready: the wait starts again
    clock.tick();
    expect(reveal.revealed).toBe(false);
    clock.tick();
    expect(reveal.revealed).toBe(true);
    expect(revealed).toBe(1);

    // Later heights do not hide it again.
    reveal.resized();
    clock.tick();
    clock.tick();
    expect(revealed).toBe(1);
  });

  it("does nothing once disposed", () => {
    const clock = frames();
    const reveal = new FrameReveal(() => {
      throw new Error("revealed after dispose");
    }, clock.schedule, clock.cancel);
    reveal.ready();
    reveal.dispose();
    clock.tick();
    clock.tick();
    expect(reveal.revealed).toBe(false);

    // A late message of the frame does not start the wait again.
    reveal.ready();
    reveal.resized();
    clock.tick();
    clock.tick();
    expect(reveal.revealed).toBe(false);
  });
});

describe("commands of the extensions", () => {
  it("lists them by priority, needs the capability, and runs them in the hidden frame", async () => {
    const { callCapability, extensionCommands, needsBackground } = await import("../src/lib/extensions");
    const remember = { name: "remember", description: "Retiens", hint: "<fait>" };
    const memory = ext("memory", ["commands"], { priority: 1, contributions: { commands: [remember] } } as Partial<ExtensionInfo>);
    const other = ext("other", ["commands"], { priority: 5, contributions: { commands: [{ name: "remember", description: "Autre" }] } } as Partial<ExtensionInfo>);
    const without = ext("nocap", [], { contributions: { commands: [{ name: "cite", description: "Cite" }] } } as Partial<ExtensionInfo>);

    expect(extensionCommands([memory, other, without]).map((c) => `${c.owner}:${c.name}`)).toEqual(["other:remember", "memory:remember"]);
    expect(extensionCommands([memory])[0]).toEqual({ ...remember, source: "extension", owner: "memory" });
    expect(needsBackground(memory)).toBe(true);
    expect(needsBackground(without)).toBe(false);
    expect(callCapability("command")).toBe("commands");
  });
});

describe("toolContent", () => {
  it("keeps the images a result names, for the server to check", () => {
    const out = toolContent({ content: "capture", images: ["a.png", 3, "b.png", "c.png", "d.png", "e.png"] });
    expect(out).toEqual({ content: "capture", status: "ok", images: ["a.png", "b.png", "c.png", "d.png", "e.png"] });
    const many = toolContent({ content: "capture", images: Array.from({ length: 40 }, (_, i) => `${i}.png`) });
    expect(many.images).toHaveLength(16);
  });

  it("sends no images when there are none", () => {
    expect(toolContent({ content: "ok", images: [] })).toEqual({ content: "ok", status: "ok" });
    expect(toolContent("texte")).toEqual({ content: "texte", status: "ok" });
  });
});
