import { expect, test } from "@playwright/test";
import { base, conversation, createWorkspace, send, session, signIn } from "./helpers";

test("the agent goes on while the page is away", async ({ page, context }) => {
  await signIn(page);
  const id = await createWorkspace(page, { name: "En veille" });
  await send(page, "écris a.txt: bonjour");
  await expect(conversation(page)).toContainText("Résultat de l'outil");

  // The connection breaks while the model thinks, as when a phone sleeps:
  // the page follows the same step again, and runs its call once.
  let steps = 0;
  await page.route("**/steps", async (route) => {
    if (++steps > 1) return route.continue();
    const request = route.request();
    const headers = { "Content-Type": "application/json", "X-CSRF-Token": request.headers()["x-csrf-token"]! };
    await page.request.post(request.url(), { headers, data: request.postData()!, timeout: 700 }).catch(() => {});
    await route.abort();
  });
  const mine = conversation(page).getByText("J'utilise shell_exec.");
  await send(page, "doucement shell: echo un-seul-essai");
  await expect(page.getByText("nouvel essai 1")).toBeVisible();
  await expect(mine).toHaveCount(1);
  await expect(page.getByRole("button", { name: "Arrêter" })).toHaveCount(0);
  await page.unroute("**/steps");
  expect(steps).toBe(3);

  // The page closes while the model thinks. Another opens later, once the
  // answer is there: it runs the call and ends the turn.
  const asked = page.waitForRequest("**/steps");
  await send(page, "doucement lis a.txt");
  await asked;
  await page.waitForTimeout(300);
  await page.close();

  const back = await context.newPage();
  const answered = async () => (await session(back, id)).messages.some((m: any) => m.tool_calls?.some((c: any) => c.name === "read_file"));
  await expect.poll(answered).toBe(true);
  await back.goto(`${base()}/w/${id}`);
  // The page that closed holds the lease for two minutes more.
  await back.getByRole("button", { name: "Reprendre l'écriture ici" }).click();
  await expect(conversation(back).getByText("J'utilise read_file.")).toHaveCount(1);
  await expect(conversation(back).getByText("Résultat de l'outil")).toHaveCount(3);
  await expect.poll(async () => (await session(back, id)).turn.status).toBe("done");
});
