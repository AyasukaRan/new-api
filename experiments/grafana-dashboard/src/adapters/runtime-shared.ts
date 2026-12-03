// Both retained private sources and npm modules must share Grafana's runtime singletons.
export { config, getBackendSrv } from "@grafana/runtime";
