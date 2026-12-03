const fs = require("node:fs");
const assert = require("node:assert/strict");
const { chromium } = require("/qa-lib/node_modules/playwright-core");
const { assertRenderedData } = require("./check-native-helpers.cjs");

(async () => {
  const origin = "http://127.0.0.1:19139";
  const accounts = JSON.parse(fs.readFileSync("/state/credentials.json", "utf8")).accounts;
  const browser = await chromium.launch({
    executablePath: "/ms-playwright/chromium-1155/chrome-linux/chrome",
    headless: true,
    args: ["--no-sandbox"],
  });
  const results = [];
  for (const role of [100, 10, 1]) {
    const context = await browser.newContext({
      viewport: { width: 1440, height: 1000 },
      locale: "en-US",
      timezoneId: "Asia/Shanghai",
    });
    const account = accounts.find((value) => value.role === role);
    const login = await context.request.post(`${origin}/api/user/login`, {
      data: { username: account.username, password: account.password },
    });
    assert.equal((await login.json()).success, true);
    const page = await context.newPage();
    const result = { role, errors: [], failedRequests: [], requests: [] };
    page.on("pageerror", (error) => result.errors.push(error.message));
    page.on("request", (request) => result.requests.push(new URL(request.url()).pathname));
    page.on("response", (response) => {
      if (response.status() >= 400)
        result.failedRequests.push({
          path: new URL(response.url()).pathname,
          status: response.status(),
        });
    });
    try {
      await page.goto(`${origin}/dashboard/custom`, { waitUntil: "domcontentloaded" });
      if (role >= 10) {
        await page
          .locator(".native-dashboard canvas")
          .first()
          .waitFor({ state: "visible", timeout: 30000 });
        assert(new URL(page.url()).pathname === "/dashboard/custom");
        assert.equal(await page.locator("iframe").count(), 0);
        result.rendered = await assertRenderedData(page);
      } else {
        await page.waitForURL("**/dashboard/overview", { timeout: 30000 });
        assert.equal(await page.locator(".native-dashboard").count(), 0);
        assert(!result.requests.some((path) => path.startsWith("/api/dashboard")));
        assert(!result.requests.some((path) => path.includes("/public/locales/")));
      }
      assert.deepEqual(result.errors, [], "No browser runtime errors");
      assert.deepEqual(result.failedRequests, [], "No unexpected failed HTTP requests");
      result.passed = true;
    } catch (error) {
      result.passed = false;
      result.failure = error.message;
    }
    result.url = page.url();
    result.bodyText = (await page.locator("body").innerText()).slice(0, 16000);
    await page.screenshot({ path: `/out/dashboard-host-role-${role}.png`, fullPage: true });
    results.push(result);
    await context.close();
  }
  fs.writeFileSync("/out/dashboard-host-checks.json", JSON.stringify(results, null, 2));
  await browser.close();
  assert(
    results.every((result) => result.passed),
    "Host route validation failed; see dashboard-host-checks.json",
  );
})().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
