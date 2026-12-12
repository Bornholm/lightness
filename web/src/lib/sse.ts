// A reader of server-sent events over a fetch response body. EventSource
// cannot send a POST, hence this.

export interface SSEEvent {
  event: string;
  data: string;
}

/** Reads events from a byte stream until it ends, calling onEvent for each. */
export async function readSSE(body: ReadableStream<Uint8Array>, onEvent: (event: SSEEvent) => void): Promise<void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  let event = "message";
  let data: string[] = [];

  const line = (text: string) => {
    if (text === "") {
      if (data.length > 0) onEvent({ event, data: data.join("\n") });
      event = "message";
      data = [];
      return;
    }
    if (text.startsWith(":")) return;
    const colon = text.indexOf(":");
    const field = colon < 0 ? text : text.slice(0, colon);
    let value = colon < 0 ? "" : text.slice(colon + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    if (field === "event") event = value;
    else if (field === "data") data.push(value);
  };

  try {
    for (;;) {
      const { done, value } = await reader.read();
      buffer += done ? decoder.decode() : decoder.decode(value, { stream: true });
      let index: number;
      while ((index = buffer.search(/\r\n|\r|\n/)) >= 0) {
        // A carriage return at the end may be the first half of CRLF.
        if (!done && index === buffer.length - 1 && buffer[index] === "\r") break;
        const length = buffer.startsWith("\r\n", index) ? 2 : 1;
        line(buffer.slice(0, index));
        buffer = buffer.slice(index + length);
      }
      if (done) break;
    }
    if (buffer !== "") line(buffer);
    line("");
  } finally {
    reader.releaseLock();
  }
}
