import { languageName } from "../subtitle-languages.ts";
import { api, APIError, esc } from "../api.ts";
import { discoverUserKey, hooks, isMember, requestsPageSize, session } from "../session.ts";
import type { DiagnosticsResponse, DiagnosticSubject, ItemList, JellyfinUser, MediaRequest, RequestListResponse, RequestMonitorMode } from "../types.ts";
import { bindAll, bindRequest, content, date, jsonRequest, openDialog, percent, pick, runControl, showError, showToast, state, userKey, userOptions } from "../ui.ts";
import { trialLabel } from "./discover.ts";

const retryableStates = ["wanted", "failed", "import_failed", "attention_needed", "searching", "cancelled"];
let viewGeneration = 0;

function monitorLabel(mode: RequestMonitorMode) {
  if (mode === "latest_season") return "Latest season";
  if (mode === "all") return "All episodes";
  return "Future episodes";
}

function requestsHead(user: JellyfinUser, users: JellyfinUser[], key: string, hasMore: boolean) {
  return `<div class="page-head requests-head"><div><h1>Recent requests</h1><p>Most recent requests for ${esc(user.display_name)} · follow each title until it is available in Jellyfin</p></div>
    <div class="row-actions">${isMember() ? "" : `<label class="request-user">Jellyfin user<select id="requests-user">${userOptions(users, key)}</select></label>`}
    <button class="command" id="refresh-requests" aria-label="Refresh requests">↻ <span>Refresh</span></button></div></div>
    <div class="row-actions request-filters"><button class="command requests-attention" aria-pressed="${session.attentionOnly}">${session.attentionOnly ? "Show all requests" : "Attention needed"}</button><button class="command requests-previous" ${session.requestsOffset===0 ? "disabled" : ""}>Newer</button><button class="command requests-next" ${!hasMore ? "disabled" : ""}>Older</button></div>`;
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
      ${record.can_retry_import ? `<button class="command compact request-action" data-id="${record.id}" data-action="retry_import">Retry import</button>` : ""}
      ${retryable ? `<button class="command compact request-action" data-id="${record.id}" data-action="retry">${record.can_retry_import ? "Search again" : "Retry"}</button>` : ""}
      ${!record.cancelled_at ? `<button class="command compact request-action" data-id="${record.id}" data-action="cancel">Withdraw request</button>` : ""}<button class="command compact request-details" data-id="${record.id}">Diagnostics</button></div>`;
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

function requestRow(record: MediaRequest) {
  const subtitleLabels = { present: `Subtitles: ${(record.subtitle_languages ?? []).map(languageName).join(", ") || "available"}`, missing: "No subtitles", unknown: "Subtitles not checked" };
  return `<article class="request-row">
      <div class="request-title"><strong>${esc(record.title)}</strong><small>${esc(record.media_type)}${record.year ? ` · ${esc(record.year)}` : ""}</small></div>
      <div class="request-status"><span>Status</span>${state(record.state)}${availabilityBadge(record)}${record.subtitle_coverage ? `<small>${esc(subtitleLabels[record.subtitle_coverage])}</small>` : ""}</div>
      ${requestProgress(record)}
      <div class="request-detail"><span>Requested</span><strong>${date(record.requested_at)}</strong></div>
      ${record.media_type === "series" && record.monitor_mode ? `<div class="request-detail"><span>Requested scope</span><strong>${esc(monitorLabel(record.monitor_mode))}</strong></div>` : ""}
      ${record.last_error ? `<p class="request-error">${esc(record.last_error)}</p>` : ""}
      ${requestWait(record)}
      ${record.next_search_at && !record.next_check_at ? `<small class="request-next">Next search ${esc(date(record.next_search_at))}</small>` : ""}
      ${record.seasons?.length ? `<small class="request-next">Requested seasons: ${esc(record.seasons.join(", "))}</small>` : ""}
      ${requestTrialLine(record)}
      ${requestControls(record)}
    </article>`;
}

export async function requestsView() {
  const generation = ++viewGeneration;
  const selectedUser = session.discoverUser;
  const offset = session.requestsOffset;
  const attention = session.attentionOnly;
  const users = (await api<ItemList<JellyfinUser>>("/api/v1/integrations/jellyfin/users")).items ?? [];
  if (session.current !== "requests" || generation !== viewGeneration) return;
  if (!users.length) {
    content(`<div class="page-head"><div><h1>Requests</h1><p>Track recommendations through library availability</p></div></div>
      <div class="empty">Install and configure the Reelay Jellyfin plugin to view requests by user.</div>`);
    return;
  }
  const user = users.find(value => userKey(value) === selectedUser) ?? users[0];
  const key = userKey(user);
  session.discoverUser = key;
  localStorage.setItem(discoverUserKey, key);
  const query = `server_id=${encodeURIComponent(user.server_id)}&user_id=${encodeURIComponent(user.user_id)}&offset=${offset}&attention=${attention}`;
  const requestPage = await api<RequestListResponse>(`/api/v1/requests?${query}`);
  const records = requestPage.items;
  if (session.current !== "requests" || generation !== viewGeneration) return;
  const node = content(`${requestsHead(user, users, key, requestPage.has_more)}
    <div class="request-list">${records.length ? records.map(requestRow).join("") : `<div class="empty">${attention ? "No requests need attention on this page." : `No requests for ${esc(user.display_name)} on this page.`}</div>`}</div>`);
  bindRequestsView(node);
}

function bindRequestsView(node: HTMLElement) {
  const reload = () => void requestsView().catch(showError);
  const userSelect = node.querySelector<HTMLSelectElement>("#requests-user");
  if (userSelect) userSelect.onchange = event => {
    session.requestsOffset = 0;
    session.discoverUser = (event.currentTarget as HTMLSelectElement).value;
    pick<HTMLElement>(node, ".request-list").innerHTML = `<div class="loading">Loading requests…</div>`;
    reload();
  };
  const refresh = pick<HTMLButtonElement>(node, "#refresh-requests");
  refresh.onclick = () => void runControl(refresh, requestsView);
  bindAll<HTMLButtonElement>(node, ".trial-review", button => button.onclick = () => void hooks.navigate("discover"));
  bindAll<HTMLButtonElement>(node, ".request-action", button => {
    const action = button.dataset.action;
    bindRequest(button, `/api/v1/requests/${button.dataset.id}/actions`, jsonRequest("POST", { action }),
      action === "cancel" ? "Request withdrawn; shared downloads continue" : action === "retry_import" ? "Import retry scheduled" : "Retry scheduled", requestsView);
  });
  bindAll<HTMLButtonElement>(node, ".request-details", button => button.onclick = () =>
    void requestDiagnostics(Number(button.dataset.id)).catch(showError));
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

function diagnosticSubject(subject: DiagnosticSubject) {
  return `<section><h3>${esc(subject.title || `${subject.type} #${subject.id}`)}</h3>${state(subject.state)}${subject.error ? `<p class="preview-error">${esc(subject.error)}</p>` : ""}
    ${subject.grab_error ? `<p class="preview-error">Last recorded download or import error: ${esc(subject.grab_error)}</p>` : ""}
    <p>Search attempts: ${esc(subject.search_attempts)} · Last search: ${subject.last_search_at ? esc(date(subject.last_search_at)) : "No saved search time"}${subject.next_search_at ? ` · Next retry: ${esc(date(subject.next_search_at))}` : ""}</p>
    <ol>${(subject.history ?? []).map(transition => `<li>${esc(date(transition.at))} · ${esc(transition.from_state ? `${transition.from_state} → ` : "")}${esc(transition.to_state)}${transition.reason ? ` · ${esc(transition.reason)}` : ""}${transition.detail ? ` · ${esc(transition.detail)}` : ""}</li>`).join("")}</ol>
    ${isMember() ? "" : `<div class="diagnostic-candidates">${subject.candidates.map(candidate => `<article><strong>${esc(candidate.release.raw_title)}</strong><p>${candidate.evaluation.accepted ? `Accepted · score ${candidate.evaluation.score}` : "Rejected"}: ${esc(candidate.evaluation.reason)}</p>${candidate.evaluation.accepted ? `<button class="command compact candidate-grab" data-subject="${subject.id}" data-type="${subject.type}" data-release="${candidate.release.id}">Select release</button>` : ""}</article>`).join("") || "No saved candidate evaluations."}</div>`}</section>`;
}

async function requestDiagnostics(id: number) {
  const dialog = openDialog(`<header class="preview-header"><h2 id="request-diagnostics-title">Request diagnostics</h2><button class="command diagnostics-close" autofocus>Close</button></header>
    <button class="command diagnostics-refresh">Refresh details</button><p class="diagnostics-status" role="status"></p><div class="diagnostics-content"></div>`, ".diagnostics-close");
  dialog.setAttribute("aria-labelledby", "request-diagnostics-title");
  const controller = new AbortController();
  dialog.addEventListener("close", () => controller.abort(), { once: true });
  const refresh = pick<HTMLButtonElement>(dialog, ".diagnostics-refresh");
  const status = pick<HTMLParagraphElement>(dialog, ".diagnostics-status");
  const details = pick<HTMLDivElement>(dialog, ".diagnostics-content");
  let selectingRelease = false;
  const load = async () => {
    refresh.disabled = true;
    status.classList.remove("preview-error");
    status.textContent = "Loading saved diagnostics…";
    details.replaceChildren();
    try {
      const payload = await api<DiagnosticsResponse>(`/api/v1/requests/${id}/diagnostics`, { signal: controller.signal });
      if (!dialog.open) return;
      status.textContent = `Up to ${payload.subject_limit} items${isMember() ? "" : ` and ${payload.candidate_limit} candidates per item`}.`;
      details.innerHTML = payload.subjects.map(diagnosticSubject).join("") || "<p>No active episode diagnostics are available.</p>";
      bindAll<HTMLButtonElement>(details, ".candidate-grab", button => button.onclick = () => void runControl(button, async () => {
        if (selectingRelease) return;
        selectingRelease = true;
        refresh.disabled = true;
        try {
          await api(`/api/v1/requests/${id}/grab`, jsonRequest("POST", {
            subject_type: button.dataset.type, subject_id: Number(button.dataset.subject), release_id: Number(button.dataset.release)
          }));
          if (!dialog.open) return;
          dialog.close();
          showToast("Release selected");
          await requestsView();
        } finally {
          selectingRelease = false;
          refresh.disabled = false;
        }
      }));
    } catch (error) {
      if (!dialog.open) return;
      if (error instanceof APIError && error.status === 401) {
        dialog.close();
        showError(error);
        return;
      }
      status.classList.add("preview-error");
      status.textContent = error instanceof Error ? error.message : String(error);
    } finally {
      refresh.disabled = false;
    }
  };
  refresh.onclick = () => void load();
  dialog.showModal();
  await load();
}
