package cli

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/quenchworks/unthrottle/src/internal/operator"
)

var (
	errNoNode          = errors.New("the agent needs its node name: --node or NODE_NAME")
	errInvalidTopFlags = errors.New("--interval and --limit must be positive")
)

func operatorCmd() *cobra.Command {
	var c operator.Config
	cmd := &cobra.Command{
		Use:   "operator",
		Short: "Cluster-wide: a ThrottleReport per workload, alerts, and opt-in removal or raising of limits.cpu",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if c.Threshold <= 0 || c.Threshold > 1 {
				return usageError{fmt.Errorf("--threshold must be in (0, 1], got %g", c.Threshold)}
			}
			if c.RaiseFactor <= 1 {
				return usageError{fmt.Errorf("--raise-factor must be above 1, got %g", c.RaiseFactor)}
			}
			kube, dyn, err := clients()
			if err != nil {
				return err
			}
			c.Version = Version
			if c.Identity == "" {
				c.Identity, _ = os.Hostname()
			}
			return operator.Run(cmd.Context(), c, kube, dyn)
		},
	}
	f := cmd.Flags()
	f.StringVar(&c.AgentNamespace, "agent-namespace", env("POD_NAMESPACE", "default"), "namespace of the agent pods")
	f.StringVar(&c.AgentSelector, "agent-selector", "app.kubernetes.io/component=agent", "label selector of the agent pods")
	f.IntVar(&c.AgentPort, "agent-port", 9810, "agent HTTP port")
	f.StringVar(&c.Listen, "listen", ":9811", "address for /metrics and /healthz")
	f.DurationVar(&c.Interval, "interval", 30*time.Second, "how often to collect and reconcile")
	f.DurationVar(&c.Window, "window", 10*time.Minute, "how much history a judgement uses")
	f.Float64Var(&c.Threshold, "threshold", 0.05, "share of runnable CFS periods throttled (0..1) at which a CPU limit counts as hurting")
	f.Float64Var(&c.RaiseFactor, "raise-factor", 1.5, "multiplier for limits.cpu on workloads annotated raise-cpu-limit, one step per hurting judgement")
	f.Uint64Var(&c.MinPeriods, "min-periods", 300, "runnable CFS periods (100 ms each) needed in the window before judging or acting")
	f.StringVar(&c.OTLPEndpoint, "otlp-endpoint", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "OTLP/HTTP endpoint to push metrics to (e.g. http://otel-collector:4318); empty disables")
	f.StringVar(&c.AlertmanagerURL, "alertmanager-url", os.Getenv("ALERTMANAGER_URL"), "Alertmanager base URL for CPULimitThrottling alerts (e.g. http://alertmanager:9093); empty disables")
	f.StringSliceVar(&c.Namespaces, "namespaces", nil, "only watch these namespaces (comma-separated); default all")
	f.StringSliceVar(&c.ExcludeNamespaces, "exclude-namespaces", nil, "never watch these namespaces (comma-separated)")
	f.StringVar(&c.NamespaceSelector, "namespace-selector", "", "only watch namespaces whose labels match this selector (team=payments)")
	f.BoolVar(&c.LeaderElect, "leader-elect", false, "share a Lease with other replicas; only the holder reconciles")
	f.StringVar(&c.LeaseNamespace, "lease-namespace", env("POD_NAMESPACE", "default"), "namespace of the leader Lease")
	f.StringVar(&c.LeaseName, "lease-name", "unthrottle-operator", "name of the leader Lease")
	f.StringVar(&c.Identity, "identity", os.Getenv("POD_NAME"), "this replica's name in the Lease; default the hostname")
	return cmd
}
