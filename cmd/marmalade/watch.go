package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/monitors"
	"github.com/tmeazell1/marmalade/internal/notify"
	"github.com/tmeazell1/marmalade/internal/services"
	"github.com/tmeazell1/marmalade/internal/store"
	"github.com/tmeazell1/marmalade/internal/watch"
)

func runWatch(ctx context.Context, cfg config.Config, client *httpclient.Client, o options, out, errOut io.Writer) int {
	var ntfy *notify.Ntfy
	if o.notify || o.testNotify {
		if cfg.NtfyTopic == "" {
			report(errOut, "Set NTFY_TOPIC before using ntfy notifications.")
			return 1
		}
		var err error
		if ntfy, err = notify.NewNtfy(cfg.NtfyTopic, client); err != nil {
			report(errOut, "Configuration error:", err)
			return 1
		}
	}
	if o.testNotify {
		if err := ntfy.Send(ctx, "Test notification from Marmalade.", "default"); err != nil {
			report(errOut, err)
			return 1
		}
		report(out, "Test notification sent.")
		return 0
	}
	interval := o.interval
	if interval == 0 {
		interval = cfg.WatchInterval
	}
	if interval < time.Minute || interval > 24*time.Hour || o.stallAfter < time.Minute {
		report(errOut, "Interval must be from 1m to 24h and stall-after at least 1m.")
		return 2
	}
	if o.healthAddr != "" && !o.once {
		host, _, err := net.SplitHostPort(o.healthAddr)
		if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
			report(errOut, "Health address must be a loopback IP and port.")
			return 2
		}
	}
	clients, err := services.New(cfg, client)
	if err != nil {
		report(errOut, "Configuration error:", err)
		return 1
	}
	path, err := dataPath(o.statePath, "state.sqlite")
	if err != nil {
		report(errOut, "State error:", err)
		return 1
	}
	state, err := store.Open(path)
	if err != nil {
		report(errOut, "State error:", err)
		return 1
	}
	defer func() {
		if err := state.Close(); err != nil {
			report(errOut, "Could not close state database:", err)
		}
	}()

	notifiers := []notify.Notifier{notify.Console{Out: out}}
	if ntfy != nil {
		notifiers = append(notifiers, ntfy)
	}
	runner := &watch.Runner{
		Check: func(ctx context.Context, now time.Time) monitors.Result {
			return monitors.Run(ctx, clients, monitors.Options{
				Tracker: state, StallAfter: o.stallAfter, MaxGap: 3 * interval, Now: now,
			})
		},
		Store: state, Notifiers: notifiers, Redact: cfg.Redactor(), Log: errOut, Interval: interval,
	}
	if o.once {
		if err := runner.RunOnce(ctx); err != nil {
			report(errOut, "Watch run failed:", runner.Redact(err.Error()))
			return 1
		}
		return 0
	}

	if o.healthAddr != "" {
		listener, err := net.Listen("tcp", o.healthAddr)
		if err != nil {
			report(errOut, "Could not start health endpoint:", err)
			return 1
		}
		server := &http.Server{Handler: http.HandlerFunc(runner.Health), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				report(errOut, "Health endpoint error:", err)
			}
		}()
		defer func() { _ = server.Close() }()
		report(out, fmt.Sprintf("Health endpoint: http://%s/healthz", listener.Addr()))
	}
	alerts := "off (add --notify to enable)"
	if ntfy != nil {
		alerts = "on"
	}
	report(out, fmt.Sprintf("Watching every %s; stall threshold %s; ntfy %s. Press Ctrl+C to stop.", interval, o.stallAfter, alerts))
	if err := runner.Loop(ctx); err != nil {
		report(errOut, "Watch error:", err)
		return 1
	}
	return 0
}
