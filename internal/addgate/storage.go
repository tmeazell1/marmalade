// Package addgate holds the safeguards shared by media-add flows.
package addgate

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/tmeazell1/marmalade/internal/clients/arr"
)

const DefaultMinFreePercent = 3.0

// Blocked carries a reason that is safe to show to any signed-in user.
type Blocked struct{ Reason string }

func (b *Blocked) Error() string { return b.Reason }

var errStorageUnknown = &Blocked{"Could not check free space on the server, so nothing was added. Ask the owner to check the media server."}

type VolumeReader interface {
	Volumes(context.Context) ([]arr.Volume, error)
}

// QuotaReader reports an account allowance, which on a shared host is smaller
// than any disk the media services can see.
type QuotaReader interface {
	Quota(context.Context) (free, total int64, err error)
}

// CheckQuota applies the same floor as CheckStorage to the account quota.
func CheckQuota(ctx context.Context, reader QuotaReader, minPercent float64) error {
	free, total, err := reader.Quota(ctx)
	if err != nil {
		return errStorageUnknown
	}
	return checkFree(free, total, minPercent)
}

// CheckStorage allows an add only when the volume holding destination is known
// to have at least minPercent free. It is a floor, not a space reservation.
func CheckStorage(ctx context.Context, reader VolumeReader, destination string, minPercent float64) error {
	volumes, err := reader.Volumes(ctx)
	if err != nil {
		return errStorageUnknown
	}
	best, matches := -1, 0
	var volume arr.Volume
	for _, candidate := range volumes {
		length, ok := mountMatch(candidate.Path, destination)
		switch {
		case !ok || length < best:
		case length > best:
			best, matches, volume = length, 1, candidate
		default:
			matches++
		}
	}
	if matches != 1 || volume.FreeSpace == nil || volume.TotalSpace == nil {
		return errStorageUnknown
	}
	return checkFree(*volume.FreeSpace, *volume.TotalSpace, minPercent)
}

func checkFree(freeBytes, totalBytes int64, minPercent float64) error {
	if totalBytes <= 0 || freeBytes < 0 || freeBytes > totalBytes || !(minPercent > 0 && minPercent < 100) {
		return errStorageUnknown
	}
	free := float64(freeBytes) * 100
	total := float64(totalBytes)
	if free >= minPercent*total {
		return nil
	}
	// Round down so a blocked value never displays as meeting the threshold.
	shown := math.Floor(free/total*10) / 10
	return &Blocked{fmt.Sprintf("Not enough free space to add this: the server has %.1f%% free and at least %g%% is required. Ask the owner to free up space.", shown, minPercent)}
}

// mountMatch reports whether destination is inside mount, and how specific mount is.
func mountMatch(mount, destination string) (int, bool) {
	if strings.TrimSpace(mount) == "" || destination == "" {
		return 0, false
	}
	mount, destination = normalizePath(mount), normalizePath(destination)
	return len(mount), destination == mount || strings.HasPrefix(destination, mount+"/")
}

func normalizePath(path string) string {
	// Drive letters and UNC shares are Windows paths, which ignore case.
	if (len(path) >= 2 && path[1] == ':') || strings.HasPrefix(path, `\\`) {
		path = strings.ToLower(strings.ReplaceAll(path, `\`, "/"))
	}
	return strings.TrimRight(path, "/")
}
