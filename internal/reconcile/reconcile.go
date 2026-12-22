// Package reconcile compares Sonarr and Radarr libraries with Jellyfin using external IDs.
package reconcile

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/radarr"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/finding"
)

// Inputs holds fetched library data. A false OK flag means that source was not read completely.
type Inputs struct {
	Series         []sonarr.Series
	Movies         []radarr.Movie
	JellyfinItems  []jellyfin.Item
	SonarrOK       bool
	RadarrOK       bool
	JellyfinOK     bool
	SonarrEpisodes map[int][]sonarr.Episode
	// JellyfinEpisodes is keyed by Jellyfin series ID and contains only non-missing episodes.
	JellyfinEpisodes map[string][]jellyfin.Item
}

type Integrity struct {
	Matched int     `json:"matched"`
	Total   int     `json:"total"`
	Percent float64 `json:"percent"`
}

type Report struct {
	// Integrity is nil when the libraries could not be fully read.
	Integrity *Integrity        `json:"integrity"`
	Findings  []finding.Finding `json:"findings"`
}

type comparison struct {
	findings []finding.Finding
	matched  int
	total    int
	// roots counts items whose folder matches but whose parent directory differs.
	roots map[[3]string]int
}

func (c *comparison) add(source, id, title, detail string) {
	key := "reconcile:" + source + "|" + id
	sum := sha256.Sum256([]byte(key))
	c.findings = append(c.findings, finding.Finding{
		ID: hex.EncodeToString(sum[:6]), Source: source, Severity: finding.Warning,
		Title: title, Detail: detail, Scope: "reconcile:" + source, DedupeKey: key,
	})
}

// Compare performs every check that the available data supports.
func Compare(in Inputs) Report {
	c := &comparison{roots: map[[3]string]int{}}
	if in.JellyfinOK {
		if in.SonarrOK {
			c.series(in)
		}
		if in.RadarrOK {
			c.movies(in)
		}
	}
	c.rootFindings()
	report := Report{Findings: c.findings}
	if in.JellyfinOK && in.SonarrOK && in.RadarrOK {
		integrity := Integrity{Matched: c.matched, Total: c.total, Percent: 100}
		if c.total > 0 {
			integrity.Percent = float64(c.matched) / float64(c.total) * 100
		}
		report.Integrity = &integrity
	}
	return report
}

// ProviderID returns a numeric Jellyfin provider ID, or zero. Provider names are case-insensitive.
func ProviderID(item jellyfin.Item, provider string) int {
	for key, value := range item.ProviderIDs {
		if strings.EqualFold(key, provider) {
			id, err := strconv.Atoi(value)
			if err == nil && id > 0 {
				return id
			}
		}
	}
	return 0
}

func jellyfinByID(items []jellyfin.Item, itemType, provider string) (map[int][]jellyfin.Item, []jellyfin.Item) {
	byID := map[int][]jellyfin.Item{}
	var unidentified []jellyfin.Item
	for _, item := range items {
		if !strings.EqualFold(item.Type, itemType) {
			continue
		}
		if id := ProviderID(item, provider); id > 0 {
			byID[id] = append(byID[id], item)
		} else {
			unidentified = append(unidentified, item)
		}
	}
	return byID, unidentified
}

func (c *comparison) orphans(source, label, provider string, byID map[int][]jellyfin.Item, known map[int]bool, unidentified []jellyfin.Item) {
	ids := make([]int, 0, len(byID))
	for id := range byID {
		if !known[id] {
			ids = append(ids, id)
		}
	}
	sort.Ints(ids)
	for _, id := range ids {
		c.total++
		c.add(source, "orphan|"+strconv.Itoa(id), "Jellyfin "+label+" not in "+source+": "+byID[id][0].Name,
			fmt.Sprintf("%s ID %d has no %s entry; it may be misidentified or added manually.", strings.ToUpper(provider), id, source))
	}
	if len(unidentified) == 0 {
		return
	}
	c.total += len(unidentified)
	names := make([]string, 0, 10)
	for _, item := range unidentified[:min(len(unidentified), 10)] {
		names = append(names, item.Name)
	}
	detail := strings.Join(names, ", ")
	if len(unidentified) > len(names) {
		detail += fmt.Sprintf(" and %d more", len(unidentified)-len(names))
	}
	c.add(source, "unidentified", fmt.Sprintf("%d Jellyfin %s entries have no %s ID", len(unidentified), label, strings.ToUpper(provider)), detail)
}

func (c *comparison) series(in Inputs) {
	byID, unidentified := jellyfinByID(in.JellyfinItems, "Series", "tvdb")
	known := map[int]bool{}
	for _, series := range in.Series {
		if series.TVDBID <= 0 {
			continue
		}
		known[series.TVDBID] = true
		matches := byID[series.TVDBID]
		if series.Statistics.EpisodeFileCount > 0 {
			c.total++
			if len(matches) == 0 {
				c.add("sonarr", "missing|"+strconv.Itoa(series.TVDBID), "Series missing from Jellyfin: "+series.Title,
					fmt.Sprintf("Sonarr has %d episode files (TVDB %d), but Jellyfin has no matching series.", series.Statistics.EpisodeFileCount, series.TVDBID))
				continue
			}
			c.matched++
		}
		if len(matches) == 0 {
			continue
		}
		c.paths("sonarr", strconv.Itoa(series.TVDBID), series.Title, series.Path, matches, false)
		episodes, ok := in.SonarrEpisodes[series.ID]
		if !ok {
			continue
		}
		var jelly []jellyfin.Item
		complete := true
		for _, match := range matches {
			items, ok := in.JellyfinEpisodes[match.ID]
			if !ok {
				complete = false
				break
			}
			jelly = append(jelly, items...)
		}
		if complete {
			c.episodes(series, episodes, jelly)
		}
	}
	c.orphans("sonarr", "series", "tvdb", byID, known, unidentified)
}

func (c *comparison) movies(in Inputs) {
	byID, unidentified := jellyfinByID(in.JellyfinItems, "Movie", "tmdb")
	known := map[int]bool{}
	for _, movie := range in.Movies {
		if movie.TMDBID <= 0 {
			continue
		}
		known[movie.TMDBID] = true
		matches := byID[movie.TMDBID]
		if movie.HasFile {
			c.total++
			if len(matches) == 0 {
				c.add("radarr", "missing|"+strconv.Itoa(movie.TMDBID), "Movie missing from Jellyfin: "+movie.Title,
					fmt.Sprintf("Radarr has a file (TMDB %d), but Jellyfin has no matching movie.", movie.TMDBID))
				continue
			}
			c.matched++
		}
		if len(matches) > 0 {
			c.paths("radarr", strconv.Itoa(movie.TMDBID), movie.Title, movie.Path, matches, true)
		}
	}
	c.orphans("radarr", "movie", "tmdb", byID, known, unidentified)
}

var videoExtensions = []string{".mkv", ".mp4", ".avi", ".m4v", ".ts", ".strm", ".iso", ".mov", ".wmv", ".m2ts", ".webm"}

func cleanPath(value string) string {
	value = strings.TrimRight(strings.ReplaceAll(value, `\`, "/"), "/")
	if value == "" {
		return ""
	}
	return path.Clean(value)
}

// paths compares the arr folder with Jellyfin; a movie's Jellyfin path is usually its file.
func (c *comparison) paths(source, id, title, arrPath string, matches []jellyfin.Item, movie bool) {
	want := cleanPath(arrPath)
	if want == "" {
		return
	}
	var first string
	for _, item := range matches {
		got := cleanPath(item.Path)
		if got == "" {
			continue
		}
		if movie && slices.Contains(videoExtensions, strings.ToLower(path.Ext(got))) {
			got = path.Dir(got)
		}
		if got == want {
			return
		}
		if first == "" {
			first = got
		}
	}
	if first == "" {
		return
	}
	if path.Base(first) == path.Base(want) {
		c.roots[[3]string{source, path.Dir(want), path.Dir(first)}]++
		return
	}
	c.add(source, "path|"+id, "Folder mismatch: "+title, fmt.Sprintf("%s uses %q; Jellyfin uses %q.", source, want, first))
}

func (c *comparison) rootFindings() {
	keys := make([][3]string, 0, len(c.roots))
	for key := range c.roots {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b [3]string) int { return slices.Compare(a[:], b[:]) })
	for _, key := range keys {
		c.add(key[0], "root|"+key[1]+"|"+key[2], fmt.Sprintf("%d %s items use a different library root", c.roots[key], key[0]),
			fmt.Sprintf("%s root %q; Jellyfin root %q. This is expected if the apps mount the library differently.", key[0], key[1], key[2]))
	}
}

type episodeKey struct{ season, number int }

var (
	genericTitle  = regexp.MustCompile(`^(episode\d+|tba|tbd)$`)
	episodeNumber = regexp.MustCompile(`(?i)s\d{1,2}e\d{1,3}`)
)

// normalizeTitle returns "" for placeholder titles that should not be compared.
func normalizeTitle(title string) string {
	if episodeNumber.MatchString(title) {
		return ""
	}
	normalized := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, title)
	if genericTitle.MatchString(normalized) {
		return ""
	}
	return normalized
}

func (c *comparison) episodes(series sonarr.Series, arrEpisodes []sonarr.Episode, jelly []jellyfin.Item) {
	id := strconv.Itoa(series.TVDBID)
	titles := map[episodeKey]string{}
	files := map[int]map[int]bool{}
	for _, e := range arrEpisodes {
		titles[episodeKey{e.SeasonNumber, e.EpisodeNumber}] = normalizeTitle(e.Title)
		if e.HasFile {
			if files[e.SeasonNumber] == nil {
				files[e.SeasonNumber] = map[int]bool{}
			}
			files[e.SeasonNumber][e.EpisodeNumber] = true
		}
	}

	library := map[int]map[int]bool{}
	jellyTitles := map[episodeKey]string{}
	unnumbered := 0
	for _, e := range jelly {
		if e.SeasonNumber == nil || e.EpisodeNumber == nil {
			unnumbered++
			continue
		}
		season, start := *e.SeasonNumber, *e.EpisodeNumber
		end := start
		if e.EpisodeNumberEnd != nil && *e.EpisodeNumberEnd > start && *e.EpisodeNumberEnd-start < 100 {
			end = *e.EpisodeNumberEnd
		}
		if library[season] == nil {
			library[season] = map[int]bool{}
		}
		for n := start; n <= end; n++ {
			library[season][n] = true
		}
		// Multi-episode files have combined titles that cannot be compared one-to-one.
		if start == end {
			if title := normalizeTitle(e.Name); title != "" {
				jellyTitles[episodeKey{season, start}] = title
			}
		}
	}

	if len(library) == 0 && len(files) > 0 {
		detail := "Jellyfin lists the series but no numbered episodes."
		if unnumbered > 0 {
			detail = fmt.Sprintf("Jellyfin lists %d episodes without season or episode numbers.", unnumbered)
		}
		c.add("sonarr", "count|"+id, "No Jellyfin episodes: "+series.Title, detail)
		return
	}

	seasons := map[int]bool{}
	for season := range files {
		seasons[season] = true
	}
	for season := range library {
		seasons[season] = true
	}
	ordered := make([]int, 0, len(seasons))
	for season := range seasons {
		ordered = append(ordered, season)
	}
	sort.Ints(ordered)
	for _, season := range ordered {
		key := id + "|" + strconv.Itoa(season)
		if have, listed := len(files[season]), len(library[season]); have != listed {
			c.add("sonarr", "count|"+key, fmt.Sprintf("Episode count mismatch: %s season %d", series.Title, season),
				fmt.Sprintf("Sonarr has files for %d episodes; Jellyfin lists %d.", have, listed))
		}
		c.titles(series.Title, key, season, titles, jellyTitles)
	}
}

// titles reports a constant offset as one finding, otherwise one summary per season.
func (c *comparison) titles(seriesTitle, key string, season int, arrTitles, jellyTitles map[episodeKey]string) {
	var mismatched []int
	for k, title := range jellyTitles {
		if k.season == season && arrTitles[k] != "" && arrTitles[k] != title {
			mismatched = append(mismatched, k.number)
		}
	}
	if len(mismatched) == 0 {
		return
	}
	sort.Ints(mismatched)
	bestOffset, bestCount := 0, 0
	for offset := -3; offset <= 3; offset++ {
		if offset == 0 {
			continue
		}
		count := 0
		for _, number := range mismatched {
			if arrTitles[episodeKey{season, number + offset}] == jellyTitles[episodeKey{season, number}] {
				count++
			}
		}
		if count > bestCount {
			bestOffset, bestCount = offset, count
		}
	}
	if bestCount >= 2 && bestCount*10 >= len(mismatched)*6 {
		c.add("sonarr", "offset|"+key, fmt.Sprintf("Season %d of %s appears shifted by %+d", season, seriesTitle, bestOffset),
			fmt.Sprintf("%d of %d differing Jellyfin titles match the Sonarr episode %+d positions away.", bestCount, len(mismatched), bestOffset))
		return
	}
	numbers := make([]string, 0, 5)
	for _, number := range mismatched[:min(len(mismatched), 5)] {
		numbers = append(numbers, strconv.Itoa(number))
	}
	more := ""
	if len(mismatched) > len(numbers) {
		more = ", ..."
	}
	c.add("sonarr", "titles|"+key, fmt.Sprintf("Episode titles differ: %s season %d", seriesTitle, season),
		fmt.Sprintf("%d titles differ (episodes %s%s).", len(mismatched), strings.Join(numbers, ", "), more))
}
