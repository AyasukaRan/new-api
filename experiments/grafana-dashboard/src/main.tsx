import { Global } from "@emotion/react";
import { createTheme, ThemeContext } from "@grafana/data";
import { config } from "@grafana/runtime";
import { getFeatureFlagClient } from "@grafana/runtime/internal";
import { PortalContainer } from "@grafana/ui";
import { OpenFeatureProvider } from "@openfeature/react-sdk";
import i18n from "i18next";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Router } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { ErrorState } from "@/components/error-state";
import { LoadingState } from "@/components/loading-state";
import { useTheme } from "@/context/theme-provider";
import { resolveAuthentication } from "@/lib/auth-session";
import { hasPermission } from "@/lib/admin-permissions";
import { handleServerError } from "@/lib/handle-server-error";
import { getServerErrorMessage } from "@/lib/server-error-message";
import { ROLE } from "@/lib/roles";
import { useThemeColor } from "@/lib/theme-color";
import { useAuthStore } from "@/stores/auth-store";
import { getDashboardGridStyles } from "../vendor/grafana/packages/grafana-ui/src/themes/GlobalStyles/dashboardGrid";
import { getUplotStyles } from "../vendor/grafana/packages/grafana-ui/src/themes/GlobalStyles/uPlot";
import { createDashboard } from "./dashboard-config";
import { loadDashboard, saveDashboard } from "./dashboard-api";
import { HostDashboard } from "./host-dashboard";
import { subscribeAnalyticsScope } from "./analytics-scope";
import { HostDashboardContext } from "./adapters/dashboard-context";
import type { DashboardAnalyticsScope } from "@/features/dashboard/types";
import { locationService } from "./adapters/location-service";
import { initializeNativeRuntime, refreshNativeLanguage } from "./runtime";
import { initializeDashboardLanguage } from "./entry";
import "./dashboard.css";

let runtime: Promise<void> | undefined;

export default function NativeDashboard(props: {
  onScopeChange?: (scope: DashboardAnalyticsScope | undefined) => void;
  scopeSearch?: Record<string, unknown>;
}) {
  const { t } = useTranslation();
  const user = useAuthStore((state) => state.auth.user);
  const sessionID = useAuthStore((state) => state.auth.session?.sid);
  const identity = `${user?.id ?? 0}:${sessionID ?? ""}:${user?.role ?? 0}`;
  const canManage = (user?.role ?? 0) >= ROLE.ADMIN;
  const { resolvedTheme } = useTheme();
  const primary = useThemeColor("--primary");
  const primaryForeground = useThemeColor("--primary-foreground");
  const background = useThemeColor("--background");
  const card = useThemeColor("--card");
  const popover = useThemeColor("--popover");
  const foreground = useThemeColor("--foreground");
  const muted = useThemeColor("--muted-foreground");
  const border = useThemeColor("--border");
  const theme = useMemo(
    () =>
      createTheme({
        colors: {
          mode: resolvedTheme,
          primary: { main: primary, contrastText: primaryForeground },
          accent: { main: primary, contrastText: primaryForeground },
          background: {
            canvas: background,
            page: background,
            primary: card,
            secondary: popover,
            elevated: popover,
          },
          text: { primary: foreground, secondary: muted, link: primary },
          border: { weak: border, medium: border },
          action: { selectedBorder: primary },
        },
        typography: {
          fontFamily: getComputedStyle(document.body).fontFamily,
          htmlFontSize:
            Number.parseFloat(getComputedStyle(document.documentElement).fontSize) || 16,
        },
      }),
    [
      resolvedTheme,
      primary,
      primaryForeground,
      background,
      card,
      popover,
      foreground,
      muted,
      border,
    ],
  );
  useLayoutEffect(() => {
    config.theme2 = theme;
    config.theme = theme.v1;
  }, [theme]);
  const [result, setResult] = useState<{ identity: string; model: HostDashboard }>();
  const scopeSearch = useRef(props.scopeSearch);
  useLayoutEffect(() => {
    scopeSearch.current = props.scopeSearch;
    if (result?.identity === identity) result.model.applyScopeSearch(props.scopeSearch);
  }, [props.scopeSearch, result, identity]);
  const [error, setError] = useState<{ identity: string; reason: unknown }>();
  const [attempt, setAttempt] = useState(0);
  const [renderLanguage, setRenderLanguage] = useState(i18n.language);
  const history = locationService.getHistory();
  const [location, setLocation] = useState(history.location);
  useLayoutEffect(() => {
    Object.assign(config.bootData.user, {
      isSignedIn: Boolean(user),
      id: user?.id ?? 0,
      uid: user ? String(user.id) : "",
      login: user?.username ?? "",
      email: user?.email ?? "",
      name: user?.display_name || user?.username || "",
      isGrafanaAdmin: (user?.role ?? 0) >= ROLE.SUPER_ADMIN,
      permissions: {},
    });
    return () => {
      Object.assign(config.bootData.user, {
        isSignedIn: false,
        id: 0,
        uid: "",
        login: "",
        email: "",
        name: "",
        isGrafanaAdmin: false,
        permissions: {},
      });
    };
  }, [user, sessionID]);
  useEffect(() => history.listen((next) => setLocation(next)), [history]);
  useEffect(() => {
    if (!canManage) return;
    let active = true;
    const language = i18n.language;
    void initializeDashboardLanguage(language)
      .then(async () => {
        if (!active) return;
        await refreshNativeLanguage();
        if (active) setRenderLanguage(language);
      })
      .catch((reason: unknown) => {
        if (active) handleServerError(reason, t("Failed to load"));
      });
    return () => {
      active = false;
    };
  }, [i18n.language, t, canManage]);
  useEffect(() => {
    const controller = new AbortController();
    setResult(undefined);
    setError(undefined);
    void resolveAuthentication()
      .then(async () => {
        if (controller.signal.aborted || !canManage) return;
        const [, envelope] = await Promise.all([
          (runtime ??= initializeNativeRuntime().catch((reason: unknown) => {
            runtime = undefined;
            throw reason;
          })),
          loadDashboard(controller.signal),
        ]);
        if (controller.signal.aborted) return;
        const dashboard =
          envelope.dashboard ??
          createDashboard(
            i18n.t("Dashboard"),
            hasPermission(useAuthStore.getState().auth.user, "channel", "read"),
            (useAuthStore.getState().auth.user?.role ?? 0) >= ROLE.SUPER_ADMIN,
          );
        const model = new HostDashboard(
          { ...envelope, dashboard },
          { save: saveDashboard, load: loadDashboard },
        );
        model.applyScopeSearch(scopeSearch.current);
        setResult({ identity, model });
      })
      .catch((reason: unknown) => {
        if (!controller.signal.aborted) setError({ identity, reason });
      });
    return () => controller.abort();
  }, [attempt, identity, canManage]);
  useEffect(() => {
    if (!canManage || result?.identity !== identity || !props.onScopeChange) return;
    const stop = subscribeAnalyticsScope(result.model, props.onScopeChange);
    return () => {
      stop();
      props.onScopeChange?.(undefined);
    };
  }, [result, identity, canManage, props.onScopeChange]);
  if (!canManage) return null;
  if (error?.identity === identity)
    return (
      <ErrorState
        description={getServerErrorMessage(error.reason, t("Failed to load"))}
        onRetry={() => setAttempt((value) => value + 1)}
      />
    );
  // Hide the prior scene in this render; effect cleanup then cancels its requests.
  if (result?.identity !== identity) return <LoadingState />;
  return (
    <ThemeContext.Provider value={theme}>
      <OpenFeatureProvider client={getFeatureFlagClient()}>
        <Global
          styles={[
            getDashboardGridStyles(theme),
            getUplotStyles(theme),
            // Native controls inherit Grafana's body typography, including portaled menus.
            { ".native-dashboard, #grafana-portal-container": { ...theme.typography.body } },
          ]}
        />
        {createPortal(<PortalContainer />, document.body)}
        <Router location={location} navigator={history}>
          <HostDashboardContext.Provider value={result.model}>
            <result.model.Component key={renderLanguage} model={result.model} />
          </HostDashboardContext.Provider>
        </Router>
      </OpenFeatureProvider>
    </ThemeContext.Provider>
  );
}
