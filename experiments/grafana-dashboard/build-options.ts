import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.dirname(fileURLToPath(import.meta.url));

/** Both browser entries use one reviewed native source selection and one React/i18n runtime. */
export function nativeDashboardBuildOptions(hostRoot: string) {
  const hostRequire = createRequire(path.join(hostRoot, "package.json"));
  const packageFile =
    hostRoot === root
      ? path.join(root, "package.json")
      : hostRequire.resolve("new-api-native-grafana-dashboard/package.json");
  const nativeRequire = createRequire(packageFile);
  const dependency = (name: string) => path.dirname(nativeRequire.resolve(`${name}/package.json`));
  const nativeRouter = dependency("react-router-dom");
  const routerRequire = createRequire(path.join(nativeRouter, "package.json"));
  const shared = (name: string) => {
    try {
      return path.dirname(hostRequire.resolve(`${name}/package.json`));
    } catch {
      return dependency(name);
    }
  };
  const alias: Record<string, string> = {
    "new-api-native-grafana-dashboard$": path.join(root, "src/entry.ts"),
    app: path.join(root, "vendor/grafana/public/app"),
    img: path.join(root, "vendor/grafana/public/img"),
    // The host file dependency and retained sources must share one router context.
    "react-router-dom-v5-compat": nativeRouter,
    "react-router-dom$": nativeRouter,
    "react-router$": path.dirname(routerRequire.resolve("react-router/package.json")),
    "@grafana/runtime/internal": path.join(root, "src/adapters/runtime-internal.ts"),
    "@grafana/data/internal": path.join(root, "src/adapters/data-internal.ts"),
    "@grafana/ui/internal": path.join(root, "src/adapters/ui-internal.ts"),
    "@grafana/ui/unstable": path.join(root, "src/adapters/ui-internal.ts"),
    "@grafana/i18n/internal": path.join(
      root,
      "vendor/grafana/packages/grafana-i18n/src/internal/index.ts",
    ),
    "@grafana/i18n$": path.join(root, "vendor/grafana/packages/grafana-i18n/src/index.ts"),
  };
  for (const name of ["react", "react-dom", "i18next", "react-i18next", "@emotion/react"])
    alias[name] = shared(name);
  for (const name of ["data", "runtime", "ui", "scenes", "schema", "e2e-selectors"])
    alias[`@grafana/${name}$`] = dependency(`@grafana/${name}`);
  return {
    alias,
    // react-draggable reads this debug-only flag on drag start; browsers have no process global.
    define: { "process.env.DRAGGABLE_DEBUG": JSON.stringify(false) },
    modules: [
      "node_modules",
      path.join(hostRoot, "node_modules"),
      path.join(path.dirname(packageFile), "node_modules"),
    ],
    copy: [
      {
        from: path.join(dependency("@grafana/ui"), "dist/public/img/icons"),
        to: "public/build/img/icons",
      },
      {
        from: path.join(root, "vendor/grafana/public/img/icons"),
        to: "public/build/img/icons",
        force: true,
        priority: 10,
      },
      { from: path.join(root, "locales"), to: "public/locales" },
    ],
  };
}
