import { afterEach, beforeEach, describe, expect, it } from "vitest";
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

  it("asks a step again when its stream breaks before the answer is saved, not after", async () => {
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

    calls = 0;
    const saved = new Api("ws", "csrf", async () => {
      calls++;
      return sse('event: message\ndata: {"id":"m","role":"assistant","content":"Bonjour"}\n\n');
    });
    await expect(saved.step("t", { onDelta: () => {}, onMessage: () => {} })).rejects.toMatchObject({ code: "network" });
    expect(calls).toBe(1);
  });
});
