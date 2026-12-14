package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/quenchworks/unthrottle/src/internal/policy"
)

var errPolicyAction = errors.New("--action must be Deny, Warn or Audit")

func policyCmd() *cobra.Command {
	var namespace, action string
	c := &cobra.Command{
		Use:   "policy",
		Short: "Print a ValidatingAdmissionPolicy that keeps removed CPU limits off",
		Long: "policy finds the containers whose limits.cpu unthrottle removed (the removed-cpu-limits annotation,\n" +
			"raise mode excluded) and prints a ValidatingAdmissionPolicy and binding that deny, warn about or audit\n" +
			"a limits.cpu coming back on them. Kubernetes 1.30 or newer; nothing else to install.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if action != "Deny" && action != "Warn" && action != "Audit" {
				return usageError{errPolicyAction}
			}
			_, dyn, err := clients()
			if err != nil {
				return err
			}
			fixed, err := policy.List(cmd.Context(), dyn, namespace)
			if err != nil {
				return err
			}
			if len(fixed) == 0 {
				return errors.New("no workload has had its CPU limit removed yet")
			}
			b, err := policy.Admission(fixed, action)
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(b)
			return err
		},
	}
	c.Flags().StringVarP(&namespace, "namespace", "n", "", "only this namespace (default all)")
	c.Flags().StringVar(&action, "action", "Warn", "Deny, Warn or Audit")
	return c
}
