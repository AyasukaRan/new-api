const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { chromium } = require(
  process.env.PLAYWRIGHT_MODULE || "/qa-lib/node_modules/playwright-core",
);
const { assertRenderedData } = require("./check-native-helpers.cjs");

const origin = process.env.DASHBOARD_ORIGIN || "http://127.0.0.1:19137";
const url = new URL(origin);
assert(
  ["127.0.0.1", "localhost"].includes(url.hostname),
  "Only the isolated loopback fixture is allowed",
);
assert(["19137", "19140"].includes(url.port), "Do not run against a production port");
const output = process.env.OUTPUT_DIR || "/out";
fs.mkdirSync(output, { recursive: true });
const results = { origin, cases: [], errors: [], failedRequests: [], apiRequests: [] };

async function main() {
  const browser = await chromium.launch({
    executablePath: process.env.CHROMIUM_PATH || "/ms-playwright/chromium-1155/chrome-linux/chrome",
    headless: true,
    args: ["--no-sandbox"],
  });
  const context = await browser.newContext({
    viewport: { width: 1440, height: 1000 },
    locale: "en-US",
    timezoneId: "Asia/Shanghai",
  });
  const credentials = JSON.parse(
    fs.readFileSync(process.env.CREDENTIALS_FILE || "/state/credentials.json", "utf8"),
  );
  const account = credentials.accounts.find((value) => value.role === 100);
  const login = await context.request.post(`${origin}/api/user/login`, {
    data: { username: account.username, password: account.password },
  });
  assert.equal((await login.json()).success, true, "Fixture login must use the actual login route");
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  let authorization;
  page.on("pageerror", (error) => results.errors.push(error.stack || error.message));
  page.on("request", (request) => {
    const target = new URL(request.url());
    assert.equal(
      target.origin,
      origin,
      "No request may leave the isolated same-origin application",
    );
    if (target.pathname.startsWith("/api/")) {
      results.apiRequests.push({ method: request.method(), path: target.pathname });
      if (request.headers().authorization) authorization = request.headers().authorization;
    }
  });
  page.on("response", (response) => {
    if (response.status() >= 400)
      results.failedRequests.push({
        status: response.status(),
        path: new URL(response.url()).pathname,
      });
  });
  try {
    await page.goto(`${origin}/?lang=en`, { waitUntil: "domcontentloaded" });
    await page
      .locator('.native-dashboard [data-testid="timeseries-panel-1"] canvas')
      .waitFor({ state: "visible" });
    assert.equal(await page.locator("iframe").count(), 0);
    results.rendered = await assertRenderedData(page);
    results.cases.push({
      name: "Native panel renders real isolated API data without an iframe",
      passed: true,
    });
    await page.screenshot({ path: path.join(output, "dashboard-native-view.png"), fullPage: true });
    const panelIDs = await page
      .locator('.native-dashboard [data-testid^="timeseries-panel-"]')
      .evaluateAll((elements) =>
        elements.map((element) => Number(element.getAttribute("data-testid").split("-").pop())),
      );
    const addedPanelID = Math.max(0, ...panelIDs) + 1;
    const panelTitle = `Isolated latency validation ${addedPanelID}`;

    await page
      .locator(".native-dashboard-toolbar")
      .getByRole("button", { name: "Edit", exact: true })
      .click();
    await page
      .locator(".native-dashboard-toolbar")
      .getByRole("button", { name: "Add panel", exact: true })
      .click();
    const panel = page.locator(
      `.native-dashboard-editor [data-testid="timeseries-panel-${addedPanelID}"]`,
    );
    await panel.locator("canvas").waitFor({ state: "visible" });
    assert(
      (await panel.locator("canvas").boundingBox()).width > 500,
      "Editor preview must have a usable canvas",
    );
    await page.getByLabel("Title", { exact: true }).fill(panelTitle);
    await page.getByLabel("Title", { exact: true }).press("Tab");
    await page.getByRole("button", { name: "Change visualization", exact: true }).click();
    results.pickerText = await page.locator("body").innerText();
    await page.screenshot({
      path: path.join(output, "dashboard-native-picker.png"),
      fullPage: true,
    });
    results.cases.push({
      name: "Native panel editor opens with query controls, options and a live preview",
      passed: true,
    });
    for (const type of ["Trend", "Number", "Table view"]) {
      assert.equal(
        await page.getByText(type, { exact: true }).count(),
        1,
        "Only approved native visualizations should be selectable",
      );
    }
    await page.getByText("Trend", { exact: true }).click();

    await page
      .locator(".native-dashboard-toolbar")
      .getByRole("button", { name: "Save", exact: true })
      .click();
    await page
      .locator(".native-dashboard-toolbar")
      .getByRole("button", { name: "Edit", exact: true })
      .waitFor();
    assert(authorization, "Authenticated browser requests must carry the real host credential");
    const savedResponse = await context.request.get(`${origin}/api/dashboard`, {
      headers: { authorization },
    });
    assert.equal(savedResponse.status(), 200);
    const saved = await savedResponse.json();
    results.savedEnvelope = saved;
    await page.reload({ waitUntil: "domcontentloaded" });
    await page.getByText(panelTitle, { exact: true }).first().waitFor();
    await page
      .locator(`[data-testid="timeseries-panel-${addedPanelID}"] canvas`)
      .waitFor({ state: "visible" });
    results.cases.push({
      name: "Native editor changes save through the real Go API and survive a browser reload",
      passed: true,
    });
    await page.screenshot({
      path: path.join(output, "dashboard-native-saved.png"),
      fullPage: true,
    });
    assert.equal(results.errors.length, 0, "No browser runtime errors");
    assert.deepEqual(results.failedRequests, [], "No unexpected failed HTTP requests");
    results.passed = true;
  } catch (error) {
    results.passed = false;
    results.failure = error.stack || error.message;
    results.bodyText = await page
      .locator("body")
      .innerText()
      .catch(() => "");
    results.inputs = await page
      .locator("input")
      .evaluateAll((elements) =>
        elements.map((element) => ({
          placeholder: element.placeholder,
          label: element.getAttribute("aria-label"),
          id: element.id,
          value: element.value,
        })),
      )
      .catch(() => []);
    await page
      .screenshot({ path: path.join(output, "dashboard-native-failure.png"), fullPage: true })
      .catch(() => {});
  } finally {
    fs.writeFileSync(
      path.join(output, "dashboard-native-checks.json"),
      JSON.stringify(results, null, 2),
    );
    await browser.close();
  }
  assert.equal(results.passed, true, results.failure);
}

main().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
