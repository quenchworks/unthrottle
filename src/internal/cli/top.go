package cli

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/quenchworks/unthrottle/src/internal/top"
)

func topCmd() *cobra.Command {
	var (
		namespace string
		interval  time.Duration
		n         int
	)
	c := &cobra.Command{
		Use:   "top",
		Short: "List the most CPU-throttled containers from the kubelets' cAdvisor counters, no install needed",
		Long: "top reads every node's cAdvisor metrics through the API server, waits --interval, reads them again\n" +
			"and prints the containers whose CPU limit throttled the largest share of their CFS periods in between.\n" +
			"It needs list on nodes and get on nodes/proxy.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if interval <= 0 || n <= 0 {
				return usageError{errInvalidTopFlags}
			}
			kube, _, err := clients()
			if err != nil {
				return err
			}
			return top.Run(cmd.Context(), kube, namespace, interval, n, cmd.OutOrStdout())
		},
	}
	c.Flags().StringVarP(&namespace, "namespace", "n", "", "only this namespace (default all)")
	c.Flags().DurationVar(&interval, "interval", 10*time.Second, "time between the two samples")
	c.Flags().IntVar(&n, "limit", 20, "rows to print")
	return c
}
