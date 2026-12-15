// Package cli is the unthrottle command tree: agent, operator and version.
package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Version is stamped at build time with -ldflags "-X github.com/quenchworks/unthrottle/src/internal/cli.Version=...".
var Version = "dev"

// Execute runs the command tree and returns the process exit code: 0 ok, 1 runtime error, 2 usage.
func Execute(ctx context.Context) int {
	root := &cobra.Command{
		Use:           "unthrottle",
		Short:         "Find Kubernetes containers throttled by their CPU limits, and lift the limits where you opt in",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			lvl, _ := cmd.Flags().GetString("log-level")
			var l slog.Level
			if err := l.UnmarshalText([]byte(lvl)); err != nil {
				return usageError{fmt.Errorf("--log-level: %w", err)}
			}
			slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: l})))
			return nil
		},
	}
	root.PersistentFlags().String("log-level", env("LOG_LEVEL", "info"), "debug, info, warn or error")
	root.AddCommand(agentCmd(), operatorCmd(), policyCmd(), probeCmd(), topCmd(), versionCmd())
	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if _, ok := err.(usageError); ok {
			return 2
		}
		return 1
	}
	return 0
}

type usageError struct{ error }

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// clients use the in-cluster service account, or KUBECONFIG / ~/.kube/config outside a cluster.
func clients() (kubernetes.Interface, dynamic.Interface, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		cfg, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), nil).ClientConfig()
		if err != nil {
			return nil, nil, fmt.Errorf("kubernetes config: %w", err)
		}
	}
	cfg.UserAgent = "unthrottle/" + Version
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	return kube, dyn, err
}
