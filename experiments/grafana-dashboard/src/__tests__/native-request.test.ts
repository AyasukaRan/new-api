// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { Observable, Subject, firstValueFrom } from "rxjs";
import {
  BusEventWithPayload,
  createDataFrame,
  dateTime,
  getValueFormat,
  LoadingState,
  type DataQueryRequest,
  type DataQueryResponse,
  type DataSourceApi,
  type PanelData,
} from "@grafana/data";
import { getAppEvents } from "@grafana/runtime";
import { runRequest } from "../../vendor/grafana/public/app/features/query/state/runRequest";
import { initializeNativeRuntime } from "../runtime";
import { locationService } from "../adapters/location-service";

vi.mock("../adapters/plugin-loader", () => ({
  initializeNativePanelPlugins: vi.fn(async () => {}),
  refreshNativePanelPluginTranslations: vi.fn(async () => {}),
}));

// jsdom has no media-query API; uPlot reads device pixel ratio during module initialization.
vi.hoisted(() => {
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
});

function request(): DataQueryRequest {
  return {
    app: "dashboard",
    requestId: "native-request-test",
    interval: "1m",
    intervalMs: 60_000,
    scopedVars: {},
    timezone: "UTC",
    startTime: 0,
    range: {
      from: dateTime(0),
      to: dateTime(60_000),
      raw: { from: dateTime(0), to: dateTime(60_000) },
    },
    targets: [{ refId: "A" }, { refId: "B" }, { refId: "hidden", hide: true }],
  };
}

function frame(refId: string, value: number) {
  return createDataFrame({ refId, fields: [{ name: "value", values: [value] }] });
}

describe("retained Grafana runRequest", () => {
  it("keeps native panel navigation inside the dashboard without changing the host browser route", () => {
    const url = window.location.href;
    const entries = window.history.length;
    const changed = vi.fn();
    const unlisten = locationService.getHistory().listen(changed);
    try {
      locationService.partial({ editPanel: "panel-1", tab: "queries" });
      expect(locationService.getSearchObject()).toMatchObject({
        editPanel: "panel-1",
        tab: "queries",
      });
      expect(changed).toHaveBeenCalledOnce();
      expect(window.location.href).toBe(url);
      expect(window.history.length).toBe(entries);
      locationService.partial({ editPanel: null, tab: null });
      expect(locationService.getSearchObject()).not.toHaveProperty("editPanel");
      expect(changed).toHaveBeenCalledTimes(2);
      expect(window.location.href).toBe(url);
    } finally {
      unlisten();
      locationService.partial({ editPanel: null, tab: null }, true);
    }
  });

  it("provides the native application event bus for panel interactions and retains subscribers across initialization", async () => {
    class PanelInteraction extends BusEventWithPayload<{ panelId: string }> {
      static type = "panel-interaction";
    }
    await initializeNativeRuntime();
    const bus = getAppEvents();
    expect(bus).toBeDefined();
    const received = vi.fn();
    const subscription = bus.subscribe(PanelInteraction, received);
    try {
      await initializeNativeRuntime();
      getAppEvents().publish(new PanelInteraction({ panelId: "panel-1" }));
      expect(received).toHaveBeenCalledOnce();
      expect(received.mock.calls[0][0].payload).toEqual({ panelId: "panel-1" });
    } finally {
      subscription.unsubscribe();
    }
  });

  it("formats yuan as currency with the requested precision rather than printing an unknown unit identifier", () => {
    expect(getValueFormat("currency:financial:¥")(1234.567, 4)).toMatchObject({
      prefix: "¥",
      text: "1,234.5670",
    });
    expect(getValueFormat("currency:financial:¥")(0.000032, 6)).toMatchObject({
      prefix: "¥",
      text: "0.000032",
    });
  });

  it("replaces a stable multi-query snapshot even when its first frame is removed or it becomes empty", () => {
    const packets = new Subject<DataQueryResponse>();
    const datasource = { query: () => packets } as unknown as DataSourceApi;
    const results: PanelData[] = [];
    const subscription = runRequest(datasource, request()).subscribe((value) =>
      results.push(value),
    );
    const key = "new-api-dashboard-batch";
    packets.next({ key, data: [frame("A", 1), frame("B", 2)], state: LoadingState.Streaming });
    packets.next({ key, data: [frame("B", 3)], state: LoadingState.Streaming });
    packets.next({ key, data: [], state: LoadingState.Streaming });
    expect(results[1].series.map((item) => item.refId)).toEqual(["B"]);
    expect(results[1].series[0].fields[0].values).toEqual([3]);
    expect(results[2].series).toEqual([]);
    subscription.unsubscribe();
  });

  it("merges packets, replaces the same key, and removes hidden query frames", () => {
    const packets = new Subject<DataQueryResponse>();
    const datasource = { query: () => packets } as unknown as DataSourceApi;
    const results: PanelData[] = [];
    const subscription = runRequest(datasource, request()).subscribe((value) =>
      results.push(value),
    );

    packets.next({
      key: "A",
      data: [frame("A", 1), frame("hidden", 9)],
      state: LoadingState.Streaming,
    });
    packets.next({ key: "B", data: [frame("B", 2)], state: LoadingState.Streaming });
    packets.next({ key: "A", data: [frame("A", 3)], state: LoadingState.Streaming });

    expect(results).toHaveLength(3);
    expect(results[2].state).toBe(LoadingState.Streaming);
    expect(results[2].series.map((item) => [item.refId, item.fields[0].values[0]])).toEqual([
      ["A", 3],
      ["B", 2],
    ]);
    subscription.unsubscribe();
  });

  it("reports malformed packets as an error rather than treating objects as data arrays", () => {
    const packets = new Subject<DataQueryResponse>();
    const datasource = { query: () => packets } as unknown as DataSourceApi;
    const results: PanelData[] = [];
    const errorLog = vi.spyOn(console, "error").mockImplementation(() => undefined);
    const subscription = runRequest(datasource, request()).subscribe((value) =>
      results.push(value),
    );
    try {
      packets.next({ data: {} } as unknown as DataQueryResponse);
      expect(results).toHaveLength(1);
      expect(results[0].state).toBe(LoadingState.Error);
      expect(results[0].error?.message).toContain("Expected response data to be array");
    } finally {
      subscription.unsubscribe();
      errorLog.mockRestore();
    }
  });

  it("releases its datasource subscription when the panel stops listening", () => {
    const dispose = vi.fn();
    const opened = vi.fn();
    const source = new Observable<DataQueryResponse>(() => {
      opened();
      return dispose;
    });
    const datasource = { query: () => source } as unknown as DataSourceApi;
    const subscription = runRequest(datasource, request()).subscribe();
    expect(opened).toHaveBeenCalledTimes(1);
    subscription.unsubscribe();
    expect(dispose).toHaveBeenCalledTimes(1);
  });

  it("returns an empty completed result without querying when there are no targets", async () => {
    const query = vi.fn();
    const datasource = { query } as unknown as DataSourceApi;
    const input = request();
    input.targets = [];
    const result = await firstValueFrom(runRequest(datasource, input));
    expect(result.state).toBe(LoadingState.Done);
    expect(result.series).toEqual([]);
    expect(query).not.toHaveBeenCalled();
  });
});
