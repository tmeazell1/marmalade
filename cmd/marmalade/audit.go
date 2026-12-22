package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/monitors"
	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/reconcile"
	"github.com/tmeazell1/marmalade/internal/services"
)

const auditTimeout = 10 * time.Minute

type auditReport struct {
	GeneratedAt time.Time `json:"generated_at"`
	// Status is Complete only when every check finished; findings from a
	// partial run say nothing about the checks that did not finish.
	Status    obs.Status           `json:"status"`
	Integrity *reconcile.Integrity `json:"integrity"`
	Findings  []finding.Finding    `json:"findings"`
	Errors    []string             `json:"errors"`
}

func runAudit(ctx context.Context, cfg config.Config, client *httpclient.Client, o options, out, errOut io.Writer) int {
	clients, err := services.New(cfg, client)
	if err != nil {
		report(errOut, "Configuration error:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, auditTimeout)
	defer cancel()
	now := time.Now().UTC()
	checks := monitors.Run(ctx, clients, monitors.Options{Now: now})
	inputs, errs := reconcile.Collect(ctx, clients)
	library := reconcile.Compare(inputs)

	status := checks.Status()
	if len(errs) > 0 && status == obs.Complete {
		status = obs.Partial
	}
	result := auditReport{GeneratedAt: now, Status: status, Integrity: library.Integrity,
		Findings: append(checks.Findings, library.Findings...), Errors: append(checks.Errors, errs...)}
	for i := range result.Findings {
		result.Findings[i].FirstSeen, result.Findings[i].LastSeen = now, now
	}
	redact := cfg.Redactor()
	finding.Redact(result.Findings, redact)
	for i := range result.Errors {
		result.Errors[i] = redact(result.Errors[i])
	}
	if result.Findings == nil {
		result.Findings = []finding.Finding{}
	}
	if result.Errors == nil {
		result.Errors = []string{}
	}

	if o.jsonOutput {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		err = encoder.Encode(result)
	} else {
		err = writeAudit(out, result)
	}
	if err != nil {
		report(errOut, "Could not write report:", err)
		return 1
	}
	if len(result.Errors) > 0 {
		return 1
	}
	return 0
}

// cell keeps service text from breaking the table layout or controlling the terminal.
func cell(value string) string {
	value = finding.Printable(value)
	runes := []rune(value)
	if len(runes) > 160 {
		return string(runes[:157]) + "..."
	}
	return value
}

func writeAudit(out io.Writer, r auditReport) error {
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if len(r.Findings) == 0 {
		_, _ = fmt.Fprintln(table, "No findings from completed checks.")
	} else {
		_, _ = fmt.Fprintln(table, "SEVERITY\tSOURCE\tFINDING\tDETAIL")
		for _, f := range r.Findings {
			_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", f.Severity, f.Source, cell(f.Title), cell(f.Detail))
		}
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if r.Integrity != nil {
		if _, err := fmt.Fprintf(out, "\nLibrary integrity: %.1f%% (%d of %d items matched)\n", r.Integrity.Percent, r.Integrity.Matched, r.Integrity.Total); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintln(out, "\nLibrary integrity: unavailable (libraries were not fully read)"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Audit status: %s\n", r.Status); err != nil {
		return err
	}
	if len(r.Errors) > 0 {
		if _, err := fmt.Fprintln(out, "Incomplete checks (absence of findings does not mean these are healthy):"); err != nil {
			return err
		}
		for _, e := range r.Errors {
			if _, err := fmt.Fprintf(out, "  %s\n", cell(e)); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintln(out, "Stalled downloads are only detected by watch, which compares progress over time.")
	return err
}
