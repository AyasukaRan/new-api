import path from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig } from "@rsbuild/core";
import { pluginReact } from "@rsbuild/plugin-react";
import { pluginTailwindcss } from "@rsbuild/plugin-tailwindcss";
import { nativeDashboardBuildOptions } from "./build-options";

const root = path.dirname(fileURLToPath(import.meta.url));
const native = nativeDashboardBuildOptions(root);

export default defineConfig({
  plugins: [pluginReact(), pluginTailwindcss()],
  source: {
    entry: { index: "./src/bootstrap.ts" },
    define: {
      ...native.define,
      "import.meta.env.VITE_BASE_PATH": JSON.stringify(""),
      "import.meta.env.DEV": JSON.stringify(false),
    },
  },
  resolve: {
    alias: {
      ...native.alias,
      "@": path.resolve(root, "../../web/src"),
    },
  },
  html: { title: "new-api · Grafana native dashboard" },
  output: { copy: native.copy },
  tools: { rspack: { resolve: { modules: native.modules } } },
});
