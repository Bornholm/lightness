import { expect, test } from "@playwright/test";
import { base, createWorkspace, signIn } from "./helpers";

test("opening a workspace says what it waits for, before and after the script", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await signIn(page);
  const id = await createWorkspace(page, { name: "Un chargement" });

  const gate = () => {
    let open!: () => void;
    const wait = new Promise<void>((resolve) => (open = resolve));
    return { open, wait };
  };
  const script = gate();
  const session = gate();
  let shells = 0;
  await page.route("**/app/workspace.js", async (route) => (await script.wait, route.continue()));
  await page.route("**/session?*", async (route) => (await session.wait, route.continue()));
  page.on("request", (request) => {
    if (request.url().endsWith("/app/lightness.wasm")) shells++;
  });

  // The server draws the page while the script is on its way.
  await page.goto(`${base()}/w/${id}`, { waitUntil: "commit" });
  await expect(page.locator(".load-name")).toHaveText("Un chargement");
  const lines = page.locator(".load-steps li");
  await expect(lines.first()).toHaveAttribute("data-mark", "busy");
  const drawn = await lines.allInnerTexts();
  const box = await page.locator(".load").boundingBox();

  // The application takes over with the same lines, at the same place, and
  // the shell comes while the server still prepares the workspace.
  script.open();
  await expect(page.getByRole("status")).toHaveText("Ouverture du workspace…");
  await expect.poll(() => shells).toBe(1);
  expect(await lines.locator("> span:not(.spin):not(.load-todo):not(.load-detail)").allInnerTexts()).toEqual(drawn);
  const after = await page.locator(".load").boundingBox();
  for (const side of ["x", "y", "width", "height"] as const) expect(Math.abs(after![side] - box![side])).toBeLessThanOrEqual(1);

  // Once there, the shell waits for its turn without turning.
  await expect(lines.last()).toContainText("Téléchargé");
  await expect(lines.last()).toHaveAttribute("data-mark", "waiting");

  session.open();
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible();
  await expect(page.locator(".ws-loading")).toHaveCount(0);
});
