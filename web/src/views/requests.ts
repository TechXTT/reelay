import { languageName } from "../subtitle-languages.ts";
import { api, esc } from "../api.ts";
import { hooks, isMember, requestsPageSize, session } from "../session.ts";
import type { ItemList, JellyfinUser, MediaRequest, RequestListResponse, RequestMonitorMode, RequestSource } from "../types.ts";
import { bindAll, bindRequest, content, date, jsonRequest, option, percent, pick, runControl, showError, state, userKey, userOptions } from "../ui.ts";
import { openDiagnostics } from "./diagnostics.ts";
import { trialLabel } from "./discover.ts";

const retryableStates = ["wanted", "failed", "import_failed", "attention_needed", "searching", "cancelled"];
let viewGeneration = 0;

function monitorLabel(mode: RequestMonitorMode) {
  if (mode === "latest_season") return "Latest season";
  if (mode === "all") return "All episodes";
  return "Future episodes";
}

const sourceLabels: Record<RequestSource, string> = { reelay: "Added in Reelay", jellyfin: "Requested in Jellyfin" };

function requestsHead(users: JellyfinUser[], user: JellyfinUser | undefined, hasMore: boolean) {
  const source = session.requestsSource;
  const intro = user ? `Requests by ${esc(user.display_name)}` : source === "reelay" ? "Titles an operator added in Reelay" : source === "jellyfin" ? "Titles requested by Jellyfin users" : "Everything added in Reelay or requested in Jellyfin";
  return `<div class="page-head requests-head"><div><h1>Requests</h1><p>${intro} · follow each title until it is available in Jellyfin</p></div>
    <div class="row-actions">${isMember() ? "" : `<label class="request-user">Source<select id="requests-source">${option("", "All requests", source)}${option("reelay", sourceLabels.reelay, source)}${option("jellyfin", sourceLabels.jellyfin, source)}</select></label>
    ${users.length ? `<label class="request-user">Jellyfin user<select id="requests-user" ${source === "reelay" ? "disabled" : ""}>${option("", "All users", user ? userKey(user) : "")}${userOptions(users, user ? userKey(user) : "")}</select></label>` : ""}`}
    <button class="command" id="refresh-requests" aria-label="Refresh requests">↻ <span>Refresh</span></button></div></div>
    <div class="row-actions request-filters"><button class="command requests-attention" aria-pressed="${session.attentionOnly}">${session.attentionOnly ? "Show all requests" : "Attention needed"}</button><button class="command requests-previous" ${session.requestsOffset===0 ? "disabled" : ""}>Newer</button><button class="command requests-next" ${!hasMore ? "disabled" : ""}>Older</button></div>`;
}

// The API resource behind a row: the request, or the title when nobody in
// particular requested it.
export function recordPath(record: MediaRequest) {
  if (record.id) return `/api/v1/requests/${record.id}`;
  return `/api/v1/${record.media_type === "movie" ? "movies" : "series"}/${record.subject_id}`;
}

function provenance(record: MediaRequest) {
  const sources = record.sources ?? [];
  if (!sources.length) return "";
  // A withdrawn request still explains where the title came from.
  const names = (record.requesters ?? []).map(requester =>
    `${requester.display_name || "Unknown user"}${requester.cancelled_at ? " (withdrawn)" : ""}`);
  return `<div class="request-detail request-source"><span>Source</span><div>${sources.map(source => `<span class="state state-source-${source}">${sourceLabels[source]}</span>`).join(" ")}</div>
      ${names.length ? `<small>Requested by ${esc(names.join(", "))}</small>` : ""}</div>`;
}

function requestProgress(record: MediaRequest) {
  return `<div class="request-progress"><span>Progress</span>${record.media_type === "series" && record.total_episodes > 0 ? `<strong>${record.imported_episodes} of ${record.total_episodes} known episodes</strong>` : `<strong>${percent(record.progress).toFixed(0)}%</strong>`}
        ${record.progress > 0 && !record.available ? `<div class="progress"><i style="width:${percent(record.progress)}%"></i></div>` : ""}</div>`;
}

function requestTrialLine(record: MediaRequest) {
  if (!record.trial) return "";
  return `<small class="request-next">${esc(trialLabel(record.trial.scope))} · ${record.trial.watched_episodes} of ${record.trial.episode_limit || "?"} watched · ${esc(record.trial.state.replaceAll("_"," "))}</small>${record.trial.state==="awaiting_vote" ? `<button class="command trial-review">Rate and choose Continue / Stop in Discover</button>` : ""}`;
}

function requestWait(record: MediaRequest) {
  if (!record.waiting_for) return record.download_wait ? `<p class="request-next">${esc(record.download_wait)}</p>` : "";
  return `<div class="request-wait${record.needs_action ? " request-wait-action" : ""}"><strong>${esc(record.waiting_for)}</strong>
      <small>${record.next_check_at ? `Next check ${esc(date(record.next_check_at))} · ` : ""}${esc(record.action_hint ?? "")}</small></div>`;
}

function requestControls(record: MediaRequest) {
  const retryable = (record.media_type === "series" || !record.available) && retryableStates.includes(record.state);
  return `<div class="row-actions request-controls">${record.jellyfin_url ? `<a class="preview-external" href="${esc(record.jellyfin_url)}" target="_blank" rel="noopener noreferrer">${record.ready_episode ? `Play ${esc(episodeCode(record.ready_season ?? 0, record.ready_episode))}` : "Open in Jellyfin"}</a>` : ""}
      ${record.can_retry_import ? `<button class="command compact request-action" data-path="${esc(recordPath(record))}" data-action="retry_import">Retry import</button>` : ""}
      ${retryable ? `<button class="command compact request-action" data-path="${esc(recordPath(record))}" data-action="retry">${record.can_retry_import ? "Search again" : "Retry"}</button>` : ""}
      ${record.user_id && !record.cancelled_at ? `<button class="command compact request-action" data-path="${esc(recordPath(record))}" data-action="cancel">Withdraw request</button>` : ""}<button class="command compact request-details" data-path="${esc(recordPath(record))}">Diagnostics</button></div>`;
}

function episodeCode(season: number, episode: number) {
  return `S${String(season).padStart(2, "0")}E${String(episode).padStart(2, "0")}`;
}

// A confirmed episode is shown by number; a series parent alone only proves the series is listed.
function availabilityBadge(record: MediaRequest) {
  if (record.ready_episode) return `<span class="state state-available">${esc(episodeCode(record.ready_season ?? 0, record.ready_episode))} ready in Jellyfin</span>`;
  if (!record.available) return "";
  return `<span class="state state-available">${record.media_type === "series" ? "Series listed in Jellyfin" : "Available in Jellyfin"}</span>`;
}

export function requestRow(record: MediaRequest) {
  const subtitleLabels = { present: `Subtitles: ${(record.subtitle_languages ?? []).map(languageName).join(", ") || "available"}`, missing: "No subtitles", unknown: "Subtitles not checked" };
  return `<article class="request-row">
      <div class="request-title"><strong>${esc(record.title)}</strong><small>${esc(record.media_type)}${record.year ? ` · ${esc(record.year)}` : ""}</small></div>
      <div class="request-status"><span>Status</span>${state(record.state)}${availabilityBadge(record)}${record.subtitle_coverage ? `<small>${esc(subtitleLabels[record.subtitle_coverage])}</small>` : ""}</div>
      ${requestProgress(record)}
      ${provenance(record)}
      <div class="request-detail"><span>${record.added_at && !record.requesters?.length ? "Added" : "Requested"}</span><strong>${esc(date(record.requested_at))}</strong>${record.last_activity_at ? `<small>Last activity ${esc(date(record.last_activity_at))}</small>` : ""}</div>
      ${record.quality_profile ? `<div class="request-detail"><span>Quality profile</span><strong>${esc(record.quality_profile)}</strong></div>` : ""}
      ${record.media_type === "series" && record.monitor_mode ? `<div class="request-detail"><span>Requested scope</span><strong>${esc(monitorLabel(record.monitor_mode))}</strong></div>` : ""}
      ${record.last_error ? `<p class="request-error">${esc(record.last_error)}</p>` : ""}
      ${requestWait(record)}
      ${record.next_search_at && !record.next_check_at ? `<small class="request-next">Next search ${esc(date(record.next_search_at))}</small>` : ""}
      ${record.seasons?.length ? `<small class="request-next">Requested seasons: ${esc(record.seasons.join(", "))}</small>` : ""}
      ${requestTrialLine(record)}
      ${requestControls(record)}
    </article>`;
}

// Older servers answered null instead of an empty list.
export function requestRecords(page: RequestListResponse) {
  return page.items ?? [];
}

export function requestList(records: MediaRequest[], empty: string) {
  return `<div class="request-list">${records.length ? records.map(requestRow).join("") : `<div class="empty">${esc(empty)}</div>`}</div>`;
}

export async function requestsView() {
  const generation = ++viewGeneration;
  const offset = session.requestsOffset;
  const attention = session.attentionOnly;
  const users = (await api<ItemList<JellyfinUser>>("/api/v1/integrations/jellyfin/users")).items ?? [];
  if (session.current !== "requests" || generation !== viewGeneration) return;
  const user = isMember() ? users[0] : users.find(value => userKey(value) === session.requestsUser);
  const source = session.requestsSource;
  const query = new URLSearchParams({ offset: String(offset), attention: String(attention) });
  if (!isMember() && source) query.set("source", source);
  if (user && (isMember() || source !== "reelay")) {
    query.set("server_id", user.server_id);
    query.set("user_id", user.user_id);
  }
  const requestPage = await api<RequestListResponse>(`/api/v1/requests?${query}`);
  const records = requestRecords(requestPage);
  if (session.current !== "requests" || generation !== viewGeneration) return;
  const shown = source === "reelay" ? undefined : user;
  const empty = attention ? "No requests need attention on this page." : shown ? `No requests for ${shown.display_name} on this page.` : "No requests on this page.";
  bindRequestsView(content(`${requestsHead(users, shown, requestPage.has_more)}
    ${requestList(records, empty)}`));
}

function bindRequestsView(node: HTMLElement) {
  const reload = () => void requestsView().catch(showError);
  const filter = (selector: string, apply: (value: string) => void) => {
    const select = node.querySelector<HTMLSelectElement>(selector);
    if (select) select.onchange = () => {
      session.requestsOffset = 0;
      apply(select.value);
      pick<HTMLElement>(node, ".request-list").innerHTML = `<div class="loading">Loading requests…</div>`;
      reload();
    };
  };
  filter("#requests-user", value => { session.requestsUser = value; });
  filter("#requests-source", value => { session.requestsSource = value as RequestSource | ""; });
  const refresh = pick<HTMLButtonElement>(node, "#refresh-requests");
  refresh.onclick = () => void runControl(refresh, requestsView);
  bindAll<HTMLButtonElement>(node, ".trial-review", button => button.onclick = () => void hooks.navigate("discover"));
  bindAll<HTMLButtonElement>(node, ".request-action", button => {
    const action = button.dataset.action;
    bindRequest(button, `${button.dataset.path}/actions`, jsonRequest("POST", { action }),
      action === "cancel" ? "Request withdrawn; shared downloads continue" : action === "retry_import" ? "Import retry scheduled" : "Retry scheduled", requestsView);
  });
  bindAll<HTMLButtonElement>(node, ".request-details", button => button.onclick = () =>
    void openDiagnostics({ path: button.dataset.path!, grabPath: button.dataset.path!, reload: requestsView }).catch(showError));
  pick<HTMLButtonElement>(node, ".requests-attention").onclick = () => {
    session.attentionOnly = !session.attentionOnly;
    session.requestsOffset = 0;
    reload();
  };
  pick<HTMLButtonElement>(node, ".requests-previous").onclick = () => {
    session.requestsOffset = Math.max(0, session.requestsOffset - requestsPageSize);
    reload();
  };
  pick<HTMLButtonElement>(node, ".requests-next").onclick = () => {
    session.requestsOffset += requestsPageSize;
    reload();
  };
}
