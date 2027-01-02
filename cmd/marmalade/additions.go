package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

// setSeriesPause is the owner's kill switch; it needs no service configuration.
func setSeriesPause(ctx context.Context, o options, out, errOut io.Writer) int {
	path, err := dataPath(o.statePath, "state.sqlite")
	if err != nil {
		report(errOut, "History error:", err)
		return 1
	}
	state, err := store.Open(path)
	if err != nil {
		report(errOut, "History error:", err)
		return 1
	}
	defer func() { _ = state.Close() }()
	if err := state.SetSeriesAddsPaused(ctx, o.disableLiveSeries, time.Now()); err != nil {
		report(errOut, "Could not change the series-add pause:", err)
		return 1
	}
	if o.disableLiveSeries {
		report(out, "Series additions are paused, including after restarts. An addition already being sent may still finish. To resume, run additions --enable and restart Marmalade.")
	} else {
		report(out, "The pause is removed. Restart Marmalade to resume series additions.")
	}
	return 0
}

// runAdditions shows series additions with no known outcome and, with
// --confirm, records what Sonarr currently lists so additions can continue.
func runAdditions(ctx context.Context, cfg config.Config, httpClient *httpclient.Client, o options, out, errOut io.Writer) int {
	path, err := dataPath(o.statePath, "state.sqlite")
	if err != nil {
		report(errOut, "History error:", err)
		return 1
	}
	state, err := store.Open(path)
	if err != nil {
		report(errOut, "History error:", err)
		return 1
	}
	defer func() { _ = state.Close() }()
	stuck, err := state.StuckSeriesAdds(ctx)
	if err != nil {
		report(errOut, "History error:", err)
		return 1
	}
	say := func(format string, args ...any) { report(out, fmt.Sprintf(format, args...)) }
	if len(stuck) == 0 {
		say("No series additions need review.")
		return 0
	}
	client, err := sonarr.New(cfg.Sonarr, httpClient)
	if err != nil {
		report(errOut, "Could not initialize Sonarr client:", err)
		return 1
	}
	// Checking a different Sonarr would say nothing about the attempt.
	bound, err := state.SeriesAddEndpoint(ctx)
	if err != nil {
		report(errOut, "History error:", err)
		return 1
	}
	if current, err := client.LiveSeriesEndpointReference(); err != nil || current != bound {
		report(errOut, "SONARR_URL does not match the Sonarr these additions were sent to.")
		return 1
	}
	series, err := client.Series(ctx)
	if err != nil {
		report(errOut, "Could not read Sonarr's series list, so nothing was changed:", err)
		return 1
	}
	exit := 0
	for _, item := range stuck {
		var preview struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal([]byte(item.PreviewJSON), &preview)
		id, err := strconv.Atoi(strings.TrimPrefix(item.TargetRef, "sonarr:tvdb:"))
		if err != nil {
			report(errOut, "A stored addition has an invalid target; nothing was changed for it.")
			exit = 1
			continue
		}
		listed := slices.ContainsFunc(series, func(s sonarr.Series) bool { return s.TVDBID == id })
		where := "is NOT in Sonarr"
		if listed {
			where = "is in Sonarr"
		}
		say("%q (asked %s) has an unknown outcome. It %s now.", preview.Title, item.CreatedAt.Local().Format("2006-01-02 15:04"), where)
		if !o.confirm {
			continue
		}
		if err := state.ResolveSeriesAdd(ctx, item, listed, time.Now()); err != nil {
			report(errOut, "Could not record the review:", err)
			exit = 1
			continue
		}
		say("Reviewed. Additions are no longer blocked by it.")
	}
	if !o.confirm {
		say("Nothing changed. Check Sonarr's Activity page, then run again with --confirm to unblock additions.")
	}
	return exit
}
