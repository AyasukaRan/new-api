import {
  EventBusSrv,
  standardEditorsRegistry,
  standardFieldConfigEditorRegistry,
  type DataSourceInstanceSettings,
} from "@grafana/data";
import { config, setAppEvents, setDataSourceSrv, setRunRequest } from "@grafana/runtime";
import { registerRuntimeDataSource } from "@grafana/scenes";
import { fieldMatchersUI } from "@grafana/ui";
import {
  getAllOptionEditors,
  getAllStandardFieldConfigs,
} from "app/core/components/OptionsUI/registry";
import { runRequest } from "app/features/query/state/runRequest";
import { NewApiDataSource } from "./metric-datasource";
import {
  initializeNativePanelPlugins,
  refreshNativePanelPluginTranslations,
} from "./adapters/plugin-loader";
import { getFieldMatcherItems } from "../vendor/grafana/packages/grafana-ui/src/components/MatchersUI/fieldMatchersUI";
import upstream from "../upstream/manifest.json";
import { BASE_PATH, currentBaseUrl } from "@/lib/base-path";

const source = new NewApiDataSource();
let registered = false;

export async function initializeNativeRuntime() {
  config.buildInfo.version = upstream.ref.replace(/^v/, "");
  config.defaultDatasource = "new-api";
  config.appUrl = `${currentBaseUrl()}/`;
  config.appSubUrl = BASE_PATH;
  config.expressionsEnabled = false;
  config.liveEnabled = false;
  config.unifiedAlertingEnabled = false;
  config.pluginAdminEnabled = false;
  config.featureToggles = {};
  const settings: DataSourceInstanceSettings = {
    uid: source.uid,
    name: source.name,
    type: source.type,
    meta: source.meta,
    jsonData: {},
    readOnly: true,
    access: "direct",
    isDefault: true,
  };
  config.datasources = { "new-api": settings };
  setDataSourceSrv({
    async get(ref) {
      const uid = typeof ref === "string" ? ref : ref?.uid;
      if (uid && uid !== "new-api") throw new Error("Unsupported data source");
      return source;
    },
    getList: () => [settings],
    getInstanceSettings(ref) {
      const uid = typeof ref === "string" ? ref : ref?.uid;
      return !uid || uid === "new-api" ? settings : undefined;
    },
    async reload() {
      return;
    },
    registerRuntimeDataSource(entry) {
      if (!Object.is(entry.dataSource, source))
        throw new Error("Unsupported data source registration");
    },
  });
  if (!registered) {
    standardEditorsRegistry.setInit(getAllOptionEditors);
    standardFieldConfigEditorRegistry.setInit(getAllStandardFieldConfigs);
    setAppEvents(new EventBusSrv());
    setRunRequest(runRequest);
    registerRuntimeDataSource({ dataSource: source });
    registered = true;
  }
  await initializeNativePanelPlugins();
}

/** Call after the requested language bundle has loaded, before remounting the same Scene model. */
export async function refreshNativeLanguage(): Promise<void> {
  await initializeNativeRuntime();
  for (const item of getAllOptionEditors())
    Object.assign(standardEditorsRegistry.get(item.id), item);
  for (const item of getAllStandardFieldConfigs())
    Object.assign(standardFieldConfigEditorRegistry.get(item.id), item);
  for (const item of getFieldMatcherItems()) {
    const registeredItem = fieldMatchersUI.get(item.id);
    registeredItem.name = item.name;
    registeredItem.description = item.description;
  }
  await refreshNativePanelPluginTranslations();
}
