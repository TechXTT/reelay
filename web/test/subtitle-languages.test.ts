import assert from "node:assert/strict";
import test from "node:test";
import type { SubtitleLanguageState, SubtitleLanguageStateName } from "../src/types.ts";

// session.ts reads localStorage while it loads.
Object.assign(globalThis, { localStorage: { getItem: () => null, setItem: () => undefined } });
const { languageName, languageStates, requestableIDs } = await import("../src/subtitle-languages.ts");

function entry(language: string, state: SubtitleLanguageStateName, extra: Partial<SubtitleLanguageState> = {}): SubtitleLanguageState {
  return { language, state, requestable: state === "missing", retryable: false, ...extra };
}

test("a movie with Portuguese subtitles can request English but not Portuguese", () => {
  const rows = [{ media_source_id: "m1", languages: [entry("eng", "missing"), entry("por", "available")] }];
  assert.deepEqual(requestableIDs(rows, "eng"), ["m1"]);
  assert.deepEqual(requestableIDs(rows, "por"), []);
});

test("a language already requested is not offered again while another still is", () => {
  const rows = [{ media_source_id: "m1", languages: [entry("bul", "missing"), entry("eng", "requested"), entry("por", "available")] }];
  assert.deepEqual(requestableIDs(rows, "eng"), []);
  assert.deepEqual(requestableIDs(rows, "bul"), ["m1"]);
});

test("every language shows its own state and only the failed one offers Retry", () => {
  const html = languageStates({ languages: [entry("por", "available"), entry("bul", "missing"), entry("spa", "requested"),
    entry("ger", "downloading"), entry("eng", "failed", { retryable: true, job_id: 7, outcome: "no_match" })] });
  const items = html.split("<li>").slice(1);
  assert.deepEqual(items.map(item => [/<strong>(.*?)</.exec(item)![1], /state-subtitle-(\w+)/.exec(item)![1], item.includes('data-action="retry"')]), [
    ["Portuguese", "available", false], ["Bulgarian", "missing", false], ["Spanish", "requested", false],
    ["German", "downloading", false], ["English", "failed", true]]);
  assert.match(items[4], /data-id="7"/);
  assert.match(items[4], /No matching subtitles/);
});

test("an available language shows no leftover job note", () => {
  const html = languageStates({ languages: [entry("eng", "available", { job_id: 3, job_state: "waiting", outcome: "downloaded" })] });
  assert.doesNotMatch(html, /waiting/i);
});

test("names cover bibliographic codes and fall back to the code", () => {
  assert.deepEqual(["fre", "pob", "und", "qqq"].map(languageName), ["French", "Portuguese (Brazil)", "Unknown language", "qqq"]);
});
