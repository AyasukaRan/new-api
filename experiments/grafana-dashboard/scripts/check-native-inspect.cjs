const fs = require("node:fs");
const { chromium } = require("/qa-lib/node_modules/playwright-core");
const { collectNativeFrames, cleanupPreviewContexts } = require("./check-native-helpers.cjs");
const origin = "http://127.0.0.1:19137";

(async () => {
  const browser = await chromium.launch({
    executablePath: "/ms-playwright/chromium-1155/chrome-linux/chrome",
    args: ["--no-sandbox"],
  });
  const contexts = [];
  try {
    const context = await browser.newContext({
      viewport: { width: 1440, height: 1000 },
      locale: "en-US",
    });
    contexts.push(context);
    const account = JSON.parse(fs.readFileSync("/state/credentials.json")).accounts.find(
      (account) => account.role === 100,
    );
    await context.request.post(`${origin}/api/user/login`, {
      data: { username: account.username, password: account.password },
    });
    const page = await context.newPage();
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.stack));
    await page.goto(`${origin}/?lang=en`);
    const table = page.locator('[data-testid^="table-panel-"]');
    await table.waitFor();
    await table.scrollIntoViewIfNeeded();
    await page.evaluate(
      () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))),
    );
    await page.screenshot({ path: "/out/native-table-visible.png" });
    const result = {
      errors,
      frames: await page.evaluate(collectNativeFrames),
      text: await table.innerText(),
      html: await table.innerHTML(),
      boxes: await table
        .locator("*")
        .evaluateAll((elements) =>
          elements
            .map((element) => ({
              tag: element.tagName,
              className: element.className,
              role: element.getAttribute("role"),
              rect: element.getBoundingClientRect().toJSON(),
              visibility: getComputedStyle(element).visibility,
              display: getComputedStyle(element).display,
            }))
            .filter(
              (entry) => entry.role || /scroll|table|virtual|canvas/i.test(String(entry.className)),
            ),
        ),
    };
    fs.writeFileSync("/out/native-table-inspect.json", JSON.stringify(result, null, 2));
    await page
      .locator(".native-dashboard-toolbar")
      .getByRole("button", { name: "Edit", exact: true })
      .click();
    const first = page.locator('[data-testid="timeseries-panel-1"]');
    await first.getByRole("button", { name: /^Menu for panel / }).click();
    await page.getByText("Edit", { exact: true }).last().click();
    await page.locator("#panel-frame-options-title").waitFor();
    await page
      .getByLabel("Decimals", { exact: true })
      .waitFor({ timeout: 15000 })
      .catch((error) => errors.push(error.message));
    const controls = await page
      .locator('input,select,button,[role="combobox"]')
      .evaluateAll((elements) =>
        elements.map((element) => ({
          tag: element.tagName,
          type: element.getAttribute("type"),
          id: element.id,
          label: element.getAttribute("aria-label"),
          labelledBy: element.getAttribute("aria-labelledby"),
          text: element.textContent,
          placeholder: element.getAttribute("placeholder"),
          testid: element.getAttribute("data-testid"),
          value: element.value,
        })),
      );
    fs.writeFileSync(
      "/out/native-options-controls.json",
      JSON.stringify({ controls, body: await page.locator("body").innerText() }, null, 2),
    );
  } finally {
    try {
      const receipts = await cleanupPreviewContexts(contexts, origin);
      fs.writeFileSync(
        "/out/native-inspect-session-cleanup.json",
        JSON.stringify({ passed: true, receipts }, null, 2),
      );
    } catch (error) {
      fs.writeFileSync(
        "/out/native-inspect-session-cleanup.json",
        JSON.stringify(
          { passed: false, receipts: error.receipts, failure: error.message },
          null,
          2,
        ),
      );
      throw error;
    } finally {
      await browser.close();
    }
  }
})().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
