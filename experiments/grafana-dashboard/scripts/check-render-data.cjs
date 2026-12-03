const fs = require("node:fs");
const assert = require("node:assert/strict");
const { chromium } = require("/qa-lib/node_modules/playwright-core");
let closeBrowser;
let activePage;

(async () => {
  const origin = "http://127.0.0.1:19137";
  const browser = await chromium.launch({
    executablePath: "/ms-playwright/chromium-1155/chrome-linux/chrome",
    headless: true,
    args: ["--no-sandbox"],
  });
  closeBrowser = () => browser.close();
  const context = await browser.newContext({
    viewport: { width: 1440, height: 1000 },
    locale: "en-US",
    timezoneId: "Asia/Shanghai",
  });
  const account = JSON.parse(fs.readFileSync("/state/credentials.json", "utf8")).accounts.find(
    (value) => value.role === 100,
  );
  const login = await context.request.post(`${origin}/api/user/login`, {
    data: { username: account.username, password: account.password },
  });
  assert.equal((await login.json()).success, true);
  const page = await context.newPage();
  activePage = page;
  page.setDefaultTimeout(10000);
  const result = { errors: [], requests: [] };
  let authorization;
  page.on("pageerror", (error) => result.errors.push(error.stack || error.message));
  page.on("request", (request) => {
    if (request.url().includes("/api/")) {
      result.requests.push({ path: new URL(request.url()).pathname, body: request.postDataJSON() });
      if (request.headers().authorization) authorization = request.headers().authorization;
    }
  });
  await page.goto(`${origin}/?lang=en`, { waitUntil: "domcontentloaded" });
  await page.locator('[data-testid="timeseries-panel-1"] canvas').waitFor({ state: "visible" });
  await page
    .locator(".native-dashboard-toolbar")
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  for (const label of ["User", "Model", "Group", "Channel", "Node"]) {
    const input = page.getByLabel(label, { exact: true });
    const parent = input.locator('xpath=ancestor::*[.//*[@aria-label="Clear value"]][1]');
    if (await parent.count()) await parent.getByLabel("Clear value", { exact: true }).click();
    await input.click();
    await page.getByRole("option", { name: "All", exact: true }).click();
    await input.press("Tab");
  }
  await page
    .locator(".native-dashboard-toolbar")
    .getByRole("button", { name: "Save", exact: true })
    .click();
  await page
    .locator(".native-dashboard-toolbar")
    .getByRole("button", { name: "Edit", exact: true })
    .waitFor();
  const saved = await context.request.get(`${origin}/api/dashboard`, {
    headers: { authorization },
  });
  assert.equal(saved.status(), 200);
  result.saved = await saved.json();
  for (const variable of result.saved.data.dashboard.templating.list) {
    assert(
      [variable.current.value].flat().includes("$__all"),
      `Explicit All must persist for ${variable.name}`,
    );
  }
  await page.reload({ waitUntil: "domcontentloaded" });
  await page.locator('[data-testid="timeseries-panel-1"] canvas').waitFor({ state: "visible" });
  await page.waitForFunction(
    () => {
      const element = document.querySelector('[data-testid="timeseries-panel-1"]');
      let fiber = element?.[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
      for (let index = 0; fiber && index < 25; index++, fiber = fiber.return) {
        let model = fiber.memoizedProps?.model;
        for (
          let depth = 0;
          model && depth < 8;
          depth++, model = model.state?.$data || model.parent
        ) {
          if (
            model.state?.data?.series?.some((series) =>
              series.fields.some(
                (field) =>
                  field.type === "number" &&
                  Array.from(field.values).some((value) => typeof value === "number"),
              ),
            )
          )
            return true;
        }
      }
      return false;
    },
    null,
    { timeout: 20000 },
  );
  result.nativeData = await page
    .locator('[data-testid="timeseries-panel-1"]')
    .evaluate((element) => {
      let fiber = element[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
      const found = [],
        seen = new Set();
      const describe = (model, depth = 0) => {
        if (!model || seen.has(model) || depth > 6) return;
        seen.add(model);
        const state = model.state || {};
        if (state.data)
          found.push({
            type: model.constructor.name,
            state: state.data.state,
            range: state.data.timeRange,
            series: state.data.series?.map((series) => ({
              name: series.name,
              length: series.length,
              meta: series.meta,
              fields: series.fields.map((field) => ({
                name: field.name,
                type: field.type,
                values: Array.from(field.values),
                config: field.config,
              })),
            })),
          });
        describe(state.$data, depth + 1);
        describe(model.parent, depth + 1);
      };
      for (let index = 0; fiber && index < 25; index++, fiber = fiber.return)
        describe(fiber.memoizedProps?.model);
      return found;
    });
  result.canvas = await page
    .locator('[data-testid="timeseries-panel-1"] canvas')
    .evaluate((element) => {
      const pixels = element
        .getContext("2d")
        .getImageData(0, 0, element.width, element.height).data;
      let colored = 0;
      for (let index = 0; index < pixels.length; index += 4)
        if (
          pixels[index + 3] > 80 &&
          Math.max(pixels[index], pixels[index + 1], pixels[index + 2]) -
            Math.min(pixels[index], pixels[index + 1], pixels[index + 2]) >
            50
        )
          colored++;
      return { width: element.width, height: element.height, coloredPixels: colored };
    });
  result.bodyText = await page.locator("body").innerText();
  fs.writeFileSync("/out/native-render-data.json", JSON.stringify(result, null, 2));
  await page.screenshot({ path: "/out/native-render-data.png", fullPage: true });
  assert(result.canvas.coloredPixels > 100, "Actual graph must draw a non-empty colored series");
  assert.equal(result.errors.length, 0);
  await page.screenshot({ path: "/out/native-render-data.png", fullPage: true });
  fs.writeFileSync("/out/native-render-data.json", JSON.stringify(result, null, 2));
  await browser.close();
})().catch(async (error) => {
  console.error(error.message);
  await activePage
    ?.screenshot({ path: "/out/native-render-failure.png", fullPage: true })
    .catch(() => {});
  if (activePage)
    fs.writeFileSync(
      "/out/native-render-failure.txt",
      await activePage
        .locator("body")
        .innerText()
        .catch(() => ""),
    );
  await closeBrowser?.();
  process.exitCode = 1;
});
