// @vitest-environment jsdom
import i18n from "i18next";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import chineseCatalog from "../../locales/zh-Hans/grafana.json";
import frenchCatalog from "../../locales/fr-FR/grafana.json";
import {
  initPluginTranslations,
  t,
  Trans,
} from "../../vendor/grafana/packages/grafana-i18n/src/i18n";

vi.mock("@/i18n/config", () => ({ default: i18n }));
afterEach(() => vi.unstubAllGlobals());

describe("native translations with host language identifiers", () => {
  it("translates the native selected time range using generated Data resources after a language switch", async () => {
    await i18n.init({
      lng: "zhCN",
      fallbackLng: "en",
      supportedLngs: ["en", "zhCN", "fr"],
      load: "currentOnly",
      resources: {
        zhCN: { translation: {} },
        "zh-CN": { grafana: chineseCatalog },
        fr: { translation: {}, grafana: frenchCatalog },
        en: { translation: {} },
      },
      interpolation: { escapeValue: false },
    });
    await initPluginTranslations("grafana");
    expect(t("grafana-data.datetime.rangeutils.lastNHours", "", { count: 6 })).toBe("过去 6 小时");
    const { rangeUtil } = await import("@grafana/data");
    // This is the actual TimeRangePicker button caption path, not the quick-range menu key.
    expect(rangeUtil.describeTimeRange({ from: "now-6h", to: "now" })).toBe("过去 6 小时");
    expect(i18n.language).toBe("zhCN");

    await i18n.changeLanguage("fr");
    await initPluginTranslations("grafana");
    expect(rangeUtil.describeTimeRange({ from: "now-1h", to: "now" })).toBe("Depuis 1\u00a0heure");
    expect(rangeUtil.describeTimeRange({ from: "now-6h", to: "now" })).toBe("Depuis 6\u00a0heures");
  });

  it("uses valid language tags for native plurals and Trans without changing the host language", async () => {
    await i18n.init({
      lng: "zhCN",
      fallbackLng: "en",
      supportedLngs: ["en", "zhCN", "zhTW", "fr"],
      load: "currentOnly",
      resources: {
        zhCN: { translation: { Host: "宿主" } },
        zhTW: { translation: { Host: "宿主" } },
        "zh-CN": { grafana: { items_other: "{{count}} 项", amount: "{{value, number}}" } },
        "zh-TW": { grafana: { items_other: "{{count}} 項" } },
        fr: {
          translation: {},
          grafana: { items_one: "{{count}} élément", items_other: "{{count}} éléments" },
        },
        en: { translation: {} },
      },
      interpolation: { escapeValue: false },
    });
    expect((await initPluginTranslations("grafana")).language).toBe("zh-CN");
    expect(t("items", "{{count}} items", { count: 2 })).toBe("2 项");
    expect(t("amount", "{{value, number}}", { value: 12500 })).toBe(
      new Intl.NumberFormat("zh-CN").format(12500),
    );
    expect(
      renderToStaticMarkup(
        createElement(Trans, { i18nKey: "items", defaults: "{{count}} items", count: 2 }),
      ),
    ).toBe("2 项");
    expect(i18n.language).toBe("zhCN");

    await i18n.changeLanguage("zhTW");
    await initPluginTranslations("grafana");
    expect(t("items", "{{count}} items", { count: 3 })).toBe("3 項");
    expect(i18n.language).toBe("zhTW");

    await i18n.changeLanguage("fr");
    await initPluginTranslations("grafana");
    expect(t("items", "{{count}} items", { count: 1 })).toBe("1 élément");
    expect(t("items", "{{count}} items", { count: 2 })).toBe("2 éléments");
  });

  it("shares translation loading across callers and keeps the host language on a switch", async () => {
    const fetcher = vi
      .fn()
      .mockResolvedValue(new Response(JSON.stringify({ greeting: "Bonjour" })));
    vi.stubGlobal("fetch", fetcher);
    const { initializeDashboardLanguage } = await import("../entry");
    await i18n.changeLanguage("fr");
    await Promise.all([initializeDashboardLanguage("fr"), initializeDashboardLanguage("fr")]);
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(fetcher).toHaveBeenCalledWith("/public/locales/fr-FR/grafana.json");
    expect(t("greeting", "Hello")).toBe("Bonjour");
    expect(i18n.language).toBe("fr");
  });

  it("retries a failed language request without caching the failure", async () => {
    const fetcher = vi
      .fn()
      .mockResolvedValueOnce(new Response("", { status: 503 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ greeting: "こんにちは" })));
    vi.stubGlobal("fetch", fetcher);
    const { initializeDashboardLanguage } = await import("../entry");
    await expect(initializeDashboardLanguage("ja")).rejects.toThrow(
      "Failed to load Grafana translations",
    );
    await initializeDashboardLanguage("ja");
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(i18n.getResource("ja", "grafana", "greeting")).toBe("こんにちは");
  });

  it("refreshes native registries after a language switch without replacing plugins or unsaved Scene state", async () => {
    window.matchMedia = (query: string): MediaQueryList => ({
      matches: false,
      media: query,
      onchange: null,
      addListener() {},
      removeListener() {},
      addEventListener() {},
      removeEventListener() {},
      dispatchEvent: () => false,
    });
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
        takeRecords() {
          return [];
        }
      },
    );
    await i18n.init({
      lng: "zhCN",
      fallbackLng: "en",
      supportedLngs: ["en", "zhCN", "fr"],
      load: "currentOnly",
      resources: {
        zhCN: { translation: {} },
        en: { translation: {} },
        "zh-CN": {
          grafana: {
            "options-ui.registry.standard-field-configs.name-unit": "单位",
            "timeseries.config.get-graph-field-config.name-line-width": "线宽",
            "timeseries.config.get-graph-field-config.aria-label-line-width": "调整线宽",
            "grafana-ui.matchers-ui.name-fields-with-name": "指定名称的字段",
          },
        },
        fr: {
          translation: {},
          grafana: {
            "options-ui.registry.standard-field-configs.name-unit": "Unité",
            "timeseries.config.get-graph-field-config.name-line-width": "Épaisseur",
            "timeseries.config.get-graph-field-config.aria-label-line-width": "Régler l’épaisseur",
            "grafana-ui.matchers-ui.name-fields-with-name": "Champs nommés",
          },
        },
      },
    });
    await initPluginTranslations("grafana");
    const { initializeNativeRuntime, refreshNativeLanguage } = await import("../runtime");
    const { standardFieldConfigEditorRegistry } = await import("@grafana/data");
    const { fieldMatchersUI } = await import("@grafana/ui");
    const { VizPanel } = await import("@grafana/scenes");
    const { loadNativePanelPlugin } = await import("../adapters/plugin-loader");
    await initializeNativeRuntime();
    // The host refreshes registries after its first bundle load too: published UI
    // may have initialized shared entries before the dashboard language was ready.
    await refreshNativeLanguage();
    const plugin = await loadNativePanelPlugin("timeseries");
    const unit = standardFieldConfigEditorRegistry.get("unit");
    const width = plugin.fieldConfigRegistry.get("custom.lineWidth");
    const matcher = fieldMatchersUI.get("byName");
    const originalMatcherComponent = matcher.component;
    const panel = new VizPanel({
      pluginId: "timeseries",
      title: "Unsaved title",
      fieldConfig: { defaults: { custom: { lineWidth: 7 } }, overrides: [] },
    });
    const draft = panel.state;
    expect(unit.name).toBe("单位");
    expect(width.name).toBe("线宽");
    expect(matcher.name).toBe("指定名称的字段");

    await i18n.changeLanguage("fr");
    await initPluginTranslations("grafana");
    await refreshNativeLanguage();
    expect(standardFieldConfigEditorRegistry.get("unit")).toBe(unit);
    expect(unit.name).toBe("Unité");
    expect(await loadNativePanelPlugin("timeseries")).toBe(plugin);
    expect(plugin.fieldConfigRegistry.get("custom.lineWidth")).toBe(width);
    expect(width.name).toBe("Épaisseur");
    expect(width.settings).toHaveProperty("ariaLabelForHandle", "Régler l’épaisseur");
    expect(fieldMatchersUI.get("byName")).toBe(matcher);
    expect(matcher.name).toBe("Champs nommés");
    expect(matcher.component).toBe(originalMatcherComponent);
    expect(panel.state).toBe(draft);
    expect(panel.state.title).toBe("Unsaved title");
    expect(panel.state.fieldConfig.defaults.custom).toEqual({ lineWidth: 7 });
    await expect(refreshNativeLanguage()).resolves.toBeUndefined();
  }, 30_000);
});
