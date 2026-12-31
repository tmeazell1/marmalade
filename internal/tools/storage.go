package tools

import (
	"context"
	"encoding/json"
	"math"

	"github.com/tmeazell1/marmalade/internal/addgate"
	"github.com/tmeazell1/marmalade/internal/obs"
)

// StorageQuota is the configured account quota reader, or nil. The add gate
// shares it so both stay within the endpoint's rate limit.
func (r *Registry) StorageQuota() addgate.QuotaReader { return r.quota }

func (r *Registry) storageSpace(ctx context.Context, raw json.RawMessage) (any, error) {
	return r.storageSpaceFor(ctx, raw, false)
}

func (r *Registry) householdStorageSpace(ctx context.Context, raw json.RawMessage) (any, error) {
	return r.storageSpaceFor(ctx, raw, true)
}

func (r *Registry) storageSpaceFor(ctx context.Context, raw json.RawMessage, family bool) (any, error) {
	if _, err := decode[struct{}](raw); err != nil {
		return nil, err
	}
	unavailable := func(status obs.Status, message string) any {
		return observedStatus("ultra", map[string]string{"message": message}, status)
	}
	if r.quota == nil {
		if family {
			return unavailable(obs.Unsupported, "The account storage quota is not available. Ask the owner for help."), nil
		}
		return unavailable(obs.Unsupported, "The account storage quota is not set up, so available space is unknown. Disk figures from Sonarr or Radarr may describe a shared server rather than this account. The owner can set ULTRA_API_URL and ULTRA_API_TOKEN."), nil
	}
	free, total, err := r.quota.Quota(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || total <= 0 {
		return unavailable(obs.Failed, "The account storage quota could not be read, so available space is unknown. Try again in a minute. New series cannot be added while it is unreadable."), nil
	}
	gib := func(bytes float64) float64 { return math.Floor(bytes/(1<<30)*10) / 10 }
	reserve := r.minFreePercent / 100 * float64(total)
	return observedStatus("ultra", struct {
		FreeGiB          float64 `json:"free_gib"`
		UsedGiB          float64 `json:"used_gib"`
		TotalGiB         float64 `json:"total_gib"`
		FreePercent      float64 `json:"free_percent"`
		MinimumPercent   float64 `json:"minimum_free_percent_for_additions"`
		UntilBlockedGiB  float64 `json:"gib_left_before_additions_stop"`
		AdditionsBlocked bool    `json:"additions_blocked"`
	}{
		gib(float64(free)), gib(float64(total - free)), gib(float64(total)),
		math.Floor(float64(free)/float64(total)*1000) / 10, r.minFreePercent,
		gib(max(float64(free)-reserve, 0)), float64(free) < reserve,
	}, obs.Complete), nil
}
