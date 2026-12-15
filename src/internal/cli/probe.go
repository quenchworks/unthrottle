package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// probeCmd backs the chart's helm test: the image has no shell or HTTP client, so the binary checks itself.
func probeCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "probe URL...",
		Short:  "Check that each URL answers 200 with unthrottle metrics",
		Hidden: true,
		Args:   cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, urls []string) error {
			c := &http.Client{Timeout: 10 * time.Second}
			for _, u := range urls {
				if err := probe(cmd, c, u); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "ok", u)
			}
			return nil
		},
	}
}

func probe(cmd *cobra.Command, c *http.Client, u string) error {
	req, err := http.NewRequestWithContext(cmd.Context(), http.MethodGet, u, nil)
	if err != nil {
		return usageError{err}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("%s: %w", u, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: status %d", u, resp.StatusCode)
	}
	if !strings.Contains(string(body), "unthrottle_") {
		return fmt.Errorf("%s: no unthrottle_ metrics in the response", u)
	}
	return nil
}
