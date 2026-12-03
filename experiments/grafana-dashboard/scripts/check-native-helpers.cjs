const assert = require("node:assert/strict");

// Revoke only this harness's loopback preview sessions; closing Chromium alone does not log out.
async function cleanupPreviewContexts(contexts, origin) {
  const target = new URL(origin);
  assert(
    target.protocol === "http:" && ["127.0.0.1", "localhost", "[::1]"].includes(target.hostname),
    "Session cleanup requires a loopback HTTP preview",
  );
  assert(
    ["19137", "19139", "19140"].includes(target.port),
    "Session cleanup requires an approved preview port",
  );
  assert(
    !target.username &&
      !target.password &&
      target.pathname === "/" &&
      !target.search &&
      !target.hash,
    "Session cleanup requires an origin without credentials or a path",
  );
  const receipts = [];
  for (const [index, context] of [...new Set(contexts.filter(Boolean))].entries()) {
    const receipt = { context: index, status: null, success: false, cookieCleared: false };
    try {
      await context.setOffline(false);
      for (const page of context.pages()) await page.close();
      const hasRefreshCookie = (
        await context.cookies(`${target.origin}/api/user/auth/logout`)
      ).some((cookie) => cookie.name === "new_api_refresh");
      const response = await context.request.post(`${target.origin}/api/user/auth/logout`, {
        headers: { Origin: target.origin },
        maxRedirects: 0,
        timeout: 10000,
      });
      receipt.status = response.status();
      const body = await response.json();
      receipt.cookieCleared = body.data?.cookie_cleared === true;
      receipt.success =
        response.status() === 200 &&
        body.success === true &&
        (!hasRefreshCookie || receipt.cookieCleared);
    } catch {
      // Browser/network exceptions can contain request headers. Persist only the bounded receipt.
    } finally {
      try {
        await context.close();
      } catch {
        receipt.success = false;
      }
      receipts.push(receipt);
    }
  }
  if (receipts.some((receipt) => !receipt.success)) {
    const error = new Error("Preview session cleanup failed");
    error.receipts = receipts;
    throw error;
  }
  return receipts;
}

function collectNativeFrames() {
  return Array.from(
    document.querySelectorAll(
      '[data-testid^="timeseries-panel-"],[data-testid^="stat-panel-"],[data-testid^="table-panel-"]',
    ),
  ).map((element) => {
    const frames = [],
      seen = new Set();
    function inspect(model, depth = 0) {
      if (!model || seen.has(model) || depth > 8) return;
      seen.add(model);
      const state = model.state || {};
      for (const frame of state.data?.series || [])
        frames.push({
          name: frame.name,
          fields: frame.fields.map((field) => ({
            name: field.name,
            type: field.type,
            values: Array.from(field.values),
            unit: field.config?.unit,
            displayed:
              typeof field.display === "function"
                ? Array.from(field.values)
                    .filter((value) => typeof value === "number" && Number.isFinite(value))
                    .map((value) => {
                      const display = field.display(value);
                      return `${display.prefix || ""}${display.text}${display.suffix || ""}`;
                    })
                : [],
          })),
        });
      inspect(state.$data, depth + 1);
      inspect(model.parent, depth + 1);
    }
    let fiber = element[Object.keys(element).find((key) => key.startsWith("__reactFiber$"))];
    for (let index = 0; fiber && index < 25; index++, fiber = fiber.return)
      inspect(fiber.memoizedProps?.model);
    return { id: element.getAttribute("data-testid"), text: element.textContent, frames };
  });
}

async function assertRenderedData(page) {
  await page.waitForFunction(() =>
    document.querySelector(
      '.native-dashboard canvas,[data-testid^="stat-panel-"],[data-testid^="table-panel-"]',
    ),
  );
  const deadline = Date.now() + 20000;
  let panels;
  while (Date.now() < deadline) {
    panels = await page.evaluate(collectNativeFrames);
    if (
      panels.length &&
      panels.every((panel) =>
        panel.frames.some((frame) =>
          frame.fields.some(
            (field) =>
              field.type === "number" &&
              field.values.some((value) => typeof value === "number" && Number.isFinite(value)),
          ),
        ),
      )
    )
      break;
    await page.evaluate(
      () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))),
    );
  }
  assert(panels?.length, "At least one native panel must be mounted");
  for (const panel of panels) {
    assert(
      panel.frames.some((frame) =>
        frame.fields.some(
          (field) =>
            field.type === "number" &&
            field.values.some((value) => typeof value === "number" && Number.isFinite(value)),
        ),
      ),
      `${panel.id} must receive a real non-null numeric DataFrame`,
    );
    const locator = page.locator(`[data-testid="${panel.id}"]`);
    await locator.scrollIntoViewIfNeeded();
    if (panel.id.startsWith("timeseries-")) {
      const colored = await locator.locator("canvas").evaluate((canvas) => {
        const pixels = canvas.getContext("2d").getImageData(0, 0, canvas.width, canvas.height).data;
        let count = 0;
        for (let index = 0; index < pixels.length; index += 4)
          if (
            pixels[index + 3] > 80 &&
            Math.max(pixels[index], pixels[index + 1], pixels[index + 2]) -
              Math.min(pixels[index], pixels[index + 1], pixels[index + 2]) >
              50
          )
            count++;
        return count;
      });
      assert(colored > 100, `${panel.id} must draw a visible data series`);
      panel.coloredPixels = colored;
    } else if (panel.id.startsWith("table-")) {
      const cells = locator.getByRole("gridcell");
      await cells.first().waitFor({ state: "visible" });
      const values = panel.frames.flatMap((frame) =>
        frame.fields
          .filter((field) => field.type === "number")
          .flatMap((field) => [
            ...field.displayed,
            ...field.values
              .filter((value) => typeof value === "number" && Number.isFinite(value))
              .map(String),
          ]),
      );
      await page.waitForFunction(
        ({ id, values }) => {
          const cells =
            document
              .querySelector(`[data-testid="${id}"]`)
              ?.querySelectorAll('[role="gridcell"]') || [];
          return Array.from(cells).some((cell) => {
            const rect = cell.getBoundingClientRect();
            const style = getComputedStyle(cell);
            const range = document.createRange();
            range.selectNodeContents(cell);
            return (
              style.visibility === "visible" &&
              rect.width > 0 &&
              rect.height > 0 &&
              rect.top < innerHeight &&
              rect.bottom > 0 &&
              range.getBoundingClientRect().width > 0 &&
              values.includes(cell.textContent.trim())
            );
          });
        },
        { id: panel.id, values },
      );
      const text = await cells.allTextContents();
      assert(
        text.some((cell) => values.includes(cell.trim())),
        `${panel.id} must show a visible numeric grid cell matching its DataFrame: ${JSON.stringify({ cells: text.slice(0, 8), expected: values.slice(0, 8) })}`,
      );
      panel.visibleCells = text;
    } else {
      const content = locator.getByTestId("data-testid panel content");
      await content.waitFor({ state: "visible" });
      const text = (await content.textContent()).replaceAll(/\s/g, "");
      const lastValues = panel.frames.flatMap((frame) =>
        frame.fields
          .filter((field) => field.type === "number")
          .map((field) => field.displayed.at(-1))
          .filter(Boolean),
      );
      const visibleNumber = text.match(/[¥$]?(-?\d[\d,]*(?:\.\d+)?)/);
      const numericFields = panel.frames.flatMap((frame) =>
        frame.fields.filter((field) => field.type === "number"),
      );
      const precision = (visibleNumber?.[1].split(".")[1] || "").length;
      const matchesRoundedValue =
        visibleNumber &&
        numericFields.some((field) => {
          const last = field.values
            .filter((value) => typeof value === "number" && Number.isFinite(value))
            .at(-1);
          return (
            last !== undefined &&
            Number(last.toFixed(precision)) === Number(visibleNumber[1].replaceAll(",", ""))
          );
        });
      assert(
        lastValues.some((value) => text.includes(value.replaceAll(/\s/g, ""))) ||
          matchesRoundedValue,
        `${panel.id} must visibly show its rounded last non-null DataFrame value`,
      );
      if (numericFields.some((field) => field.unit === "currency:financial:¥"))
        assert(text.includes("¥"), "RMB values retain the currency symbol");
      panel.visibleText = text;
    }
  }
  return panels;
}

module.exports = { collectNativeFrames, assertRenderedData, cleanupPreviewContexts };
