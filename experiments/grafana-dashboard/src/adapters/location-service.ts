import { HistoryWrapper } from "@grafana/runtime";
import { createMemoryHistory } from "history";

// Native editor query state belongs to the embedded dashboard. The host router owns the browser URL.
export const locationService = new HistoryWrapper(createMemoryHistory({ initialEntries: ["/"] }));
