const assert = require("node:assert/strict");
const fs = require("node:fs");
const { chromium } = require("/qa-lib/node_modules/playwright-core");
const { assertRenderedData, cleanupPreviewContexts } = require("./check-native-helpers.cjs");
const origin = process.env.DASHBOARD_ORIGIN || "http://127.0.0.1:19137";
assert(["127.0.0.1", "localhost"].includes(new URL(origin).hostname));
assert(["19137", "19140"].includes(new URL(origin).port));
const result = { cases: [], errors: [], failedRequests: [] };
const contexts = [];
let browser, page;
async function state() {
  return page.locator(".native-dashboard").evaluate((element) => {
    let fiber = element[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
    for (let i = 0; fiber && i < 25; i++, fiber = fiber.return) {
      if (fiber.memoizedProps?.model?.isNewApiDashboard)
        return JSON.parse(JSON.stringify(fiber.memoizedProps.model.serialize()));
    }
    throw new Error("Dashboard scene not found");
  });
}
const toolbar = (name) =>
  page.locator(".native-dashboard-toolbar").getByRole("button", { name, exact: true });
async function enter(id) {
  await toolbar("Edit").click();
  await page
    .locator(`[data-testid$="-panel-${id}"]`)
    .getByRole("button", { name: /^Menu for panel / })
    .click();
  await page.getByText("Edit", { exact: true }).last().click();
  await page.locator("#decimals").waitFor();
}
async function fill(selector, value) {
  const input = page.locator(selector);
  await input.fill(value);
  await input.press("Tab");
}
async function run() {
  browser = await chromium.launch({
    executablePath: "/ms-playwright/chromium-1155/chrome-linux/chrome",
    args: ["--no-sandbox"],
  });
  const context = await browser.newContext({
    viewport: { width: 1440, height: 1000 },
    locale: "en-US",
    timezoneId: "Asia/Shanghai",
  });
  contexts.push(context);
  const account = JSON.parse(fs.readFileSync("/state/credentials.json")).accounts.find(
    (entry) => entry.role === 100,
  );
  assert.equal(
    (
      await (
        await context.request.post(`${origin}/api/user/login`, {
          data: { username: account.username, password: account.password },
        })
      ).json()
    ).success,
    true,
  );
  page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror", (error) => result.errors.push(error.stack));
  page.on("response", (response) => {
    if (response.status() >= 400)
      result.failedRequests.push({
        path: new URL(response.url()).pathname,
        status: response.status(),
      });
  });
  await page.goto(`${origin}/?lang=en`);
  await toolbar("Edit").waitFor();
  const initial = await state();
  const first = initial.panels.find((panel) => panel.type === "timeseries");
  await enter(first.id);
  await fill("#decimals", "3");
  await fill('[id="custom.lineWidth"]', "2");
  await fill('[id="custom.axisLabel"]', "Latency QA");
  await page.getByRole("radio", { name: "Smooth", exact: true }).check();
  await page.getByTestId("data-testid radio-button-option right").first().check();
  await page.getByLabel("Threshold 1", { exact: true }).fill("2500");
  await page.getByLabel("Threshold 1", { exact: true }).press("Tab");
  await page.getByRole("button", { name: /^(red|blue) color$/ }).click();
  await page.getByRole("button", { name: "blue color", exact: true }).last().click();
  await page.locator("#unit").click();
  await page.getByText("Time", { exact: true }).last().click();
  await page.getByText("milliseconds (ms)", { exact: true }).last().click();
  if (
    !(await state()).panels
      .find((panel) => panel.id === first.id)
      .fieldConfig.overrides.some(
        (override) =>
          override.matcher.id === "byRegexp" && override.matcher.options === "Average latency",
      )
  ) {
    await page.getByRole("button", { name: "Add field override", exact: true }).click();
    await page.getByText("Fields with name matching regex", { exact: true }).last().click();
    await page
      .getByPlaceholder("Enter regular expression", { exact: true })
      .last()
      .fill("Average latency");
    await page.getByPlaceholder("Enter regular expression", { exact: true }).last().press("Tab");
    await page.getByRole("button", { name: "Add override property", exact: true }).last().click();
    await page.getByText("Standard options > Decimals", { exact: true }).click();
  }
  await page
    .getByLabel(/Standard options.*Decimals/)
    .last()
    .fill("2");
  await page
    .getByLabel(/Standard options.*Decimals/)
    .last()
    .press("Tab");
  const draft = (await state()).panels.find((panel) => panel.id === first.id);
  assert.equal(draft.fieldConfig.defaults.unit, "ms");
  assert.equal(draft.fieldConfig.defaults.decimals, 3);
  assert.equal(draft.fieldConfig.defaults.custom.lineWidth, 2);
  assert.equal(draft.fieldConfig.defaults.custom.lineInterpolation, "smooth");
  assert.equal(draft.fieldConfig.defaults.custom.axisLabel, "Latency QA");
  assert.equal(draft.options.legend.placement, "right");
  assert(draft.fieldConfig.defaults.thresholds.steps.some((step) => step.value === 2500));
  assert(
    draft.fieldConfig.defaults.thresholds.steps.some(
      (step) => step.value === 2500 && step.color === "blue",
    ),
  );
  assert(
    draft.fieldConfig.overrides.some(
      (override) =>
        override.matcher.id === "byRegexp" &&
        override.matcher.options === "Average latency" &&
        override.properties.some((property) => property.id === "decimals" && property.value === 2),
    ),
  );
  await toolbar("Save").click();
  await toolbar("Edit").waitFor();
  await page.reload();
  await toolbar("Edit").waitFor();
  const saved = (await state()).panels.find((panel) => panel.id === first.id);
  assert.deepEqual(saved.fieldConfig, draft.fieldConfig);
  assert.deepEqual(saved.options, draft.options);
  result.cases.push(
    "Native unit, decimals, line interpolation, line width, axis label, legend placement and numeric threshold persist through Save and reload",
  );
  await enter(first.id);
  assert.equal(await page.locator("#decimals").inputValue(), "3");
  assert.equal(await page.getByLabel("Threshold 1", { exact: true }).inputValue(), "2500");
  assert.equal(await page.getByLabel("Threshold 2", { exact: true }).inputValue(), "Base");
  assert.equal(
    await page.getByPlaceholder("Enter regular expression", { exact: true }).last().inputValue(),
    "Average latency",
  );
  assert.equal(
    await page
      .getByLabel(/Standard options.*Decimals/)
      .last()
      .inputValue(),
    "2",
  );
  await toolbar("Cancel").click();
  result.cases.push(
    "Native editors restore the configured threshold and Base sentinel after JSON round-trip",
  );
  result.cases.push(
    "A native regex field override with decimals=2 and blue threshold persists and remains editable",
  );
  const stat = (await state()).panels.find((panel) => panel.type === "stat");
  await enter(stat.id);
  await fill("#decimals", "5");
  await toolbar("Save").click();
  await toolbar("Edit").waitFor();
  await page.reload();
  await toolbar("Edit").waitFor();
  assert.equal(
    (await state()).panels.find((panel) => panel.id === stat.id).fieldConfig.defaults.decimals,
    5,
  );
  result.frames = await assertRenderedData(page);
  assert.deepEqual(result.errors, []);
  assert.deepEqual(result.failedRequests, []);
  result.passed = true;
}
run()
  .catch(async (error) => {
    result.passed = false;
    result.failure = error.stack;
    if (page) {
      result.unit = await page
        .locator("#unit")
        .evaluate((input) => input.outerHTML)
        .catch(() => "");
      result.body = await page
        .locator("body")
        .innerText()
        .catch(() => "");
      await page
        .screenshot({ path: "/out/native-options-failure.png", fullPage: true })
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
    fs.writeFileSync("/out/native-options-checks.json", JSON.stringify(result, null, 2));
    await browser?.close();
  });
