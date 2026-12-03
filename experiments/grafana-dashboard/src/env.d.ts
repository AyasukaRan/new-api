/// <reference types="@rsbuild/core/types" />

interface Window {
  grafanaBootData: import("@grafana/data").BootData;
  __grafana_build_path__?: string;
}
