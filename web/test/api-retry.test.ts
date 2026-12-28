import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Api, ApiError, RETRIES, type RetryNotice, retryBaseMs, setRetryBaseMs } from "../src/lib/api";

const sse = (events: string) => new Response(events, { headers: { "Content-Type": "text/event-stream" } });

describe("requests that may pass", () => {
  let base = 0;
  beforeEach(() => {
    base = retryBaseMs;
    setRetryBaseMs(1);
  });
  afterEach(() => setRetryBaseMs(base));

  it("sends a step again after a proxy gave up, and tells of each retry", async () => {
    const answers = [
      () => new Response("<html>504</html>", { status: 504 }),
      () => Promise.reject(new TypeError("Failed to fetch")),
      () => sse('event: delta\ndata: {"content":"Bonjour"}\n\nevent: done\ndata: {"turn":{"id":"t","status":"done"}}\n\n'),
    ];
    let calls = 0;
    const api = new Api("ws", "csrf", async () => answers[calls++]!());
    const retries: RetryNotice[] = [];
    let text = "";

    const outcome = await api.step("t", { onDelta: (t) => (text += t), onMessage: () => {}, onRetry: (n) => retries.push(n) });

    expect(calls).toBe(3);
    expect(text).toBe("Bonjour");
    expect(outcome.turn?.status).toBe("done");
    expect(retries.map((r) => [r.attempt, r.source, r.reason])).toEqual([
      [1, "server", "le serveur a répondu 504"],
      [2, "server", "le serveur est injoignable"],
    ]);
  });

  it("gives up after the last retry", async () => {
    let calls = 0;
    const api = new Api("ws", "csrf", async () => {
      calls++;
      return new Response("", { status: 503 });
    });

    await expect(api.step("t", { onDelta: () => {}, onMessage: () => {} })).rejects.toBeInstanceOf(ApiError);
    expect(calls).toBe(RETRIES + 1);
  });

  it("never sends again what could happen twice, nor an error of the request", async () => {
    let calls = 0;
    const api = new Api("ws", "csrf", async () => {
      calls++;
      return new Response("", { status: 504 });
    });
    await expect(api.startTurn("Bonjour", "tab")).rejects.toBeInstanceOf(ApiError);
    expect(calls).toBe(1);

    // An action a person confirmed is not sent again; a tool that needs no
    // confirmation is, and the server gives the result it has.
    calls = 0;
    await expect(api.invokeTool("t", "c", undefined, true)).rejects.toBeInstanceOf(ApiError);
    expect(calls).toBe(1);
    calls = 0;
    await expect(api.invokeTool("t", "c")).rejects.toBeInstanceOf(ApiError);
    expect(calls).toBe(RETRIES + 1);

    calls = 0;
    const refusing = new Api("ws", "csrf", async () => {
      calls++;
      return Response.json({ error: { code: "turn_not_running", message: "Ce tour n'est plus en cours." } }, { status: 409 });
    });
    await expect(refusing.step("t", { onDelta: () => {}, onMessage: () => {} })).rejects.toMatchObject({ status: 409 });
    expect(calls).toBe(1);
  });

  it("hands over the retries of the provider the server announces", async () => {
    const api = new Api("ws", "csrf", async () =>
      sse(
        'event: delta\ndata: {"retry":{"attempt":1,"of":4,"delay_ms":2000,"reason":"le fournisseur est indisponible (HTTP 503)"}}\n\n' +
          'event: done\ndata: {"turn":{"id":"t","status":"done"}}\n\n',
      ),
    );
    const retries: RetryNotice[] = [];
    await api.step("t", { onDelta: () => {}, onMessage: () => {}, onRetry: (n) => retries.push(n) });
    expect(retries).toEqual([{ attempt: 1, of: 4, delayMs: 2000, source: "provider", reason: "le fournisseur est indisponible (HTTP 503)" }]);
  });

  it("does not send again a 502 the server wrote: the provider failed for good", async () => {
    let calls = 0;
    const api = new Api("ws", "csrf", async () => {
      calls++;
      return Response.json({ error: { code: "provider_unavailable", message: "Le fournisseur du modèle a renvoyé une erreur." } }, { status: 502 });
    });
    await expect(api.step("t", { onDelta: () => {}, onMessage: () => {} })).rejects.toMatchObject({ status: 502, code: "provider_unavailable" });
    expect(calls).toBe(1);
  });

  it("asks a step again when its stream breaks, before the answer or after", async () => {
    const answers = [
      () => sse('event: delta\ndata: {"content":"Bon"}\n\n'),
      () => sse('event: delta\ndata: {"content":"Bonjour"}\n\nevent: message\ndata: {"id":"m","role":"assistant","content":"Bonjour"}\n\nevent: done\ndata: {"turn":{"id":"t","status":"done"}}\n\n'),
    ];
    let calls = 0;
    const api = new Api("ws", "csrf", async () => answers[calls++]!());
    const retries: RetryNotice[] = [];
    const outcome = await api.step("t", { onDelta: () => {}, onMessage: () => {}, onRetry: (n) => retries.push(n) });
    expect(calls).toBe(2);
    expect(outcome.turn?.status).toBe("done");
    expect(retries).toHaveLength(1);

    // The answer came but not the end: the server gives it again, to a page
    // that says what it has.
    const message = 'event: message\ndata: {"id":"m","role":"assistant","content":"Bonjour"}\n\n';
    const bodies: unknown[] = [];
    const saved = new Api("ws", "csrf", async (_input, init) => {
      bodies.push(JSON.parse(String(init?.body)));
      return sse(bodies.length === 1 ? message : `${message}event: done\ndata: {"turn":{"id":"t","status":"done"}}\n\n`);
    });
    expect((await saved.step("t", { onDelta: () => {}, onMessage: () => {} }, undefined, { holder: "tab", after: 7 })).turn?.status).toBe("done");
    expect(bodies).toEqual([
      { holder: "tab", after: 7 },
      { holder: "tab", after: 7 },
    ]);
  });

  it("waits for a page that sleeps, then starts its retries over", async () => {
    const page = Object.assign(new EventTarget(), { hidden: true });
    vi.stubGlobal("document", page);
    try {
      let calls = 0;
      const api = new Api("ws", "csrf", async () => {
        calls++;
        if (page.hidden || calls === RETRIES + 2) throw new TypeError("Failed to fetch");
        return sse('event: done\ndata: {"turn":{"id":"t","status":"done"}}\n\n');
      });
      let retries = 0;
      const step = api.step("t", { onDelta: () => {}, onMessage: () => {}, onRetry: () => retries++ });
      await vi.waitFor(() => expect(calls).toBe(RETRIES + 1));
      await new Promise((resolve) => setTimeout(resolve, 20));
      expect(calls).toBe(RETRIES + 1);

      page.hidden = false;
      page.dispatchEvent(new Event("visibilitychange"));
      expect((await step).turn?.status).toBe("done");
      expect(calls).toBe(RETRIES + 3);
      // Each attempt is announced: the page drops what the last one drew.
      expect(retries).toBe(calls - 1);

      // A stop while the page sleeps ends the wait.
      page.hidden = true;
      calls = 0;
      const stop = new AbortController();
      const stopped = api.step("t", { onDelta: () => {}, onMessage: () => {} }, stop.signal);
      await vi.waitFor(() => expect(calls).toBe(RETRIES + 1));
      stop.abort();
      await expect(stopped).rejects.toMatchObject({ name: "AbortError" });
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
