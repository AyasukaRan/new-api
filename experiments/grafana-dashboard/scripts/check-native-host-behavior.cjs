const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { chromium } = require("/qa-lib/node_modules/playwright-core");
const { assertRenderedData, cleanupPreviewContexts } = require("./check-native-helpers.cjs");

// This harness can mutate only the synthetic, authenticated host preview.
const origin = "http://127.0.0.1:19139";
const result = { cases: [], languages: [], errors: [], unexpectedHTTP: [] };
const accounts = JSON.parse(fs.readFileSync("/state/credentials.json")).accounts;
const account = accounts.find((entry) => entry.role === 100);
const languages = [
  ["en", "en", "English", "en-US"],
  ["zhCN", "zh", "简体中文", "zh-Hans"],
  ["zhTW", "zh-TW", "繁體中文", "zh-Hant"],
  ["fr", "fr", "Français", "fr-FR"],
  ["ru", "ru", "Русский", "ru-RU"],
  ["ja", "ja", "日本語", "ja-JP"],
  ["vi", "vi", "Tiếng Việt", "vi"],
];
const messages = new Map(
  languages.map(([code, file]) => [
    code,
    JSON.parse(
      fs.readFileSync(path.resolve(__dirname, "../../../web/src/i18n/locales", `${file}.json`)),
    ).translation,
  ]),
);
let browser, primary, secondary, original;

async function state(page) {
  return page.locator(".native-dashboard").evaluate((element) => {
    let fiber = element[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
    for (let index = 0; fiber && index < 25; index++, fiber = fiber.return) {
      if (fiber.memoizedProps?.model?.isNewApiDashboard)
        return JSON.parse(JSON.stringify(fiber.memoizedProps.model.serialize()));
    }
    throw new Error("Native dashboard scene missing");
  });
}

function toolbar(page, name, language = "en") {
  return page
    .locator(".native-dashboard-toolbar")
    .getByRole("button", { name: messages.get(language)[name] || name, exact: true });
}

async function waitFor(check, message, timeout = 20000) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    if (await check()) return;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  assert.fail(message);
}

async function session() {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 1000 },
    locale: "en-US",
    timezoneId: "Asia/Shanghai",
    colorScheme: "light",
  });
  await context.addInitScript(() => {
    localStorage.setItem("i18nextLng", "en");
    localStorage.setItem("newapi:theme:v1:mode", "system");
  });
  const login = await context.request.post(`${origin}/api/user/login`, {
    data: { username: account.username, password: account.password },
  });
  assert.equal((await login.json()).success, true);
  const page = await context.newPage();
  page.setDefaultTimeout(20000);
  const current = {
    context,
    page,
    authorization: undefined,
    activeStreams: new Set(),
    streamsStarted: 0,
    streamsReady: 0,
    queries: 0,
    allowedFailure: undefined,
  };
  page.on("pageerror", (error) => result.errors.push(error.stack));
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.origin === origin && request.headers().authorization)
      current.authorization = request.headers().authorization;
    if (url.pathname === "/api/dashboard/stream") {
      current.activeStreams.add(request);
      current.streamsStarted++;
    }
    if (url.pathname === "/api/dashboard/query") current.queries++;
  });
  page.on("requestfinished", (request) => current.activeStreams.delete(request));
  page.on("requestfailed", (request) => current.activeStreams.delete(request));
  page.on("response", (response) => {
    const pathname = new URL(response.url()).pathname;
    if (pathname === "/api/dashboard/stream" && response.status() === 200) current.streamsReady++;
    if (
      response.status() >= 400 &&
      !(
        pathname === "/api/dashboard" &&
        response.request().method() === "PUT" &&
        response.status() === current.allowedFailure
      )
    ) {
      result.unexpectedHTTP.push({ pathname, status: response.status() });
    }
  });
  await page.goto(`${origin}/dashboard/custom`, { waitUntil: "domcontentloaded" });
  await toolbar(page, "Edit").waitFor();
  await assertRenderedData(page);
  return current;
}

async function editTitle(page, id, title) {
  const url = page.url();
  const loads = [];
  const onRequest = (request) => {
    if (new URL(request.url()).pathname === "/api/dashboard" && request.method() === "GET")
      loads.push(request);
  };
  const scene = await page.locator(".native-dashboard").evaluateHandle((element) => {
    let fiber = element[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
    for (let index = 0; fiber && index < 25; index++, fiber = fiber.return) {
      if (fiber.memoizedProps?.model?.isNewApiDashboard) return fiber.memoizedProps.model;
    }
    throw new Error("Native dashboard scene missing");
  });
  page.on("request", onRequest);
  try {
    await toolbar(page, "Edit").click();
    await page
      .locator(`[data-testid$="-panel-${id}"]`)
      .getByRole("button", { name: /^Menu for panel / })
      .click();
    await page.getByText("Edit", { exact: true }).last().click();
    await page.locator("#panel-frame-options-title").fill(title);
    await page.locator("#panel-frame-options-title").press("Tab");
    assert.equal(page.url(), url, "Native panel navigation must not rewrite the host URL");
    assert.equal(loads.length, 0, "Opening the native editor must not reload the dashboard");
    assert(
      await page.locator(".native-dashboard").evaluate((element, prior) => {
        let fiber = element[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
        for (let index = 0; fiber && index < 25; index++, fiber = fiber.return) {
          if (fiber.memoizedProps?.model?.isNewApiDashboard)
            return fiber.memoizedProps.model === prior;
        }
        return false;
      }, scene),
      "Opening the original editor preserves the host Scene instance",
    );
  } finally {
    page.off("request", onRequest);
    await scene.dispose();
  }
}

async function documentEnvelope(current) {
  assert(current.authorization, "The actual host must authenticate its dashboard request");
  const response = await current.context.request.get(`${origin}/api/dashboard`, {
    headers: { authorization: current.authorization },
  });
  assert.equal(response.status(), 200);
  return (await response.json()).data;
}

function nativeStreamData(mark) {
  const element = document.querySelector(".native-dashboard");
  if (!element) return false;
  let fiber = element[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
  let model;
  for (let index = 0; fiber && index < 25; index++, fiber = fiber.return) {
    if (fiber.memoizedProps?.model?.isNewApiDashboard) {
      model = fiber.memoizedProps.model;
      break;
    }
  }
  const data = (model?.state.body.state.children || []).map((item) => [
    item.state.body.state.key,
    item.state.body.state.$data?.state.$data?.state.data,
  ]);
  if (mark) {
    window.__nativeOfflineFrames = new Map(data);
    return data.length;
  }
  return (
    data.length > 0 &&
    data.every(
      ([key, value]) =>
        value &&
        value !== window.__nativeOfflineFrames?.get(key) &&
        value.state === "Streaming" &&
        !value.error &&
        value.series?.some((frame) =>
          frame.fields.some(
            (field) =>
              field.type === "number" &&
              Array.from(field.values).some(
                (number) => typeof number === "number" && Number.isFinite(number),
              ),
          ),
        ),
    )
  );
}

async function run() {
  browser = await chromium.launch({
    executablePath: "/ms-playwright/chromium-1155/chrome-linux/chrome",
    args: ["--no-sandbox"],
  });
  primary = await session();
  const { page, context } = primary;
  original = await documentEnvelope(primary);
  const firstID = original.dashboard.panels[0].id;
  await editTitle(page, firstID, "Unsaved multilingual native panel");
  const draft = await state(page);
  let language = "en";
  for (const [code, , menu, nativeFile] of [...languages, languages[0]]) {
    await page
      .getByRole("button", { name: messages.get(language)["Change language"], exact: true })
      .click();
    await page.getByRole("menuitem", { name: menu, exact: true }).click();
    const native = JSON.parse(
      fs.readFileSync(path.resolve(__dirname, "../locales", nativeFile, "grafana.json")),
    );
    const expected =
      native["dashboard-scene"]["get-panel-frame-options"].descriptor.title["panel-options"];
    await toolbar(page, "Save", code).waitFor({ state: "visible" });
    await page
      .locator(".native-dashboard-editor")
      .getByText(expected, { exact: true })
      .waitFor({ state: "visible" });
    assert.deepEqual(
      await state(page),
      draft,
      "Switching languages keeps the complete unsaved document",
    );
    result.languages.push({
      code,
      hostSave: messages.get(code).Save,
      nativePanelOptions: expected,
    });
    language = code;
  }
  result.cases.push(
    "Seven real host language menus update the original editor labels without losing the draft",
  );
  const backgrounds = [];
  for (const mode of ["dark", "light"]) {
    await page.emulateMedia({ colorScheme: mode });
    await page.waitForFunction((value) => document.documentElement.classList.contains(value), mode);
    const editor = page.locator(".native-dashboard-editor");
    backgrounds.push(
      await editor
        .locator("#panel-frame-options-title")
        .evaluate((input) => getComputedStyle(input).backgroundColor),
    );
    assert.deepEqual(await state(page), draft, "Host theme changes preserve the native draft");
    await page.screenshot({ path: `/out/native-host-editor-current-${mode}.png`, fullPage: true });
  }
  assert.notEqual(backgrounds[0], backgrounds[1], "Native editor colors follow the host theme");
  result.cases.push(
    "Dark and light host themes recolor the original editor and retain unsaved changes",
  );
  await page.setViewportSize({ width: 390, height: 844 });
  await toolbar(page, "Save").scrollIntoViewIfNeeded();
  for (const name of ["Save", "Cancel", "Back"]) {
    const box = await toolbar(page, name).boundingBox();
    assert(
      box && box.width > 0 && box.x >= 0 && box.x + box.width <= 391,
      `${name} remains visible at narrow width`,
    );
  }
  await page.screenshot({ path: "/out/native-host-editor-current-narrow.png", fullPage: true });
  await toolbar(page, "Cancel").click();
  assert.equal((await state(page)).panels[0].title, original.dashboard.panels[0].title);
  assert(await toolbar(page, "Edit").isVisible(), "Narrow layout supports exiting the editor");
  await page.screenshot({ path: "/out/native-host-dashboard-current-narrow.png", fullPage: true });
  result.cases.push(
    "Narrow viewport keeps Save/Cancel/Back reachable and Cancel restores the saved configuration",
  );
  await page.setViewportSize({ width: 1440, height: 1000 });

  secondary = await session();
  assert.equal((await documentEnvelope(secondary)).revision, original.revision);
  await editTitle(page, firstID, "First browser wins");
  await editTitle(secondary.page, firstID, "Second browser keeps this draft");
  await toolbar(page, "Save").click();
  await toolbar(page, "Edit").waitFor();
  const winner = await documentEnvelope(primary);
  assert.equal(winner.dashboard.panels[0].title, "First browser wins");
  secondary.allowedFailure = 409;
  const conflict = secondary.page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === "/api/dashboard" &&
      response.request().method() === "PUT",
  );
  await toolbar(secondary.page, "Save").click();
  assert.equal((await conflict).status(), 409);
  await secondary.page
    .getByRole("alert")
    .filter({ hasText: "This dashboard changed in another session. Your edits have been kept." })
    .waitFor();
  assert.equal((await state(secondary.page)).panels[0].title, "Second browser keeps this draft");
  assert.deepEqual(
    await documentEnvelope(secondary),
    winner,
    "Conflict cannot overwrite the first browser",
  );
  await secondary.page.getByRole("button", { name: "Reload dashboard", exact: true }).click();
  await secondary.page
    .getByRole("alertdialog")
    .getByRole("button", { name: "Reload dashboard", exact: true })
    .click();
  await toolbar(secondary.page, "Edit").waitFor();
  assert.equal((await state(secondary.page)).panels[0].title, "First browser wins");
  secondary.allowedFailure = undefined;
  result.cases.push(
    "Two actual authenticated contexts produce 409; the losing draft survives until explicit discard/reload",
  );

  await editTitle(secondary.page, firstID, "Retry after failed save");
  const failedDraft = await state(secondary.page);
  secondary.allowedFailure = 500;
  const failSave = (route) =>
    route.request().method() === "PUT"
      ? route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({ success: false, message: "Failed to save configuration" }),
        })
      : route.continue();
  await secondary.page.route(`${origin}/api/dashboard`, failSave);
  await toolbar(secondary.page, "Save").click();
  await secondary.page
    .getByRole("alert")
    .filter({ hasText: "Failed to save configuration" })
    .waitFor();
  assert.deepEqual(await state(secondary.page), failedDraft);
  assert.deepEqual(await documentEnvelope(secondary), winner);
  await secondary.page.unroute(`${origin}/api/dashboard`, failSave);
  secondary.allowedFailure = undefined;
  await toolbar(secondary.page, "Save").click();
  await toolbar(secondary.page, "Edit").waitFor();
  assert.equal(
    (await documentEnvelope(secondary)).dashboard.panels[0].title,
    "Retry after failed save",
  );
  result.cases.push(
    "A simulated save failure preserves the full draft and a real retry persists it",
  );
  result.sessionCleanup = await cleanupPreviewContexts([secondary.context], origin);
  secondary = undefined;
  await page.reload({ waitUntil: "domcontentloaded" });
  await toolbar(page, "Edit").waitFor();
  await waitFor(
    () => primary.activeStreams.size === 1,
    "All mounted native panels must share one stream",
  );
  const beforeReconnect = primary.streamsReady;
  const priorStreams = [...primary.activeStreams];
  assert((await page.evaluate(nativeStreamData, true)) > 0);
  // Playwright offline mode does not reliably terminate an already-open SSE socket.
  const cut = await context.request.post(`${origin}/__qa/disconnect-dashboard-streams`);
  assert.equal(cut.status(), 200);
  result.disconnectedStreams = (await cut.json()).closed;
  assert(
    result.disconnectedStreams > 0,
    "The isolated proxy must actually close an active transport",
  );
  await waitFor(
    () => priorStreams.every((request) => !primary.activeStreams.has(request)),
    "The previous SSE transport must end",
  );
  await waitFor(
    () => primary.streamsReady > beforeReconnect && primary.activeStreams.size === 1,
    "SSE must reconnect without refreshing the page",
    50000,
  );
  await page.waitForFunction(nativeStreamData, false, { timeout: 20000 });
  await assertRenderedData(page);
  result.cases.push(
    "An actual SSE socket interruption reconnects one shared stream and every panel receives fresh data",
  );

  const nativeSelector = (name) =>
    page.locator(`[data-testid="${name}"],[aria-label="${name}"]`).first();
  await nativeSelector("data-testid TimePicker Open Button").click();
  const displayDate = (timestamp) =>
    new Date(timestamp + 8 * 3600000).toISOString().slice(0, 19).replace("T", " ");
  const expectedTo = Math.floor((Date.now() - 3600000) / 1000) * 1000;
  const expectedFrom = expectedTo - 3600000;
  await nativeSelector("data-testid Time Range from field").fill(displayDate(expectedFrom));
  await nativeSelector("data-testid Time Range to field").fill(displayDate(expectedTo));
  const beforeHistoryQueries = primary.queries;
  const historical = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === "/api/dashboard/query" && response.status() === 200,
  );
  await nativeSelector("data-testid TimePicker submit button").click();
  const historicalResponse = await historical;
  assert.equal((await historicalResponse.json()).success, true);
  const historicalRequest = historicalResponse.request().postDataJSON();
  assert.equal(historicalRequest.from, expectedFrom);
  assert.equal(historicalRequest.to, expectedTo);
  await waitFor(
    () => primary.activeStreams.size === 0,
    "Historical view must stop its live subscription",
  );
  const historicalState = await state(page);
  const historyCounts = { stream: primary.streamsStarted, query: primary.queries };
  const unexpectedRefresh = await page
    .waitForEvent("request", {
      predicate: (request) =>
        ["/api/dashboard/stream", "/api/dashboard/query"].includes(new URL(request.url()).pathname),
      timeout: 6200,
    })
    .then(
      () => true,
      () => false,
    );
  assert.equal(unexpectedRefresh, false, "A fixed historical view must not poll or return to now");
  assert.equal(
    primary.queries - beforeHistoryQueries,
    1,
    "All panels share exactly one historical query",
  );
  assert.deepEqual(await state(page), historicalState);
  assert.deepEqual({ stream: primary.streamsStarted, query: primary.queries }, historyCounts);
  result.cases.push(
    "Original absolute time picker uses one historical query and remains fixed across the live update interval",
  );
  await page.screenshot({ path: "/out/native-host-history-current.png", fullPage: true });
  assert.deepEqual(result.errors, []);
  assert.deepEqual(result.unexpectedHTTP, []);
  result.passed = true;
}

run()
  .catch(async (error) => {
    result.passed = false;
    result.failure = error.stack;
    if (primary?.page && !primary.page.isClosed()) {
      result.body = (
        await primary.page
          .locator("body")
          .innerText()
          .catch(() => "")
      ).slice(0, 12000);
      await primary.page
        .screenshot({ path: "/out/native-host-behavior-failure.png", fullPage: true })
        .catch(() => {});
    }
    process.exitCode = 1;
  })
  .finally(async () => {
    if (primary && original) {
      try {
        const current = await documentEnvelope(primary);
        const restored = await primary.context.request.put(`${origin}/api/dashboard`, {
          headers: { authorization: primary.authorization },
          data: { revision: current.revision, dashboard: original.dashboard },
        });
        assert.equal(restored.status(), 200);
        assert.deepEqual((await documentEnvelope(primary)).dashboard, original.dashboard);
        result.fixtureRestored = true;
      } catch (error) {
        result.passed = false;
        result.fixtureRestored = false;
        result.restoreFailure = error.message;
        process.exitCode = 1;
      }
    }
    if (browser) {
      try {
        result.sessionCleanup = [
          ...(result.sessionCleanup ?? []),
          ...(await cleanupPreviewContexts(browser.contexts(), origin)),
        ];
      } catch (error) {
        result.passed = false;
        result.cleanupFailure = error.message;
        process.exitCode = 1;
      }
    }
    fs.writeFileSync("/out/native-host-behavior.json", JSON.stringify(result, null, 2));
    await browser?.close();
  });
