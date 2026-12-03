import { useCallback, useMemo } from 'react';

import {
  alignTimeRangeCompareData,
  DashboardCursorSync,
  type DataFrame,
  DataFrameType,
  FieldType,
  type PanelProps,
  shouldAlignTimeCompare,
  useDataLinksContext,
} from '@grafana/data';
import { PanelDataErrorView } from '@grafana/runtime';
import { TooltipDisplayMode, VizOrientation } from '@grafana/schema';
import {
  usePanelContext,
  useTheme2,
} from '@grafana/ui';
import { EventBusPlugin, KeyboardPlugin, TooltipPlugin2, XAxisInteractionAreaPlugin, TooltipHoverMode } from '@grafana/ui/internal';
import { TimeSeries } from 'app/core/components/TimeSeries/TimeSeries';
import { getFilterByGroupedLabels } from 'app/features/panel/filters/adhoc';

import { TimeSeriesTooltip } from './TimeSeriesTooltip';
import { type Options } from './panelcfg.gen';
import { OutsideRangePlugin } from './plugins/OutsideRangePlugin';
import { getComparisonFieldPairs, getTimezones, prepareGraphableFields } from './utils';

interface TimeSeriesPanelProps extends PanelProps<Options> {}

export const TimeSeriesPanel = ({
  data,
  timeRange,
  timeZone,
  width,
  height,
  options,
  fieldConfig,
  onChangeTimeRange,
  onOptionsChange,
  replaceVariables,
  id,
  title,
}: TimeSeriesPanelProps) => {
  const {
    sync,
    eventsScope,
    eventBus,
    canExecuteActions,
    getFiltersBasedOnGrouping,
    onAddAdHocFilters,
  } = usePanelContext();
  const theme = useTheme2();

  const { dataLinkPostProcessor } = useDataLinksContext();

  const userCanExecuteActions = useMemo(() => canExecuteActions?.() ?? false, [canExecuteActions]);
  // Vertical orientation is not available for users through config.
  // It is simplified version of horizontal time series panel and it does not support all plugins.
  const isVerticallyOriented = options.orientation === VizOrientation.Vertical;
  const {
    frames,
    compareDiffMs,
    warning: prepWarning,
  } = useMemo(() => {
    const { frames: graphable, warn } = prepareGraphableFields(data.series, theme, timeRange);
    if (warn) {
      return { frames: graphable, warning: warn };
    }

    const compareDiffMs: number[] = [0];

    const frames = graphable.map((frame: DataFrame) => {
      const diffMs = frame.meta?.timeCompare?.diffMs ?? 0;

      frame.fields.forEach((field) => {
        if (field.type !== FieldType.time) {
          compareDiffMs.push(diffMs);
        }
      });

      if (diffMs !== 0) {
        // Only shift a compare frame that still sits in its historical window, so repeated
        // preparation of already aligned frames doesn't shift them again
        const needsAlignment = shouldAlignTimeCompare(frame, timeRange);

        if (needsAlignment) {
          return alignTimeRangeCompareData(frame, diffMs, theme);
        }
      }

      return frame;
    });

    return { frames, compareDiffMs };
  }, [data.series, timeRange, theme]);

  const timezones = useMemo(() => getTimezones(options.timezone, timeZone), [options.timezone, timeZone]);
  const suggestions = useMemo(() => {
    if (frames?.length && frames.every((df) => df.meta?.type === DataFrameType.TimeSeriesLong)) {
      return {
        message: 'Long data must be converted to wide',
      };
    }
    return undefined;
  }, [frames, id]);

  const cursorSync = sync?.() ?? DashboardCursorSync.Off;

  const onPinnedToSidebarChange = useCallback(
    (pinned: boolean) => {
      onOptionsChange({ ...options, legend: { ...options.legend, facetedFilterPinned: pinned } });
    },
    [onOptionsChange, options]
  );

  const getFilterByGroupedLabelsModel = useCallback(
    (frame: DataFrame, seriesIdx: number | null | undefined) =>
      getFilterByGroupedLabels(frame, seriesIdx, getFiltersBasedOnGrouping, onAddAdHocFilters, {
        checkFilterablePanelsFlag: false,
      }),
    [getFiltersBasedOnGrouping, onAddAdHocFilters]
  );

  if (!frames?.length || suggestions) {
    return (
      <PanelDataErrorView
        panelId={id}
        message={suggestions?.message ?? prepWarning}
        fieldConfig={fieldConfig}
        data={data}
        needsTimeField={true}
        needsNumberField={true}
      />
    );
  }

  return (
    <TimeSeries
      frames={frames}
      structureRev={data.structureRev}
      timeRange={timeRange}
      timeZone={timezones}
      width={width}
      height={height}
      legend={options.legend}
      options={options}
      replaceVariables={replaceVariables}
      dataLinkPostProcessor={dataLinkPostProcessor}
      cursorSync={cursorSync}
      onPinnedToSidebarChange={onPinnedToSidebarChange}
    >
      {(uplotConfig, alignedFrame) => {
        const compFieldPairs = getComparisonFieldPairs(alignedFrame, frames!);
        return (
          <>
            {!options.disableKeyboardEvents && <KeyboardPlugin config={uplotConfig} />}
            {cursorSync !== DashboardCursorSync.Off && (
              <EventBusPlugin config={uplotConfig} eventBus={eventBus} frame={alignedFrame} />
            )}
            <XAxisInteractionAreaPlugin config={uplotConfig} queryZoom={onChangeTimeRange} />
            {options.tooltip.mode !== TooltipDisplayMode.None && (
              <TooltipPlugin2
                config={uplotConfig}
                hoverMode={
                  options.tooltip.mode === TooltipDisplayMode.Single ? TooltipHoverMode.xOne : TooltipHoverMode.xAll
                }
                queryZoom={onChangeTimeRange}
                clientZoom={true}
                syncMode={cursorSync}
                syncScope={eventsScope}
                render={(u, dataIdxs, seriesIdx, isPinned = false, dismiss, timeRange2, viaSync, dataLinks) => {
                  return (
                    // not sure it header time here works for annotations, since it's taken from nearest datapoint index
                    <TimeSeriesTooltip
                      series={alignedFrame}
                      dataIdxs={dataIdxs}
                      seriesIdx={seriesIdx}
                      mode={viaSync ? TooltipDisplayMode.Multi : options.tooltip.mode}
                      sortOrder={options.tooltip.sort}
                      hideZeros={options.tooltip.hideZeros}
                      isPinned={isPinned}
                      maxHeight={options.tooltip.maxHeight}
                      replaceVariables={replaceVariables}
                      dataLinks={dataLinks}
                      filterByGroupedLabels={getFilterByGroupedLabelsModel(alignedFrame, seriesIdx)}
                      canExecuteActions={userCanExecuteActions}
                      timeCompare={{
                        diffMs: compareDiffMs,
                        fieldPairs: compFieldPairs,
                        colorMode: options.timeCompare?.colorMode,
                      }}
                    />
                  );
                }}
                maxWidth={options.tooltip.maxWidth}
              />
            )}
            {!isVerticallyOriented && (
                <OutsideRangePlugin config={uplotConfig} onChangeTimeRange={onChangeTimeRange} />
            )}
          </>
        );
      }}
    </TimeSeries>
  );
};
