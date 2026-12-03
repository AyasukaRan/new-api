import { OpenFeature } from '@openfeature/react-sdk';

// Ensure the module augmentation is pulled in
import './openfeature-types.gen.d.ts';

// Retain the native core client; the host supplies flags without Grafana's OFREP backend or developer overrides.
const GRAFANA_CORE_OPEN_FEATURE_DOMAIN = 'internal-grafana-core';

/**
 * Get the OpenFeature client for Grafana core.
 * Prefer to instead use the React hooks for evaluating feature flags instead as they remain up to date with the latest flag values.
 * If you must use this client directly, do not store the evaluation result for later - always call `getFeatureFlagClient().getFooValue()` just
 * in time when you use it to ensure you get the latest value.
 */
export function getFeatureFlagClient() {
  return OpenFeature.getClient(GRAFANA_CORE_OPEN_FEATURE_DOMAIN);
}
