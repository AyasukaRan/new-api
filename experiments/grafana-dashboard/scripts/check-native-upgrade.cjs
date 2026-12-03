const assert = require("node:assert/strict");
const fs = require("node:fs");
const { chromium } = require("/qa-lib/node_modules/playwright-core");
const { assertRenderedData, cleanupPreviewContexts } = require("./check-native-helpers.cjs");
const origin = "http://127.0.0.1:19140";
const phase = process.env.UPGRADE_PHASE;
assert(["baseline", "upgraded", "restored"].includes(phase));
const version = phase === "upgraded" ? "13.3.2" : "13.3.1";
const result = { phase, version, cases: [], errors: [], failedRequests: [] };
const contexts = [];
let browser, page, authorization;
async function dashboardState() {
  return page.locator(".native-dashboard").evaluate((element) => {
    let fiber = element[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
    for (let index = 0; fiber && index < 25; index++, fiber = fiber.return)
      if (fiber.memoizedProps?.model?.isNewApiDashboard)
        return JSON.parse(JSON.stringify(fiber.memoizedProps.model.serialize()));
    throw new Error("Dashboard scene missing");
  });
}
async function run() {
  browser = await chromium.launch({
    executablePath: "/ms-playwright/chromium-1155/chrome-linux/chrome",
    args: ["--no-sandbox"],
  });
  const context = await browser.newContext({
    viewport: { width: 1440, height: 1000 },
    locale: "en-US",
  });
  contexts.push(context);
  const accounts = JSON.parse(fs.readFileSync("/state/credentials.json")).accounts;
  const root = accounts.find((entry) => entry.role === 100);
  assert.equal(
    (
      await (
        await context.request.post(`${origin}/api/user/login`, {
          data: { username: root.username, password: root.password },
        })
      ).json()
    ).success,
    true,
  );
  page = await context.newPage();
  page.setDefaultTimeout(20000);
  const active = new Set();
  page.on("request", (request) => {
    if (request.headers().authorization) authorization = request.headers().authorization;
    if (request.url().includes("/api/dashboard/stream")) active.add(request);
  });
  page.on("requestfinished", (request) => active.delete(request));
  page.on("requestfailed", (request) => active.delete(request));
  page.on("pageerror", (error) => result.errors.push(error.stack));
  page.on("response", (response) => {
    if (response.status() >= 400)
      result.failedRequests.push({
        path: new URL(response.url()).pathname,
        status: response.status(),
      });
  });
  await page.goto(`${origin}/?lang=en`);
  const toolbar = (name) =>
    page.locator(".native-dashboard-toolbar").getByRole("button", { name, exact: true });
  await toolbar("Edit").waitFor();
  const rendered = await assertRenderedData(page);
  result.rendered = rendered.map((panel) => ({
    id: panel.id,
    coloredPixels: panel.coloredPixels,
    visibleCells: panel.visibleCells?.slice(0, 8),
    visibleText: panel.visibleText,
  }));
  const state = await dashboardState();
  assert.deepEqual(
    new Set(state.panels.map((panel) => panel.type)),
    new Set(["timeseries", "stat", "table"]),
  );
  for (const panel of state.panels)
    assert.equal(
      panel.pluginVersion,
      version,
      "Real panel activation must apply the running plugin version",
    );
  assert.equal(active.size, 1, "All panels share one active authenticated SSE");
  result.cases.push(
    "All three native plugins activate with real non-null rendered data and one shared SSE",
  );
  if (phase !== "baseline") {
    const baseline = JSON.parse(fs.readFileSync("/out/upgrade-baseline-envelope.json")).data
      .dashboard;
    const comparison = structuredClone(state);
    for (const panel of comparison.panels) {
      panel.pluginVersion = "13.3.1";
      if (!panel.transparent) delete panel.transparent;
    }
    assert.deepEqual(
      comparison,
      baseline,
      "Options, fieldConfig, queries, variables, title and layout survive the artifact switch",
    );
    result.cases.push(
      "Saved dashboard configuration is identical across the program switch, apart from the native plugin version",
    );
  }
  if (phase !== "restored") {
    await toolbar("Edit").click();
    if (phase === "upgraded") {
      const first = state.panels[0];
      await page
        .locator(`[data-testid$="-panel-${first.id}"]`)
        .getByRole("button", { name: /^Menu for panel / })
        .click();
      await page.getByText("Edit", { exact: true }).last().click();
      await page.locator("#panel-frame-options-title").fill(`${first.title} upgraded`);
      await page.locator("#panel-frame-options-title").press("Tab");
    }
    await toolbar("Save").click();
    await toolbar("Edit").waitFor();
  }
  const response = await context.request.get(`${origin}/api/dashboard`, {
    headers: { authorization },
  });
  assert.equal(response.status(), 200);
  const envelope = await response.json();
  for (const panel of envelope.data.dashboard.panels) assert.equal(panel.pluginVersion, version);
  if (phase === "baseline")
    fs.writeFileSync("/out/upgrade-baseline-envelope.json", JSON.stringify(envelope, null, 2));
  if (phase === "restored")
    assert.deepEqual(
      envelope.data,
      JSON.parse(fs.readFileSync("/out/upgrade-baseline-envelope.json")).data,
      "Restoring SQLite restores the original revision and exact document",
    );
  result.revision = envelope.data.revision;
  result.panelVersions = envelope.data.dashboard.panels.map((panel) => ({
    id: panel.id,
    type: panel.type,
    pluginVersion: panel.pluginVersion,
  }));
  result.cases.push(
    phase === "restored"
      ? "Restored database revision and configuration match the saved v13.3.1 snapshot"
      : "Native Save persists the current plugin versions and the edited document",
  );
  for (const role of [10, 1]) {
    const account = accounts.find((entry) => entry.role === role);
    const other = await browser.newContext();
    contexts.push(other);
    const login = await (
      await other.request.post(`${origin}/api/user/login`, {
        data: { username: account.username, password: account.password },
      })
    ).json();
    assert.equal(login.success, true);
    const access = await other.request.get(`${origin}/api/dashboard`, {
      headers: { authorization: `Bearer ${login.data.access_token}` },
    });
    assert.equal(access.status(), role === 10 ? 200 : 403);
  }
  result.cases.push("Real authenticated Admin access and ordinary-user denial are preserved");
  assert.deepEqual(result.errors, []);
  assert.deepEqual(result.failedRequests, []);
  await page.screenshot({ path: `/out/upgrade-${phase}.png`, fullPage: true });
  result.passed = true;
}
run()
  .catch(async (error) => {
    result.passed = false;
    result.failure = error.stack;
    if (page)
      await page
        .screenshot({ path: `/out/upgrade-${phase}-failure.png`, fullPage: true })
        .catch(() => {});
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
    fs.writeFileSync(`/out/upgrade-${phase}-browser.json`, JSON.stringify(result, null, 2));
    await browser?.close();
  });
