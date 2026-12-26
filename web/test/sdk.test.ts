// The public SDK of the extensions, in a fake frame: the hello is said
// again until the host answers, and only the first welcome counts.
import { afterEach, describe, expect, it, vi } from "vitest";

type Listener = (event: { source: unknown; data: unknown }) => void;

describe("connect", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.resetModules();
    delete (globalThis as any).window;
    delete (globalThis as any).document;
  });

  it("says hello again until the host answers", async () => {
    vi.useFakeTimers();
    const posted: any[] = [];
    const listeners: Listener[] = [];
    const parent = { postMessage: (message: unknown) => posted.push(message) };
    (globalThis as any).window = { parent, addEventListener: (_: string, l: Listener) => listeners.push(l) };
    const { connect } = await import("../../sdk/extension/src/index");

    const connecting = connect({ timeoutMs: 5000 });
    expect(posted.filter((m) => m.type === "hello")).toHaveLength(1);

    // The host did not know the frame yet: the first hellos are lost.
    await vi.advanceTimersByTimeAsync(400);
    const hellos = posted.filter((m) => m.type === "hello").length;
    expect(hellos).toBeGreaterThan(2);

    // Another window cannot welcome the frame.
    for (const l of listeners) l({ source: {}, data: { lightness: 1, type: "welcome", context: { mode: "background", capabilities: [] } } });
    const welcome = { lightness: 1, type: "welcome", context: { extension: "probe", mode: "background", capabilities: ["tools"] } };
    for (const l of listeners) l({ source: parent, data: welcome });
    const lightness = await connecting;
    expect(lightness.context.extension).toBe("probe");

    // Once welcomed, the hello stops, and a later welcome changes nothing.
    await vi.advanceTimersByTimeAsync(5000);
    expect(posted.filter((m) => m.type === "hello")).toHaveLength(hellos);
    for (const l of listeners) l({ source: parent, data: { ...welcome, context: { extension: "other", mode: "panel", capabilities: [] } } });
    expect(lightness.context.extension).toBe("probe");
  });

  it("gives the height of a shown frame before saying it is ready", async () => {
    const posted: any[] = [];
    const listeners: Listener[] = [];
    const parent = { postMessage: (message: unknown) => posted.push(message) };
    (globalThis as any).window = { parent, innerHeight: 80, addEventListener: (_: string, l: Listener) => listeners.push(l) };
    const root = { scrollHeight: 307, offsetHeight: 80 };
    (globalThis as any).document = { documentElement: root };
    const { connect } = await import("../../sdk/extension/src/index");

    const connecting = connect({ timeoutMs: 5000 });
    const interaction = { id: "i1", tool: "ask", status: "pending", request: {} };
    const welcome = { lightness: 1, type: "welcome", context: { extension: "rating", mode: "interaction", capabilities: ["interactions"], interaction } };
    for (const l of listeners) l({ source: parent, data: welcome });
    const lightness = await connecting;

    const renders: unknown[] = [];
    lightness.onInteraction("ask", (shown) => {
      renders.push(shown);
    });
    await vi.waitFor(() => expect(posted.some((m) => m.type === "ready")).toBe(true));

    const order = posted.filter((m) => m.type === "resize" || m.type === "ready").map((m) => m.type);
    expect(order).toEqual(["resize", "ready"]);
    expect(posted.find((m) => m.type === "resize").height).toBe(307);
    expect(renders).toHaveLength(1);

    // The frame has that height now, and scrollHeight cannot go under it: a
    // content that got shorter is measured on the root.
    Object.assign((globalThis as any).window, { innerHeight: 307 });
    root.offsetHeight = 120;
    lightness.resize();
    expect(posted.filter((m) => m.type === "resize").at(-1).height).toBe(120);
  });

  it("renders a viewer, says it is ready without a height, and renders again on the file event", async () => {
    const posted: any[] = [];
    const listeners: Listener[] = [];
    const parent = { postMessage: (message: unknown) => posted.push(message) };
    (globalThis as any).window = { parent, addEventListener: (_: string, l: Listener) => listeners.push(l) };
    (globalThis as any).document = { documentElement: { scrollHeight: 900, dataset: {}, style: {} } };
    const { connect } = await import("../../sdk/extension/src/index");

    const connecting = connect({ timeoutMs: 5000 });
    const viewer = { id: "pdf", title: "PDF", path: "rapport.pdf" };
    const welcome = { lightness: 1, type: "welcome", context: { extension: "pdf", mode: "viewer", capabilities: ["viewers", "files.read"], viewer } };
    for (const l of listeners) l({ source: parent, data: welcome });
    const lightness = await connecting;

    const renders: string[] = [];
    lightness.viewer("other", () => {
      renders.push("other");
    });
    lightness.viewer("pdf", (file) => {
      renders.push(file.path);
    });
    await vi.waitFor(() => expect(posted.some((m) => m.type === "ready")).toBe(true));
    expect(renders).toEqual(["rapport.pdf"]);

    for (const l of listeners) l({ source: parent, data: { lightness: 1, type: "event", name: "file", data: { path: "rapport.pdf" } } });
    await vi.waitFor(() => expect(renders).toHaveLength(2));
    lightness.resize(400);
    expect(posted.filter((m) => m.type === "resize")).toEqual([]);
    expect(posted.filter((m) => m.type === "ready")).toHaveLength(1);

    // The bytes come in base64 and are given decoded.
    const reading = lightness.files.readBytes("rapport.pdf");
    const request = posted.find((m) => m.type === "request" && m.method === "files.readBytes");
    expect(request.params).toEqual({ path: "rapport.pdf" });
    for (const l of listeners) l({ source: parent, data: { lightness: 1, type: "response", id: request.id, ok: true, result: "JVBERv8=" } });
    expect([...(await reading)]).toEqual([0x25, 0x50, 0x44, 0x46, 0xff]);

    const previewing = lightness.files.preview("site/index.html");
    const asked = posted.find((m) => m.type === "request" && m.method === "files.preview");
    for (const l of listeners) l({ source: parent, data: { lightness: 1, type: "response", id: asked.id, ok: false, error: { code: "capability_denied", message: "non" } } });
    await expect(previewing).rejects.toMatchObject({ code: "capability_denied" });
  });
});
