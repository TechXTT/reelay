using MediaBrowser.Model.Entities;

namespace Jellyfin.Plugin.Reelay.Services;

// Decides, one language at a time, what a media source's streams already cover.
// Jellyfin lists embedded tracks and external files as the same kind of stream,
// so both count, including forced-only tracks. A track in one language, or
// without a language, says nothing about any other language.
internal static class SubtitleTracks
{
    public const string Undetermined = "und";

    // find is ILocalizationManager.FindLanguageInfo, reduced to the three-letter
    // code. It knows two-letter codes, bibliographic variants such as fre and
    // fra, and English names, and returns null for anything else.
    public static string Normalize(string? value, Func<string, string?> find)
    {
        var code = value?.Trim().Replace('_', '-').ToLowerInvariant();
        if (string.IsNullOrEmpty(code)) return Undetermined;
        var known = find(code);
        // Try the full tag first: pt-br is a language of its own in Jellyfin.
        var region = code.IndexOf('-', StringComparison.Ordinal);
        if (string.IsNullOrEmpty(known) && region > 0) known = find(code[..region]) ?? code[..region];
        return string.IsNullOrEmpty(known) ? code : known.ToLowerInvariant();
    }

    public static bool SameLanguage(string? value, string language, Func<string, string?> find)
    {
        var actual = Normalize(value, find);
        return actual != Undetermined && actual == Normalize(language, find);
    }

    public static IReadOnlyList<string> Languages(IEnumerable<MediaStream>? streams, Func<string, string?> find)
        => Subtitles(streams).Select(stream => Normalize(stream.Language, find)).Distinct(StringComparer.Ordinal).ToList();

    public static bool HasLanguage(IEnumerable<MediaStream>? streams, string language, Func<string, string?> find)
        => Subtitles(streams).Any(stream => SameLanguage(stream.Language, language, find));

    // Returns why a queued download must not run, or null when the language is
    // missing from a probed file. Tracks in other languages never stop it.
    public static (string Outcome, string Detail)? Refusal(string status, IEnumerable<MediaStream>? streams, string language, Func<string, string?> find)
    {
        if (status is not ("present" or "missing")) return ("stale", "Jellyfin has not probed the current file yet");
        return HasLanguage(streams, language, find) ? ("covered", "Subtitles in this language are already present") : null;
    }

    private static IEnumerable<MediaStream> Subtitles(IEnumerable<MediaStream>? streams)
        => (streams ?? Array.Empty<MediaStream>()).Where(static stream => stream.Type == MediaStreamType.Subtitle);
}
