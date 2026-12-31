package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/tmeazell1/marmalade/internal/obs"
)

type seriesAddContextKey struct{}

// SeriesAddCandidate is safe to show to the model after preparing a confirmation.
type SeriesAddCandidate struct {
	Title string `json:"title"`
	Year  int    `json:"year,omitempty"`
}

// WithSeriesAddRequest provides a request-scoped, confirmation-only capability.
func WithSeriesAddRequest(ctx context.Context, prepare func(context.Context, int) (SeriesAddCandidate, error)) context.Context {
	return context.WithValue(ctx, seriesAddContextKey{}, prepare)
}

func seriesAddRequest(ctx context.Context) func(context.Context, int) (SeriesAddCandidate, error) {
	prepare, _ := ctx.Value(seriesAddContextKey{}).(func(context.Context, int) (SeriesAddCandidate, error))
	return prepare
}

func (r *Registry) prepareSeriesAdd(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		TVDBID int `json:"tvdb_id"`
	}](raw)
	if err != nil || args.TVDBID <= 0 || int64(args.TVDBID) > 2147483647 {
		return nil, fmt.Errorf("invalid series selection")
	}
	prepare := seriesAddRequest(ctx)
	if prepare == nil {
		return nil, fmt.Errorf("series addition is unavailable")
	}
	candidate, err := prepare(ctx, args.TVDBID)
	if err != nil {
		return nil, err
	}
	return observedStatus("sonarr", struct {
		Series SeriesAddCandidate `json:"series"`
		Notice string             `json:"notice"`
	}{candidate, "Confirmation requested; the series has not been added."}, obs.Complete), nil
}
