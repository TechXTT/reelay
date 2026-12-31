import { esc } from "./api.ts";
import type { SubtitleCoverageRow, SubtitleLanguageState } from "./types.ts";

// Plain-language explanations of the outcome codes the plugin and store record.
export const outcomeText: Record<string, string> = {
  downloaded: "Downloaded; waiting for Jellyfin to list the track",
  confirmed: "Jellyfin lists the new track",
  covered: "Subtitles in this language were already present",
  subtitles_present: "Subtitles in this language were already present",
  file_replaced: "The file was replaced; it is inspected again",
  source_removed: "The file is no longer in Jellyfin",
  stale: "The file changed or is not probed yet",
  no_match: "No matching subtitles returned by the provider",
  weak_match: "Only weak matches; choose one or cancel",
  no_provider: "No enabled subtitle provider for this item",
  rate_limited: "Provider limit reached; downloads are paused",
  failed: "Download failed",
  not_visible: "Waiting for Jellyfin to list the track",
  track_not_listed: "Jellyfin never listed the downloaded track",
  lease_expired: "Interrupted; checking whether the download finished before trying again",
  unsupported_plugin: "The Jellyfin plugin no longer reports subtitle coverage",
  plugin_outdated: "Update the Reelay plugin in Jellyfin: this version skips titles that have subtitles in another language",
  cancelled: "Cancelled"
};

const names = new Intl.DisplayNames(["en"], { type: "language", fallback: "none" });

// Codes arrive normalized from Reelay; an unrecognized one is shown as it is.
export function languageName(code: string) {
  if (!code) return "subtitles";
  if (code === "und") return "Unknown language";
  if (code === "pob") return "Portuguese (Brazil)";
  try {
    return names.of(code) ?? code;
  } catch {
    return code;
  }
}

export function languageState(row: Pick<SubtitleCoverageRow, "languages">, language: string) {
  return row.languages.find(entry => entry.language === language);
}

// The sources a request for this language would queue. Subtitles in other
// languages do not matter.
export function requestableIDs(rows: Pick<SubtitleCoverageRow, "languages" | "media_source_id">[], language: string) {
  return rows.filter(row => languageState(row, language)?.requestable).map(row => row.media_source_id);
}

function stateNote(entry: SubtitleLanguageState) {
  if (entry.state === "requested" && entry.job_state === "needs_review") return "Choose a match in Downloads";
  if (entry.state === "failed" || (entry.state === "downloading" && entry.job_state === "waiting")) return outcomeText[entry.outcome ?? ""] ?? entry.outcome ?? "";
  return "";
}

// One line per language, each with its own state and, after a failure, Retry.
export function languageStates(row: Pick<SubtitleCoverageRow, "languages">) {
  if (!row.languages.length) return "<strong>None</strong>";
  return `<ul>${row.languages.map(entry => {
    const note = stateNote(entry);
    return `<li><strong>${esc(languageName(entry.language))}</strong><span class="state state-subtitle-${esc(entry.state)}">${entry.state === "unknown" ? "not probed" : esc(entry.state)}</span>
      ${entry.retryable ? `<button class="command compact subtitle-action" data-id="${entry.job_id}" data-action="retry" aria-label="Retry ${esc(languageName(entry.language))}">Retry</button>` : ""}
      ${note ? `<small>${esc(note)}</small>` : ""}</li>`;
  }).join("")}</ul>`;
}
