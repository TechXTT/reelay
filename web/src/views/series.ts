import { api, esc } from "../api.ts";
import { hooks, session } from "../session.ts";
import type { Episode, ItemList, QualityProfile, QueueResponse, Series, SeriesDetailResponse, SeriesPatch } from "../types.ts";
import { bindAll, bindRequest, content, date, isEditing, option, pad, pick, profileOptions, runControl, showError, showToast, state, table } from "../ui.ts";
import { deleteCollection } from "./collection.ts";
import { openDiagnostics } from "./diagnostics.ts";

function seriesCard(item: Series) {
  return `<button class="media-card" data-series="${item.id}">
      <span class="media-monogram">${esc(item.title.charAt(0))}</span><div><strong>${esc(item.title)}</strong>
      <small>${esc(item.year || "Year unknown")} · ${esc(item.monitor_mode)}${item.is_anime ? " · Anime" : ""}</small></div>${state(item.status)}</button>`;
}

export async function seriesView() {
  const payload = await api<ItemList<Series>>("/api/v1/series");
  if (session.current !== "series" || (session.refreshing && isEditing())) return;
  const items = payload.items ?? [];
  const node = content(`<div class="page-head"><div><h1>Series</h1><p>${items.length} followed</p></div>
    <button class="command" data-view="add">+ <span>Add series</span></button></div>
    <div class="media-grid">${items.length ? items.map(seriesCard).join("") : `<div class="empty">No followed series</div>`}</div>
    <section id="series-detail"></section>`);
  pick<HTMLElement>(node, "[data-view=add]").onclick = () => hooks.navigate("add");
  bindAll<HTMLElement>(node, "[data-series]", element => element.onclick = () =>
    void seriesDetail(Number(element.dataset.series)).catch(showError));
}

export function episodeRow(episode: Episode, anime: boolean) {
  const absolute = anime && episode.season > 0 ? `<small class="episode-absolute">${episode.absolute_number ? `#${episode.absolute_number}` : "No absolute number"}</small>` : "";
  return [
    `S${pad(episode.season)}E${pad(episode.number)}${absolute}`, esc(episode.title || "Untitled"), date(episode.air_date),
    `${state(episode.state)}${episode.last_error ? `<small class="episode-error">${esc(episode.last_error)}</small>` : ""}`,
    `<button class="command compact episode-search" data-id="${episode.id}">Search</button> <button class="command compact episode-results" data-id="${episode.id}">Results</button>`
  ];
}

function seriesDetailMarkup(item: Series, episodes: Episode[], profiles: QualityProfile[]) {
  return `<div class="section-head"><div><h2>${esc(item.title)}</h2><p>${esc(item.monitor_mode)} monitoring${item.is_anime ? " · Anime" : ""}</p></div>
    <div class="row-actions"><button class="command" id="series-search">Search</button>
    <button class="command" id="series-diagnostics">Diagnostics</button>
    <button class="command danger" id="series-delete">Delete</button></div></div>
    <div class="manage-bar"><label>Profile<select id="series-profile">${profileOptions(profiles, item.quality_profile_id)}</select></label>
    <label>Monitoring<select id="series-monitor">
      ${option("future_only", "Future only", item.monitor_mode)}${option("all", "All episodes", item.monitor_mode)}
      ${option("latest_season", "Latest season", item.monitor_mode)}${option("none", "None", item.monitor_mode)}</select></label>
    <label>Status<select id="series-status">${option("following", "Following", item.status)}
      ${option("paused", "Paused", item.status)}${option("ended", "Ended", item.status)}</select></label>
    <label class="anime-choice"><input type="checkbox" id="series-anime" ${item.is_anime ? "checked" : ""}> Anime: also match releases by absolute episode number</label></div>
    ${item.is_anime && episodes.some(episode => episode.season > 0 && episode.number > 0 && !episode.absolute_number) ? `<p class="anime-note">Some episodes have no absolute number, because the episode list has a gap before them. They match by season and episode only.</p>` : ""}
    ${table(["Episode", "Title", "Air date", "State", ""], episodes.map(episode => episodeRow(episode, item.is_anime)))}`;
}

async function patchSeries(item: Series, body: SeriesPatch) {
  await api(`/api/v1/series/${item.id}`, { method: "PATCH", body: JSON.stringify(body) });
  if (body.profile_id !== undefined) item.quality_profile_id = body.profile_id;
  if (body.monitor_mode !== undefined) item.monitor_mode = body.monitor_mode;
  if (body.status !== undefined) item.status = body.status;
  if (body.is_anime !== undefined) item.is_anime = body.is_anime;
  showToast("Series updated");
}

export async function seriesDetail(id: number) {
  session.selectedSeries = id;
  const [payload, profilePage, queue] = await Promise.all([
    api<SeriesDetailResponse>(`/api/v1/series/${id}`), api<ItemList<QualityProfile>>("/api/v1/profiles"),
    api<QueueResponse>("/api/v1/queue")
  ]);
  if (session.current !== "series" || session.selectedSeries !== id || (session.refreshing && isEditing())) return;
  const item = payload.series;
  const episodes = payload.episodes ?? [];
  const episodeIDs = new Set(episodes.map(episode => episode.id));
  const hasActive = (queue.items ?? []).some(grab => grab.subject_type === "episode" && episodeIDs.has(grab.subject_id));
  const hasFiles = episodes.some(episode => Boolean(episode.imported_path));
  const detail = pick<HTMLElement>(document, "#series-detail");
  detail.innerHTML = seriesDetailMarkup(item, episodes, profilePage.items ?? []);
  bindRequest(pick<HTMLButtonElement>(detail, "#series-search"), `/api/v1/series/${id}/search`, { method: "POST" }, "Series search started");
  bindAll<HTMLButtonElement>(detail, ".episode-search", button =>
    bindRequest(button, `/api/v1/episodes/${button.dataset.id}/search`, { method: "POST" }, "Episode search started"));
  bindSeriesField(detail, item, "#series-profile", "quality_profile_id", value => ({ profile_id: Number(value) }));
  bindSeriesField(detail, item, "#series-monitor", "monitor_mode", value => ({ monitor_mode: value as Series["monitor_mode"] }));
  bindSeriesField(detail, item, "#series-status", "status", value => ({ status: value as Series["status"] }));
  const anime = pick<HTMLInputElement>(detail, "#series-anime");
  anime.onchange = () => void runControl(anime, async () => {
    await patchSeries(item, { is_anime: anime.checked });
    // The list above shows the flag too.
    await seriesView();
    await seriesDetail(id);
  }, () => { anime.checked = item.is_anime; });
  const grabPath = `/api/v1/series/${id}`;
  const reload = () => seriesDetail(id);
  pick<HTMLButtonElement>(detail, "#series-diagnostics").onclick = () =>
    void openDiagnostics({ path: grabPath, grabPath, reload }).catch(showError);
  bindAll<HTMLButtonElement>(detail, ".episode-results", button => button.onclick = () =>
    void openDiagnostics({ path: `/api/v1/episodes/${button.dataset.id}`, grabPath, reload }).catch(showError));
  pick<HTMLButtonElement>(detail, "#series-delete").onclick = () =>
    void deleteCollection("series", id, item.title, hasActive, hasFiles);
}

function bindSeriesField(detail: HTMLElement, item: Series, selector: string,
  stored: "quality_profile_id" | "monitor_mode" | "status", toPatch: (value: string) => SeriesPatch) {
  const select = pick<HTMLSelectElement>(detail, selector);
  select.onchange = () => void runControl(select, () => patchSeries(item, toPatch(select.value)),
    () => { select.value = String(item[stored]); });
}
