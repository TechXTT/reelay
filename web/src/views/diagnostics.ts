import { api, APIError, esc } from "../api.ts";
import { isMember } from "../session.ts";
import type { DiagnosticsResponse, DiagnosticSubject } from "../types.ts";
import { bindAll, date, jsonRequest, openDialog, pick, runControl, showError, showToast, state } from "../ui.ts";

export function diagnosticSubject(subject: DiagnosticSubject) {
  return `<section><h3>${esc(subject.title || `${subject.type} #${subject.id}`)}</h3>${state(subject.state)}${subject.error ? `<p class="preview-error">${esc(subject.error)}</p>` : ""}
    ${subject.grab_error ? `<p class="preview-error">Last recorded download or import error: ${esc(subject.grab_error)}</p>` : ""}
    <p>Search attempts: ${esc(subject.search_attempts)} · Last search: ${subject.last_search_at ? esc(date(subject.last_search_at)) : "No saved search time"}${subject.next_search_at ? ` · Next retry: ${esc(date(subject.next_search_at))}` : ""}</p>
    <ol>${(subject.history ?? []).map(transition => `<li>${esc(date(transition.at))} · ${esc(transition.from_state ? `${transition.from_state} → ` : "")}${esc(transition.to_state)}${transition.reason ? ` · ${esc(transition.reason)}` : ""}${transition.detail ? ` · ${esc(transition.detail)}` : ""}</li>`).join("")}</ol>
    ${isMember() ? "" : `<div class="diagnostic-candidates">${(subject.candidates ?? []).map(candidate => `<article><strong>${esc(candidate.release.raw_title)}</strong><p>${candidate.evaluation.accepted ? `Accepted · score ${candidate.evaluation.score}` : "Rejected"}: ${esc(candidate.evaluation.reason)}</p>${candidate.evaluation.accepted ? `<button class="command compact candidate-grab" data-subject="${subject.id}" data-type="${subject.type}" data-release="${candidate.release.id}">Select release</button>` : ""}</article>`).join("") || "No saved candidate evaluations."}</div>`}</section>`;
}

export interface DiagnosticsTarget {
  // The API resource whose saved searches are shown.
  path: string;
  // The request, movie or series that a release is selected for.
  grabPath: string;
  reload: () => Promise<void>;
}

// Shows search history and candidate evaluations, and lets an operator pick an
// accepted release.
export async function openDiagnostics({ path, grabPath, reload }: DiagnosticsTarget) {
  const dialog = openDialog(`<header class="preview-header"><h2 id="diagnostics-title">Search diagnostics</h2><button class="command diagnostics-close" autofocus>Close</button></header>
    <button class="command diagnostics-refresh">Refresh details</button><p class="diagnostics-status" role="status"></p><div class="diagnostics-content"></div>`, ".diagnostics-close");
  dialog.setAttribute("aria-labelledby", "diagnostics-title");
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
      const payload = await api<DiagnosticsResponse>(`${path}/diagnostics`, { signal: controller.signal });
      if (!dialog.open) return;
      status.textContent = `Up to ${payload.subject_limit} items${isMember() ? "" : ` and ${payload.candidate_limit} candidates per item`}.`;
      details.innerHTML = (payload.subjects ?? []).map(diagnosticSubject).join("") || "<p>Nothing is waiting for a release.</p>";
      bindAll<HTMLButtonElement>(details, ".candidate-grab", button => button.onclick = () => void runControl(button, async () => {
        if (selectingRelease) return;
        selectingRelease = true;
        refresh.disabled = true;
        try {
          await api(`${grabPath}/grab`, jsonRequest("POST", {
            subject_type: button.dataset.type, subject_id: Number(button.dataset.subject), release_id: Number(button.dataset.release)
          }));
          if (!dialog.open) return;
          dialog.close();
          showToast("Release selected");
          await reload();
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
