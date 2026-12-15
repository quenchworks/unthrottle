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
	var wait time.Duration
	cmd := &cobra.Command{
		Use:    "probe URL...",
		Short:  "Check that each URL answers 200 with unthrottle metrics",
		Hidden: true,
		Args:   cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, urls []string) error {
			c := &http.Client{Timeout: 10 * time.Second}
			for _, u := range urls {
				// a fresh install has no samples yet, so /metrics stays empty until the first interval
				deadline := time.Now().Add(wait)
				for {
					err := probe(cmd, c, u)
					if err == nil {
						break
					}
					if _, usage := err.(usageError); usage || time.Now().After(deadline) {
						return err
					}
					select {
					case <-cmd.Context().Done():
						return err
					case <-time.After(2 * time.Second):
					}
				}
				fmt.Fprintln(cmd.OutOrStdout(), "ok", u)
			}
			return nil
		},
	}
	cmd.Flags().DurationVar(&wait, "wait", 90*time.Second, "keep retrying each URL this long")
	return cmd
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
