import i18n from "@/i18n/config";
import { convertDetectedLanguage, normalizeInterfaceLanguage } from "@/i18n/languages";
import { ThemeProvider } from "@/context/theme-provider";
import { createElement } from "react";
import { createRoot } from "react-dom/client";
import { loadNativeDashboard } from "./entry";
import "./style.css";

async function start() {
  const language = new URLSearchParams(location.search).get("lang");
  if (language)
    await i18n.changeLanguage(normalizeInterfaceLanguage(convertDetectedLanguage(language)));
  const { default: NativeDashboard } = await loadNativeDashboard();
  const root = document.getElementById("root");
  if (!root) throw new Error("Dashboard root missing");
  createRoot(root).render(createElement(ThemeProvider, null, createElement(NativeDashboard)));
}

void start().catch((error: unknown) => {
  const root = document.getElementById("root");
  if (root) {
    root.setAttribute("role", "alert");
    root.textContent = i18n.t("Failed to load");
  }
  console.error(error instanceof Error ? error.message : "Dashboard initialization failed");
});
