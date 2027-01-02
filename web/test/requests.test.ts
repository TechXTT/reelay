import assert from "node:assert/strict";
import test from "node:test";
import type { MediaRequest, RequestListResponse } from "../src/types.ts";

// The views read storage and the page while they load or render.
Object.assign(globalThis, { localStorage: { getItem: () => null, setItem: () => undefined } });
const { recordPath, requestList, requestRecords } = await import("../src/views/requests.ts");
const { diagnosticSubject } = await import("../src/views/diagnostics.ts");
const { episodeRow } = await import("../src/views/series.ts");

function record(extra: Partial<MediaRequest>): MediaRequest {
  return { id: 0, user_id: "", subject_id: 4, title: "Night Harbor", year: 2026, media_type: "series", requested_at: "2026-10-03T12:00:00Z", monitor_mode: "",
    state: "wanted", progress: 0, last_error: "", can_retry_import: false, needs_action: false, next_search_at: null, available: false, imported_episodes: 0,
    total_episodes: 13, cancelled_at: null, seasons: [], jellyfin_url: "", ...extra };
}

test("no requests, a null list and a missing list all show the empty state", () => {
  for (const page of [{ items: [], has_more: false }, { items: null, has_more: false }, { has_more: false }] as RequestListResponse[]) {
    assert.match(requestList(requestRecords(page), "No requests on this page."), /class="empty">No requests on this page\./);
  }
});

test("a title added in Reelay names no requester and uses its own endpoints", () => {
  const html = requestList(requestRecords({ items: [record({ sources: ["reelay"], added_at: "2026-10-03T12:00:00Z", quality_profile: "TV 1080p" })], has_more: false }), "");
  assert.match(html, /Added in Reelay/);
  assert.match(html, /TV 1080p/);
  assert.doesNotMatch(html, /Requested by|Withdraw request|Requested in Jellyfin/);
  assert.match(html, /data-path="\/api\/v1\/series\/4" data-action="retry"/);
  assert.equal(recordPath(record({ media_type: "movie", subject_id: 9 })), "/api/v1/movies/9");
});

test("a title from both sources is one row with both labels and its requesters", () => {
  const html = requestList([record({ sources: ["reelay", "jellyfin"], requesters: [{ request_id: 1, user_id: "a", display_name: "Alice <b>", requested_at: "" },
    { request_id: 2, user_id: "b", display_name: "", requested_at: "", cancelled_at: "2026-10-04T12:00:00Z" }] })], "");
  assert.equal(html.split("<article").length - 1, 1);
  assert.match(html, /Added in Reelay.*Requested in Jellyfin/s);
  assert.match(html, /Requested by Alice &lt;b&gt;, Unknown user \(withdrawn\)/);
});

test("one user's request keeps its actions and shows no operator fields by itself", () => {
  const html = requestList([record({ id: 7, user_id: "alice", state: "failed" })], "");
  assert.match(html, /data-path="\/api\/v1\/requests\/7" data-action="cancel"/);
  assert.match(html, /data-path="\/api\/v1\/requests\/7" data-action="retry"/);
  assert.doesNotMatch(html, /request-source/);
});

test("diagnostics render with null collections", () => {
  const html = diagnosticSubject({ type: "episode", id: 1, title: "S01E01", state: "wanted", error: "", search_attempts: 0, history: null, candidates: null });
  assert.match(html, /No saved candidate evaluations/);
});

test("anime episodes show their absolute number and why the last search failed", () => {
  const episode = { id: 1, season: 1, number: 7, absolute_number: 7, state: "wanted", last_error: "3 candidates, 3 rejected: 3 wrong item" };
  assert.match(episodeRow(episode, true).join(""), /S01E07.*#7.*3 rejected: 3 wrong item.*episode-results/s);
  assert.doesNotMatch(episodeRow(episode, false).join(""), /#7/);
  assert.match(episodeRow({ ...episode, absolute_number: undefined }, true).join(""), /No absolute number/);
});
