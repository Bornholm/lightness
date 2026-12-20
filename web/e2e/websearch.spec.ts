// The web search plugin in a real browser, against the development server:
// its fake model searches on "cherche sur internet" and reads a page on
// "page web", through a fake SearXNG instance and a small local site.

import { expect, test, type Page } from "@playwright/test";
import { conversation, createWorkspace, send, session, signIn } from "./helpers";

async function results(page: Page, id: string, tool: string) {
  return (await session(page, id)).messages.filter((m: any) => m.role === "tool" && m.tool_name === tool);
}

test("web search: the agent searches, then reads a page it found", async ({ page }) => {
  await signIn(page);
  const id = await createWorkspace(page, { name: `Recherche ${Date.now()}` });

  const tools = (await session(page, id)).tools ?? [];
  test.skip(
    !tools.some((t: any) => t.spec?.name === "web_search"),
    "the development server has no web search plugin: run make plugins",
  );

  await send(page, "cherche sur internet");
  await expect.poll(async () => (await results(page, id, "web_search")).length).toBe(1);
  const search = JSON.parse((await results(page, id, "web_search"))[0].content);
  expect(search.query).toBe("démarches en ligne");
  expect(search.results.map((r: any) => r.title)).toContain("Les démarches en ligne");
  await expect(conversation(page).getByText("Les démarches en ligne").first()).toBeVisible();

  await send(page, "page web");
  await expect.poll(async () => (await results(page, id, "web_fetch")).length).toBe(1);
  const read = JSON.parse((await results(page, id, "web_fetch"))[0].content);
  expect(read.title).toBe("Les démarches en ligne");
  expect(read.content).toContain("création d'un compte");
  expect(read.content).not.toContain("Accueil");
});
