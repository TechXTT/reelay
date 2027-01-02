import type { MediaType, Principal, RequestSource, View } from "./types.ts";

export const discoverUserKey = "reelay.discover-user";
export const discoverTypeKey = "reelay.discover-type";
export const subtitleLanguageKey = "reelay.subtitle-language";

export const session = {
  principal: null as Principal | null,
  current: "dashboard" as View,
  selectedSeries: null as number | null,
  connectionStatus: "Connecting",
  refreshing: false,
  discoverUser: localStorage.getItem(discoverUserKey) ?? "",
  discoverType: (localStorage.getItem(discoverTypeKey) === "series" ? "series" : "movie") as MediaType,
  requestsOffset: 0,
  // Empty means every user, or every source. Operators only.
  requestsUser: "",
  requestsSource: "" as RequestSource | "",
  upgradesOffset: 0,
  subtitleServer: "",
  subtitleTab: "missing" as "missing" | "unknown" | "present" | "jobs",
  subtitleMediaType: "" as "" | "movie" | "episode",
  subtitleLanguage: localStorage.getItem(subtitleLanguageKey) ?? "eng",
  subtitleOffset: 0,
  subtitleLibrary: "",
  attentionOnly: false,
  // Tonight's constraints last for this page load only; never persist them.
  tonightType: "" as MediaType | "",
  tonightMaxRuntime: 0,
  tonightUnfinished: false,
  tonightOffset: 0
};

export const requestsPageSize = 100;
export const upgradesPageSize = 100;
export const subtitlesPageSize = 100;
// Matches the server's bound on one operator-triggered batch.
export const subtitleBatchLimit = 25;

const unregistered = (name: string) => () => {
  throw new Error(`session hook ${name} is not registered`);
};

// app.ts registers these at startup so views can navigate or demand authentication without importing the entry module.
export const hooks = {
  navigate: unregistered("navigate") as (view: View) => Promise<void>,
  authRequired: unregistered("authRequired") as (message: string) => void
};

// Members are signed-in Jellyfin users without operator rights; everything else acts as an operator.
export const isMember = () => session.principal?.role === "member";
