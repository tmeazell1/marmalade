package reconcile

import (
	"context"
	"fmt"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/services"
)

const pageSize = 500

// maxItems bounds paginated scans so a misbehaving server cannot loop forever.
const maxItems = 200000

func allPages(fetch func(start int) (jellyfin.Page, error)) ([]jellyfin.Item, error) {
	var items []jellyfin.Item
	for {
		page, err := fetch(len(items))
		if err != nil {
			return nil, err
		}
		if page.StartIndex != len(items) {
			return nil, fmt.Errorf("unexpected Jellyfin page offset")
		}
		items = append(items, page.Items...)
		if len(items) >= page.TotalRecordCount {
			return items, nil
		}
		if len(page.Items) == 0 || len(items) > maxItems {
			return nil, fmt.Errorf("incomplete Jellyfin scan")
		}
	}
}

// Collect reads the libraries. Errors are returned as messages so partial results remain usable.
func Collect(ctx context.Context, c services.Clients) (Inputs, []string) {
	in := Inputs{SonarrEpisodes: map[int][]sonarr.Episode{}, JellyfinEpisodes: map[string][]jellyfin.Item{}}
	var errs []string
	fail := func(what string, err error) { errs = append(errs, "reconcile "+what+": "+err.Error()) }

	var err error
	if in.Series, err = c.Sonarr.Series(ctx); err != nil {
		fail("sonarr series", err)
	} else {
		in.SonarrOK = true
	}
	if in.Movies, err = c.Radarr.Movies(ctx); err != nil {
		fail("radarr movies", err)
	} else {
		in.RadarrOK = true
	}
	in.JellyfinItems, err = allPages(func(start int) (jellyfin.Page, error) { return c.Jellyfin.Items(ctx, start, pageSize) })
	if err != nil {
		fail("jellyfin library", err)
		return in, errs
	}
	in.JellyfinOK = true

	byTVDB := map[int][]string{}
	for _, item := range in.JellyfinItems {
		if item.Type == "Series" {
			if id := ProviderID(item, "tvdb"); id > 0 {
				byTVDB[id] = append(byTVDB[id], item.ID)
			}
		}
	}
	for _, series := range in.Series {
		matches := byTVDB[series.TVDBID]
		if series.TVDBID <= 0 || len(matches) == 0 {
			continue
		}
		if ctx.Err() != nil {
			fail("episodes", ctx.Err())
			return in, errs
		}
		episodes, err := c.Sonarr.Episodes(ctx, series.ID)
		if err != nil {
			fail(fmt.Sprintf("sonarr episodes for series %d", series.ID), err)
			continue
		}
		in.SonarrEpisodes[series.ID] = episodes
		for _, id := range matches {
			items, err := allPages(func(start int) (jellyfin.Page, error) {
				return c.Jellyfin.LibraryEpisodes(ctx, id, start, pageSize)
			})
			if err != nil {
				fail(fmt.Sprintf("jellyfin episodes for series %d", series.ID), err)
				continue
			}
			in.JellyfinEpisodes[id] = items
		}
	}
	return in, errs
}
