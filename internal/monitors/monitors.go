// Package monitors runs deterministic, read-only health checks across the media services.
package monitors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tmeazell1/marmalade/internal/clients/arr"
	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/services"
)

const (
	historyPageSize = 100
	queuePageSize   = 200
	maxPages        = 10
	diskWarnPercent = 10.0
	diskCritPercent = 5.0
	// stallTolerance absorbs timing jitter between scheduled runs.
	stallTolerance = 10 * time.Second
)

// Tracker records progress samples and reports when a value last changed.
type Tracker interface {
	Since(ctx context.Context, key, value string, now time.Time, maxGap time.Duration) (time.Time, error)
}

type Options struct {
	// Tracker enables stall detection. Without it, stalled downloads are not reported.
	Tracker    Tracker
	StallAfter time.Duration
	// MaxGap restarts a stall timer when observations are further apart than this.
	MaxGap time.Duration
	Now    time.Time
}

type Result struct {
	Findings []finding.Finding
	// Completed lists the scopes that were fully checked.
	Completed []string
	// Errors are human-readable summaries of Failures.
	Errors   []string
	Failures []Failure
}

// Failure records a check that did not complete.
type Failure struct {
	Check  string
	Status obs.Status
}

// Status summarizes how completely the monitors observed the system.
// Findings from a Partial or Failed run say nothing about the unchecked scopes.
func (r Result) Status() obs.Status {
	if len(r.Failures) == 0 {
		return obs.Complete
	}
	if len(r.Completed) > 0 {
		return obs.Partial
	}
	statuses := make([]obs.Status, 0, len(r.Failures))
	for _, f := range r.Failures {
		statuses = append(statuses, f.Status)
	}
	return obs.Worst(statuses...)
}

type run struct {
	c      services.Clients
	opts   Options
	result Result
}

// Run executes every monitor. A failed check is recorded as an error and leaves its scope incomplete.
func Run(ctx context.Context, clients services.Clients, opts Options) Result {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	r := &run{c: clients, opts: opts}
	up := r.reachability(ctx)

	downloadIDs := map[string]bool{}
	if up["sabnzbd"] {
		r.sabQueue(ctx, downloadIDs)
		r.sabHistory(ctx)
	}
	if up["qbittorrent"] {
		r.torrents(ctx, downloadIDs)
	}
	if up["sonarr"] {
		r.arrHealth(ctx, "sonarr", r.c.Sonarr.Health)
		r.arrQueue(ctx, "sonarr", r.c.Sonarr.Queue, downloadIDs)
	}
	if up["radarr"] {
		r.arrHealth(ctx, "radarr", r.c.Radarr.Health)
		r.arrQueue(ctx, "radarr", r.c.Radarr.Queue, downloadIDs)
	}
	if up["prowlarr"] {
		r.arrHealth(ctx, "prowlarr", r.c.Prowlarr.Health)
		r.indexers(ctx)
	}
	r.disk(ctx, up)
	return r.result
}

func (r *run) add(scope, source string, severity finding.Severity, id, title, detail string) {
	key := scope + "|" + id
	sum := sha256.Sum256([]byte(key))
	r.result.Findings = append(r.result.Findings, finding.Finding{
		ID: hex.EncodeToString(sum[:6]), Source: source, Severity: severity, Title: title, Detail: detail,
		Scope: scope, DedupeKey: key, FirstSeen: r.opts.Now, LastSeen: r.opts.Now,
	})
}

func (r *run) fail(check string, err error) {
	r.result.Errors = append(r.result.Errors, check+": "+err.Error())
	r.result.Failures = append(r.result.Failures, Failure{Check: check, Status: obs.Classify(err)})
}

func (r *run) partial(check, message string) {
	r.result.Errors = append(r.result.Errors, check+": "+message)
	r.result.Failures = append(r.result.Failures, Failure{Check: check, Status: obs.Partial})
}

func (r *run) complete(scope string) { r.result.Completed = append(r.result.Completed, scope) }

func (r *run) reachability(ctx context.Context) map[string]bool {
	probes := []struct {
		name  string
		probe func() error
	}{
		{"sonarr", func() error { _, err := r.c.Sonarr.SystemStatus(ctx); return err }},
		{"radarr", func() error { _, err := r.c.Radarr.SystemStatus(ctx); return err }},
		{"prowlarr", func() error { _, err := r.c.Prowlarr.Health(ctx); return err }},
		{"jellyfin", func() error { _, err := r.c.Jellyfin.SystemInfo(ctx); return err }},
		{"sabnzbd", func() error { _, err := r.c.SABnzbd.Queue(ctx, 0, 1); return err }},
		{"qbittorrent", func() error { _, err := r.c.QBittorrent.Version(ctx); return err }},
	}
	up := make(map[string]bool, len(probes))
	for _, p := range probes {
		scope := "reachability:" + p.name
		err := p.probe()
		// A cancelled run says nothing about the service, so leave the scope incomplete.
		if err != nil && ctx.Err() != nil {
			r.fail(scope, ctx.Err())
			continue
		}
		if err != nil {
			r.add(scope, p.name, finding.Critical, "unreachable", p.name+" is unreachable", err.Error())
			r.fail(scope, err)
		} else {
			up[p.name] = true
		}
		r.complete(scope)
	}
	return up
}

// stalled reports whether key has shown the same value for at least StallAfter.
func (r *run) stalled(ctx context.Context, key, value string) (bool, error) {
	since, err := r.opts.Tracker.Since(ctx, key, value, r.opts.Now, r.opts.MaxGap)
	if err != nil {
		return false, err
	}
	return r.opts.Now.Sub(since) >= r.opts.StallAfter-stallTolerance, nil
}

func (r *run) stall(ctx context.Context, scope, source, id, name, value string) bool {
	stuck, err := r.stalled(ctx, scope+"|"+id, value)
	if err != nil {
		r.fail(scope, err)
		return false
	}
	if stuck {
		r.add(scope, source, finding.Warning, id, "Stalled download: "+name, fmt.Sprintf("No progress for at least %s.", r.opts.StallAfter))
	}
	return true
}

// sabQueue records SABnzbd download IDs and, with a tracker, checks for stalls.
func (r *run) sabQueue(ctx context.Context, downloadIDs map[string]bool) {
	if r.opts.Tracker == nil {
		return
	}
	const scope = "stalled:sabnzbd"
	for page := 0; page < maxPages; page++ {
		queue, err := r.c.SABnzbd.Queue(ctx, page*historyPageSize, historyPageSize)
		if err != nil {
			r.fail(scope, err)
			return
		}
		for _, slot := range queue.Slots {
			downloadIDs[strings.ToLower(slot.ID)] = true
			if queue.Paused || !strings.EqualFold(slot.Status, "Downloading") {
				continue
			}
			if !r.stall(ctx, scope, "sabnzbd", slot.ID, slot.Filename, slot.Percentage+"|"+slot.SizeLeft+"|"+slot.MBLeft) {
				return
			}
		}
		if page*historyPageSize+len(queue.Slots) >= queue.TotalSlots || len(queue.Slots) == 0 {
			r.complete(scope)
			return
		}
	}
}

func (r *run) sabHistory(ctx context.Context) {
	const scope = "failed:sabnzbd"
	for page := 0; page < maxPages; page++ {
		history, err := r.c.SABnzbd.History(ctx, page*historyPageSize, historyPageSize)
		if err != nil {
			r.fail(scope, err)
			return
		}
		for _, slot := range history.Slots {
			if strings.EqualFold(slot.Status, "failed") {
				r.add(scope, "sabnzbd", finding.Warning, slot.ID, "Failed download: "+slot.Name, slot.FailMessage)
			}
		}
		if page*historyPageSize+len(history.Slots) >= history.TotalSlots || len(history.Slots) == 0 {
			r.complete(scope)
			return
		}
	}
	r.partial(scope, fmt.Sprintf("only the newest %d history entries were checked", maxPages*historyPageSize))
}

func (r *run) torrents(ctx context.Context, downloadIDs map[string]bool) {
	torrents, err := r.c.QBittorrent.Torrents(ctx)
	if err != nil {
		r.fail("failed:qbittorrent", err)
		return
	}
	trackable := r.opts.Tracker != nil
	for _, t := range torrents {
		downloadIDs[strings.ToLower(t.Hash)] = true
		if t.State == "error" || t.State == "missingFiles" {
			r.add("failed:qbittorrent", "qbittorrent", finding.Warning, t.Hash, "Failed download: "+t.Name, "State: "+t.State)
		}
		active := slices.Contains([]string{"downloading", "stalledDL", "metaDL", "forcedDL", "forcedMetaDL"}, t.State)
		if trackable && active && t.Progress < 1 {
			trackable = r.stall(ctx, "stalled:qbittorrent", "qbittorrent", t.Hash, t.Name, strconv.FormatFloat(t.Progress, 'f', -1, 64))
		}
	}
	r.complete("failed:qbittorrent")
	if trackable {
		r.complete("stalled:qbittorrent")
	}
}

type queueFunc func(context.Context, int, int) (arr.Page[arr.QueueItem], error)

type download struct {
	id, title, state string
	messages         []string
	pendingOnly      bool
	downloading      bool
	sizeLeft         float64
}

// groupDownloads merges queue records, since season packs have one record per episode.
func groupDownloads(items []arr.QueueItem) []*download {
	var order []*download
	byID := map[string]*download{}
	for _, item := range items {
		id := item.DownloadID
		if id == "" {
			id = "queue-" + strconv.Itoa(item.ID)
		}
		d := byID[id]
		if d == nil {
			d = &download{id: id, title: item.Title, pendingOnly: true}
			byID[id] = d
			order = append(order, d)
		}
		for _, group := range item.StatusMessages {
			for _, message := range group.Messages {
				if len(d.messages) < 3 && !slices.Contains(d.messages, message) {
					d.messages = append(d.messages, message)
				}
			}
		}
		state := strings.ToLower(item.TrackedDownloadState)
		switch {
		case state == "importblocked" || state == "failedpending" || len(item.StatusMessages) > 0:
			d.state, d.pendingOnly = item.TrackedDownloadState, false
		case state == "importpending" && d.state == "":
			d.state = item.TrackedDownloadState
		}
		if strings.EqualFold(item.Status, "downloading") && item.Sizeleft > 0 {
			d.downloading = true
			d.sizeLeft += item.Sizeleft
		}
	}
	return order
}

func (r *run) arrQueue(ctx context.Context, service string, queue queueFunc, downloadIDs map[string]bool) {
	importScope, stallScope := "queue:"+service, "stalled:"+service
	var items []arr.QueueItem
	complete := false
	for page := 1; page <= maxPages && !complete; page++ {
		data, err := queue(ctx, page, queuePageSize)
		if err != nil {
			r.fail(importScope, err)
			return
		}
		items = append(items, data.Records...)
		complete = len(items) >= data.TotalRecords || len(data.Records) == 0
	}

	trackable := r.opts.Tracker != nil
	importsChecked := true
	for _, d := range groupDownloads(items) {
		if d.state != "" {
			report := true
			// importPending is normal while an import runs; only report it once it persists.
			if d.pendingOnly && r.opts.Tracker != nil {
				stuck, err := r.stalled(ctx, importScope+"|"+d.id, d.state)
				if err != nil {
					r.fail(importScope, err)
					importsChecked = false
				}
				report = stuck
			}
			if report {
				detail := "State: " + d.state
				if len(d.messages) > 0 {
					detail += "; " + strings.Join(d.messages, "; ")
				}
				r.add(importScope, service, finding.Warning, d.id, "Import needs attention: "+d.title, detail)
			}
		}
		// Stalls already covered by a download client are not reported twice.
		if trackable && d.downloading && !downloadIDs[strings.ToLower(d.id)] {
			trackable = r.stall(ctx, stallScope, service, d.id, d.title, strconv.FormatFloat(d.sizeLeft, 'f', 0, 64))
		}
	}
	if complete && importsChecked {
		r.complete(importScope)
	}
	if complete && trackable {
		r.complete(stallScope)
	}
}

func (r *run) arrHealth(ctx context.Context, service string, health func(context.Context) ([]arr.Health, error)) {
	scope := "health:" + service
	entries, err := health(ctx)
	if err != nil {
		r.fail(scope, err)
		return
	}
	// Group by check so changing message text does not create a new alert each run.
	type check struct {
		severity finding.Severity
		messages []string
	}
	var order []string
	checks := map[string]*check{}
	for _, entry := range entries {
		severity := finding.Warning
		switch strings.ToLower(entry.Type) {
		case "error":
			severity = finding.Critical
		case "warning":
		default:
			continue
		}
		c := checks[entry.Source]
		if c == nil {
			c = &check{severity: severity}
			checks[entry.Source] = c
			order = append(order, entry.Source)
		}
		if severity == finding.Critical {
			c.severity = finding.Critical
		}
		c.messages = append(c.messages, entry.Message)
	}
	for _, name := range order {
		c := checks[name]
		r.add(scope, service, c.severity, name, service+" health: "+name, strings.Join(c.messages, "; "))
	}
	r.complete(scope)
}

func (r *run) indexers(ctx context.Context) {
	const scope = "indexers:prowlarr"
	statuses, err := r.c.Prowlarr.IndexerStatuses(ctx)
	if err != nil {
		r.fail(scope, err)
		return
	}
	indexers, err := r.c.Prowlarr.Indexers(ctx)
	if err != nil {
		r.fail(scope, err)
		return
	}
	names := make(map[int]string, len(indexers))
	for _, indexer := range indexers {
		names[indexer.ID] = indexer.Name
	}
	for _, status := range statuses {
		if status.DisabledTill == "" {
			continue
		}
		if until, err := time.Parse(time.RFC3339, status.DisabledTill); err == nil && !until.After(r.opts.Now) {
			continue
		}
		name := names[status.IndexerID]
		if name == "" {
			name = "ID " + strconv.Itoa(status.IndexerID)
		}
		r.add(scope, "prowlarr", finding.Warning, strconv.Itoa(status.IndexerID), "Indexer disabled: "+name, "Disabled until "+status.DisabledTill)
	}
	r.complete(scope)
}

// disk merges Sonarr and Radarr mounts, which usually report the same filesystem.
func (r *run) disk(ctx context.Context, up map[string]bool) {
	const scope = "disk"
	complete := true
	seen := map[string]bool{}
	for _, source := range []struct {
		name string
		get  func(context.Context) ([]arr.DiskSpace, error)
	}{{"sonarr", r.c.Sonarr.DiskSpace}, {"radarr", r.c.Radarr.DiskSpace}} {
		if !up[source.name] {
			complete = false
			continue
		}
		disks, err := source.get(ctx)
		if err != nil {
			r.fail(scope+":"+source.name, err)
			complete = false
			continue
		}
		for _, d := range disks {
			if d.TotalSpace <= 0 || seen[d.Path] {
				continue
			}
			seen[d.Path] = true
			free := float64(d.FreeSpace) / float64(d.TotalSpace) * 100
			if free >= diskWarnPercent {
				continue
			}
			severity := finding.Warning
			if free < diskCritPercent {
				severity = finding.Critical
			}
			r.add(scope, source.name, severity, d.Path, "Low disk space: "+d.Path,
				fmt.Sprintf("%.1f%% free (%.1f GiB).", math.Max(free, 0), float64(d.FreeSpace)/(1<<30)))
		}
	}
	if complete {
		r.complete(scope)
	}
}
