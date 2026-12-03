import type { BootData, GrafanaConfig } from "@grafana/data";
import i18n from "@/i18n/config";
import { toIntlLocale } from "@/i18n/languages";
import { withBasePath } from "@/lib/base-path";

const translations = new Map<string, Promise<void>>();
const languageFiles: Record<string, string> = {
  en: "en-US",
  zhCN: "zh-Hans",
  zhTW: "zh-Hant",
  fr: "fr-FR",
  ja: "ja-JP",
  ru: "ru-RU",
  vi: "vi",
};

export async function initializeDashboardLanguage(language: string) {
  const resource = languageFiles[language];
  if (resource) {
    let loading = translations.get(language);
    if (!loading) {
      loading = fetch(withBasePath(`/public/locales/${resource}/grafana.json`))
        .then(async (response) => {
          if (!response.ok) throw new Error("Failed to load Grafana translations");
          const data: unknown = await response.json();
          if (!data || typeof data !== "object" || Array.isArray(data))
            throw new Error("Invalid Grafana translations");
          i18n.addResourceBundle(toIntlLocale(language) ?? "en", "grafana", data, true, false);
        })
        .catch((error: unknown) => {
          translations.delete(language);
          throw error;
        });
      translations.set(language, loading);
    }
    await loading;
  }
  const { initPluginTranslations } = await import("@grafana/i18n");
  await initPluginTranslations("grafana");
}

/** Initialize before importing native runtime modules; they read bootData at module scope. */
export async function loadNativeDashboard() {
  window.__grafana_build_path__ = withBasePath("/public/build/");
  window.grafanaBootData ??= {
    settings: {} as GrafanaConfig,
    assets: { dark: "", light: "" },
    navTree: [],
    user: {
      isSignedIn: false,
      id: 0,
      uid: "",
      externalUserId: "",
      login: "",
      email: "",
      name: "",
      theme: "system",
      orgCount: 0,
      orgId: 0,
      orgName: "",
      orgRole: "",
      isGrafanaAdmin: false,
      gravatarUrl: "",
      timezone: "browser",
      weekStart: "browser",
      language: i18n.language,
      permissions: {},
      analytics: { identifier: "" },
      authenticatedBy: "",
      lightTheme: false,
    },
  } satisfies BootData;
  await initializeDashboardLanguage(i18n.language);
  return import("./main");
}
