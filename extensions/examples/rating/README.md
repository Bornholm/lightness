# Rating scale, a fourth block type (AC-12)

This example adds a block that the lightness core does not know. The block asks for a score from 1 to 5 with an optional comment. The example uses only the public SDK (`@lightness/extension-sdk`) and changes no core file.

The package contains these files.

- `manifest.json` declares the `ask` tool, of kind `interaction` and blocking, and the response schema (`score` an integer from 1 to 5, optional `comment`). The server validates each response against this schema. An invalid response does not resume the turn.
- `index.html`, `main.js` and `rating.css` make up the frame's page. `main.js` connects to the host, renders the request with `onInteraction("ask", …)` and answers with `answer(…)`.
- `lightness-sdk.js` is the built SDK, added to the package by `extensions/build.sh`.

To add it to an instance:

1. Run `make extensions`, which produces `dist/extensions/rating.zip`. To do it by hand, copy `sdk/extension/dist/index.js` to `lightness-sdk.js` next to `main.js`, then zip the folder's content with `manifest.json` at the root.
2. In `/admin/extensions`, install the zip, then approve its `interactions` capability.
3. In the policy of the relevant role, add `rating` to `extensions.allow`. Other roles see neither the block nor the `rating_ask` tool.

The model then sees the `rating_ask` tool. If the extension is removed or disabled, the requests already asked stay in the conversation. The core displays them with its fallback rendering and lets the user cancel the pending one.

With the development server, the word "notation" in a message triggers the tool.
