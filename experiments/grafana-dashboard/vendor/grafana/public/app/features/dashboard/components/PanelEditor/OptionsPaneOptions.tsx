import { t } from '@grafana/i18n';

import { OptionsPaneCategory } from './OptionsPaneCategory';
import { type OptionsPaneCategoryDescriptor } from './OptionsPaneCategoryDescriptor';
import { OptionSearchEngine } from './state/OptionSearchEngine';

// Retain the native search and filters used by the Scene editor, without the legacy DashboardModel editor.
export enum OptionFilter {
  All = 'All',
  Overrides = 'Overrides',
  Recent = 'Recent',
}

export function renderSearchHits(
  allOptions: OptionsPaneCategoryDescriptor[],
  overrides: OptionsPaneCategoryDescriptor[],
  searchQuery: string
) {
  const engine = new OptionSearchEngine(allOptions, overrides);
  const { optionHits, totalCount, overrideHits } = engine.search(searchQuery);

  return (
    <div key="search results">
      <OptionsPaneCategory
        id="Found options"
        title={t('dashboard.options-pane-options.title-matched', '', {
          count: optionHits.length,
          totalCount,
          defaultValue_one: 'Matched {{count}}/{{totalCount}} options',
          defaultValue_other: 'Matched {{count}}/{{totalCount}} options',
        })}
        key="Normal options"
        forceOpen={true}
      >
        {optionHits.map((hit) => hit.renderElement(searchQuery))}
      </OptionsPaneCategory>
      {overrideHits.map((override) => override.renderElement(searchQuery))}
    </div>
  );
}
