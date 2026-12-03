const assert = require("node:assert/strict");
const fs = require("node:fs");
const { chromium } = require("/qa-lib/node_modules/playwright-core");
const { assertRenderedData, cleanupPreviewContexts } = require("./check-native-helpers.cjs");

const origin = process.env.DASHBOARD_ORIGIN || "http://127.0.0.1:19137";
assert(["127.0.0.1", "localhost"].includes(new URL(origin).hostname));
assert(["19137", "19139", "19140"].includes(new URL(origin).port));
const result = { cases: [], errors: [], responses: [], failedRequests: [] };
const contexts = [];
let browser, page, authorization;

async function documentState() {
  return page.locator(".native-dashboard").evaluate((element) => {
    let fiber = element[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
    for (let index = 0; fiber && index < 20; index++, fiber = fiber.return) {
      const model = fiber.memoizedProps?.model;
      if (model?.isNewApiDashboard) return JSON.parse(JSON.stringify(model.serialize()));
    }
    throw new Error("Native dashboard model is not mounted");
  });
}

function toolbar(name) {
  return page.locator(".native-dashboard-toolbar").getByRole("button", { name, exact: true });
}
function panel(id) {
  return page.locator(`[data-testid$="-panel-${id}"]`);
}

async function menu(id, action) {
  await panel(id)
    .getByRole("button", { name: /^Menu for panel / })
    .click();
  await page.getByText(action, { exact: true }).last().click();
}

async function run() {
  browser = await chromium.launch({
    executablePath: "/ms-playwright/chromium-1155/chrome-linux/chrome",
    headless: true,
    args: ["--no-sandbox"],
  });
  const context = await browser.newContext({
    viewport: { width: 1440, height: 1000 },
    locale: "en-US",
    timezoneId: "Asia/Shanghai",
  });
  contexts.push(context);
  await context.addInitScript(() => localStorage.setItem("i18nextLng", "en"));
  const account = JSON.parse(fs.readFileSync("/state/credentials.json", "utf8")).accounts.find(
    (entry) => entry.role === 100,
  );
  const login = await context.request.post(`${origin}/api/user/login`, {
    data: { username: account.username, password: account.password },
  });
  assert.equal((await login.json()).success, true);
  page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror", (error) => result.errors.push(error.stack || error.message));
  page.on("request", (request) => {
    if (request.headers().authorization) authorization = request.headers().authorization;
  });
  page.on("response", (response) => {
    if (new URL(response.url()).pathname === "/api/dashboard")
      result.responses.push(response.status());
    if (response.status() >= 400)
      result.failedRequests.push({
        status: response.status(),
        path: new URL(response.url()).pathname,
      });
  });
  await page.goto(
    new URL(origin).port === "19139" ? `${origin}/dashboard/custom` : `${origin}/?lang=en`,
    { waitUntil: "domcontentloaded" },
  );
  await toolbar("Edit").waitFor();
  await page.locator(".native-dashboard canvas").first().waitFor({ state: "visible" });
  result.initialFrames = await assertRenderedData(page);
  const original = await documentState();
  assert(original.panels.length > 0);
  const first = original.panels[0].id;
  await toolbar("Edit").click();

  const grid = panel(first).locator('xpath=ancestor::*[contains(@class,"react-grid-item")][1]');
  const handle = grid.locator('[class*="grid-drag-handle-"]').first();
  const handleBox = await handle.boundingBox();
  assert(handleBox);
  await page.mouse.move(
    handleBox.x + Math.min(80, handleBox.width / 2),
    handleBox.y + handleBox.height / 2,
  );
  await page.mouse.down();
  await page.mouse.move(handleBox.x + 220, handleBox.y + 180, { steps: 12 });
  await page.mouse.up();
  const moved = await documentState();
  assert.notDeepEqual(
    moved.panels.find((entry) => entry.id === first).gridPos,
    original.panels.find((entry) => entry.id === first).gridPos,
  );
  const resize = grid.locator(".scene-resize-handle").first();
  await resize.hover();
  const resizeBox = await resize.boundingBox();
  assert(resizeBox);
  await page.mouse.move(resizeBox.x + resizeBox.width / 2, resizeBox.y + resizeBox.height / 2);
  await page.mouse.down();
  await page.mouse.move(resizeBox.x + 100, resizeBox.y + 85, { steps: 10 });
  await page.mouse.up();
  const resized = await documentState();
  const beforeSize = moved.panels.find((entry) => entry.id === first).gridPos;
  const afterSize = resized.panels.find((entry) => entry.id === first).gridPos;
  result.resize = { resizeBox, beforeSize, afterSize };
  assert(beforeSize.w !== afterSize.w || beforeSize.h !== afterSize.h);
  await toolbar("Cancel").click();
  assert.deepEqual(await documentState(), original);
  result.cases.push(
    "Native grid drag and resize update the document; Cancel restores the saved layout",
  );

  await toolbar("Edit").click();
  await menu(first, "Duplicate");
  const duplicated = await documentState();
  assert.equal(duplicated.panels.length, original.panels.length + 1);
  const duplicate = duplicated.panels.find(
    (entry) => !original.panels.some((saved) => saved.id === entry.id),
  );
  assert(duplicate);
  assert.deepEqual(duplicate.targets, original.panels[0].targets);
  await menu(duplicate.id, "Delete");
  assert.equal((await documentState()).panels.length, original.panels.length);
  await toolbar("Cancel").click();
  result.cases.push(
    "Native menu duplicates the actual panel configuration and removes only the new panel",
  );

  for (const [type, label] of [
    ["stat", "Number"],
    ["table", "Table view"],
  ]) {
    await toolbar("Edit").click();
    const title = `Isolated native ${type}`;
    const existing = (await documentState()).panels.find((entry) => entry.title === title);
    if (existing) await menu(existing.id, "Edit");
    else await toolbar("Add panel").click();
    await page.locator("#panel-frame-options-title").waitFor();
    await page.locator("#panel-frame-options-title").fill(title);
    await page.locator("#panel-frame-options-title").press("Tab");
    await page.getByRole("button", { name: "Change visualization", exact: true }).click();
    await page.getByText(label, { exact: true }).click();
    await page
      .getByLabel("A Metric", { exact: true })
      .selectOption(type === "stat" ? "quota" : "requests");
    if (type === "table")
      await page.getByLabel("A Group by", { exact: true }).selectOption("model");
    await toolbar("Save").click();
    await toolbar("Edit").waitFor();
    const saved = await documentState();
    const next = saved.panels.find((entry) => entry.title === title);
    assert.equal(next.type, type);
    assert.equal(next.targets[0].metric, type === "stat" ? "quota" : "requests");
    await panel(next.id).waitFor({ state: "visible" });
    result.cases.push(`Native ${type} editor saves its visualization and live business query`);
  }
  result.saved = await documentState();
  const api = await context.request.get(`${origin}/api/dashboard`, { headers: { authorization } });
  assert.equal(api.status(), 200);
  result.envelope = await api.json();
  const persisted = structuredClone(result.envelope.data.dashboard);
  for (const savedPanel of persisted.panels) savedPanel.transparent ??= false;
  assert.deepEqual(persisted, result.saved);
  await page.reload({ waitUntil: "domcontentloaded" });
  await toolbar("Edit").waitFor();
  assert.deepEqual(await documentState(), result.saved);
  const other = await browser.newContext({
    viewport: { width: 1440, height: 1000 },
    locale: "en-US",
  });
  contexts.push(other);
  const otherLogin = await other.request.post(`${origin}/api/user/login`, {
    data: { username: account.username, password: account.password },
  });
  assert.equal((await otherLogin.json()).success, true);
  const otherPage = await other.newPage();
  await otherPage.goto(
    new URL(origin).port === "19139" ? `${origin}/dashboard/custom` : `${origin}/?lang=en`,
    { waitUntil: "domcontentloaded" },
  );
  await otherPage.getByText("Isolated native stat", { exact: true }).waitFor();
  await otherPage.getByText("Isolated native table", { exact: true }).waitFor();
  result.savedFrames = await assertRenderedData(page);
  result.otherSessionFrames = await assertRenderedData(otherPage);
  result.cases.push(
    "Layout and all three real panel types persist through reload and a fresh browser session",
  );
  await page.screenshot({ path: "/out/native-layout-three-panels.png", fullPage: true });
  assert.equal(result.errors.length, 0);
  assert.deepEqual(result.failedRequests, [], "No unexpected failed HTTP requests");
  result.passed = true;
}

run()
  .catch(async (error) => {
    result.passed = false;
    result.failure = error.stack || error.message;
    if (page) {
      result.body = await page
        .locator("body")
        .innerText()
        .catch(() => "");
      await page
        .screenshot({ path: "/out/native-layout-failure.png", fullPage: true })
        .catch(() => {});
    }
    process.exitCode = 1;
  })
  .finally(async () => {
    try {
      result.sessionCleanup = await cleanupPreviewContexts(contexts, origin);
    } catch (error) {
      result.passed = false;
      result.sessionCleanup = error.receipts;
      result.cleanupFailure = error.message;
      process.exitCode = 1;
    }
    fs.writeFileSync("/out/native-layout-checks.json", JSON.stringify(result, null, 2));
    await browser?.close();
  });
