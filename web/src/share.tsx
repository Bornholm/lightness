// The public page of a shared conversation or Markdown file: the messages are
// in the page, and this renders them as a workspace does. It reaches nothing
// else: a picture of the workspace shows as missing.

import { render } from "preact";
import { Markdown } from "./components/Markdown";

interface Content {
  messages?: { role: string; content: string }[];
  markdown?: string;
}

const root = document.getElementById("share");
const source = document.getElementById("share-content");

if (root && source) {
  const { messages, markdown } = JSON.parse(source.textContent || "{}") as Content;
  root.textContent = "";
  render(
    messages ? (
      <>
        {messages.map((m, i) =>
          m.role === "user" ? (
            <article key={i} class="msg msg-user" aria-label="Message de l'utilisateur">
              <p>{m.content}</p>
            </article>
          ) : (
            <article key={i} class="msg msg-assistant" aria-label="Réponse de l'agent">
              <Markdown source={m.content} />
            </article>
          ),
        )}
      </>
    ) : (
      <Markdown source={markdown ?? ""} path="" shift={1} breaks={false} />
    ),
    root,
  );
}
