using Jellyfin.Plugin.Reelay.Services;
using MediaBrowser.Model.Entities;
using Xunit;

namespace Jellyfin.Plugin.Reelay.Tests;

public sealed class SubtitleTracksTests
{
    // Stands in for Jellyfin's culture list, which returns the bibliographic code.
    private static string? Find(string value) => value switch
    {
        "en" or "eng" or "english" => "eng",
        "pt" or "por" or "portuguese" => "por",
        "pt-br" or "pob" => "pob",
        "fr" or "fre" or "fra" => "fre",
        _ => null
    };

    private static MediaStream Track(string? language, bool external = false, MediaStreamType type = MediaStreamType.Subtitle)
        => new() { Type = type, Language = language, IsExternal = external };

    [Theory]
    [InlineData(false)]
    [InlineData(true)]
    public void PortugueseTrackDoesNotStopAnEnglishDownload(bool external)
    {
        var streams = new[] { Track("eng", type: MediaStreamType.Audio), Track("por", external) };
        Assert.Null(SubtitleTracks.Refusal("present", streams, "eng", Find));
        Assert.Null(SubtitleTracks.Refusal("present", streams, "fre", Find));
        Assert.Equal("covered", SubtitleTracks.Refusal("present", streams, "por", Find)?.Outcome);
        Assert.Equal("covered", SubtitleTracks.Refusal("present", streams, "pt", Find)?.Outcome);
    }

    [Fact]
    public void EmbeddedAndExternalTracksAreBothReportedOncePerLanguage()
    {
        var streams = new[] { Track("pt"), Track("por", external: true), Track("en", external: true), Track(null), Track("fra") };
        Assert.Equal(new[] { "por", "eng", "und", "fre" }, SubtitleTracks.Languages(streams, Find));
    }

    [Fact]
    public void UnknownLanguageTrackCoversNoLanguage()
    {
        var streams = new[] { Track(null), Track("und") };
        Assert.Null(SubtitleTracks.Refusal("present", streams, "eng", Find));
        Assert.False(SubtitleTracks.HasLanguage(streams, "und", Find));
    }

    [Fact]
    public void UnprobedFileWaitsWhateverItsTracks()
        => Assert.Equal("stale", SubtitleTracks.Refusal("unknown", Array.Empty<MediaStream>(), "eng", Find)?.Outcome);

    [Theory]
    [InlineData("eng", "en", true)]
    [InlineData("EN-us", "eng", true)]
    [InlineData("en_GB", "eng", true)]
    [InlineData("fra", "fre", true)]
    [InlineData("pt-BR", "por", false)]
    [InlineData("pt-BR", "pob", true)]
    [InlineData("pt-PT", "por", true)]
    [InlineData("tlh", "tlh", true)]
    [InlineData("tlh", "eng", false)]
    public void LanguageSpellingsCompareByMeaning(string value, string language, bool same)
        => Assert.Equal(same, SubtitleTracks.SameLanguage(value, language, Find));
}
