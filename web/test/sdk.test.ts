// The public SDK of the extensions, in a fake frame: the hello is said
// again until the host answers, and only the first welcome counts.
import { afterEach, describe, expect, it, vi } from "vitest";

type Listener = (event: { source: unknown; data: unknown }) => void;

describe("connect", () => {
  afterEach(() => {
    vi.useRealTimers();
    delete (globalThis as any).window;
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
});
