package reconcile

import (
	"slices"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/radarr"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
)

func episode(season, number int, title string) jellyfin.Item {
	return jellyfin.Item{Name: title, SeasonNumber: &season, EpisodeNumber: &number}
}

func series(id int, tvdb int, title, path string) sonarr.Series {
	return sonarr.Series{ID: id, TVDBID: tvdb, Title: title, Path: path, Statistics: sonarr.Statistics{EpisodeFileCount: 4}}
}

func inputs(s []sonarr.Series, items []jellyfin.Item) Inputs {
	return Inputs{Series: s, JellyfinItems: items, SonarrOK: true, RadarrOK: true, JellyfinOK: true,
		SonarrEpisodes: map[int][]sonarr.Episode{}, JellyfinEpisodes: map[string][]jellyfin.Item{}}
}

func titles(report Report) []string {
	var titles []string
	for _, f := range report.Findings {
		titles = append(titles, f.Title)
	}
	return titles
}

func TestShiftedSeasonIsOneFinding(t *testing.T) {
	names := []string{"Help Wanted", "Reef Blower", "Tea at the Treedome", "Bubblestand", "Ripped Pants"}
	in := inputs([]sonarr.Series{series(1, 10, "Sponge Show", "/tv/Sponge Show")},
		[]jellyfin.Item{{ID: "j1", Type: "Series", Name: "Sponge Show", Path: "/tv/Sponge Show", ProviderIDs: map[string]string{"Tvdb": "10"}}})
	for i, name := range names {
		in.SonarrEpisodes[1] = append(in.SonarrEpisodes[1], sonarr.Episode{SeasonNumber: 1, EpisodeNumber: i + 1, Title: name, HasFile: true})
	}
	// Jellyfin labels each file with the next episode's metadata.
	for i := range names {
		title := "Extra Story"
		if i+1 < len(names) {
			title = names[i+1]
		}
		in.JellyfinEpisodes["j1"] = append(in.JellyfinEpisodes["j1"], episode(1, i+1, title))
	}
	report := Compare(in)
	if len(report.Findings) != 1 || !strings.Contains(report.Findings[0].Title, "shifted by +1") {
		t.Fatalf("findings = %v", titles(report))
	}
}

func TestCountsTitlesAndMultiEpisodeFiles(t *testing.T) {
	in := inputs([]sonarr.Series{series(1, 10, "Fake", "/tv/Fake")},
		[]jellyfin.Item{{ID: "j1", Type: "Series", Path: "/tv/Fake", ProviderIDs: map[string]string{"tvdb": "10"}}})
	for season, count := range map[int]int{1: 2, 2: 3} {
		for n := 1; n <= count; n++ {
			in.SonarrEpisodes[1] = append(in.SonarrEpisodes[1], sonarr.Episode{SeasonNumber: season, EpisodeNumber: n, Title: "Original", HasFile: true})
		}
	}
	both := episode(1, 1, "Original / Original")
	two := 2
	both.EpisodeNumberEnd = &two
	in.JellyfinEpisodes["j1"] = []jellyfin.Item{both, episode(2, 1, "Different"), episode(2, 2, "Episode 2")}
	report := Compare(in)
	want := []string{"Episode count mismatch: Fake season 2", "Episode titles differ: Fake season 2"}
	if !slices.Equal(titles(report), want) {
		t.Fatalf("findings = %v", titles(report))
	}
}

func TestMissingOrphanPathAndIntegrity(t *testing.T) {
	in := inputs([]sonarr.Series{series(1, 10, "Present", "/tv/Present"), series(2, 20, "Absent", "/tv/Absent")}, []jellyfin.Item{
		{ID: "a", Type: "Series", Name: "Present", Path: "/media/tv/Present", ProviderIDs: map[string]string{"Tvdb": "10"}},
		{ID: "b", Type: "Series", Name: "Stray", ProviderIDs: map[string]string{"Tvdb": "99"}},
		{ID: "c", Type: "Series", Name: "Unknown"},
		{ID: "d", Type: "Movie", Name: "Film", Path: "/movies/Wrong Folder/film.mkv", ProviderIDs: map[string]string{"Tmdb": "5"}},
	})
	in.Movies = []radarr.Movie{{TMDBID: 5, Title: "Film", Path: "/movies/Film (2001)", HasFile: true}}
	report := Compare(in)
	got := titles(report)
	for _, want := range []string{"Series missing from Jellyfin: Absent", "Jellyfin series not in sonarr: Stray",
		"1 Jellyfin series entries have no TVDB ID", "Folder mismatch: Film", "1 sonarr items use a different library root"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	if len(got) != 5 || report.Integrity == nil || report.Integrity.Matched != 2 || report.Integrity.Total != 5 {
		t.Fatalf("findings = %v, integrity = %+v", got, report.Integrity)
	}

	in.JellyfinOK = false
	if report := Compare(in); len(report.Findings) != 0 || report.Integrity != nil {
		t.Fatalf("an unread Jellyfin library must not prove absence: %v", titles(report))
	}
}
