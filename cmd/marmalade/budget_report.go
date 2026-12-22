package main

import (
	"fmt"
	"io"

	"github.com/tmeazell1/marmalade/internal/budget"
)

// writeUsage prints settled usage so it can be compared with the provider's usage page.
func writeUsage(out io.Writer, month string, usage []budget.ModelUsage) error {
	if _, err := fmt.Fprintf(out, "\nSettled usage for %s (UTC):\n", month); err != nil {
		return err
	}
	if len(usage) == 0 {
		_, err := fmt.Fprintln(out, "  No settled requests.")
		return err
	}
	for _, u := range usage {
		if _, err := fmt.Fprintf(out, "  %s: %d requests; provider-reported %d input / %d output tokens; estimated $%.6f\n",
			u.Model, u.Requests, u.InputTokens, u.OutputTokens, u.EstimatedUSD); err != nil {
			return err
		}
		if u.OperatorVerified > 0 {
			if _, err := fmt.Fprintf(out, "    %d request(s) were operator-verified and have no token data, so token totals are incomplete.\n", u.OperatorVerified); err != nil {
				return err
			}
		}
		if u.OverReservation > 0 {
			if _, err := fmt.Fprintf(out, "    %d request(s) reported usage above their reservation and blocked further calls until reviewed.\n", u.OverReservation); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintln(out, "  Compare token counts with the provider's usage page; the provider is authoritative for billing. The estimate is deliberately conservative.")
	return err
}
