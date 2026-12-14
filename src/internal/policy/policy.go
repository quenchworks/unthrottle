// Package policy turns the workloads unthrottle removed a CPU limit from into a ValidatingAdmissionPolicy that
// keeps the limit off, so a later deploy does not bring the throttling back.
package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	v1 "github.com/quenchworks/unthrottle/src/api/v1alpha1"
)

// Fixed is one container whose limits.cpu unthrottle removed.
type Fixed struct {
	Kind, Namespace, Name, Container string
}

var kinds = []struct {
	kind string
	gvr  schema.GroupVersionResource
}{
	{"Deployment", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}},
	{"StatefulSet", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}},
	{"DaemonSet", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}},
	{"Job", schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}},
}

// List finds the containers whose limit was removed: the removed-cpu-limits annotation names them, and a
// workload in raise mode is left out because it keeps a (raised) limit.
func List(ctx context.Context, dyn dynamic.Interface, namespace string) ([]Fixed, error) {
	var out []Fixed
	for _, k := range kinds {
		l, err := dyn.Resource(k.gvr).Namespace(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", k.gvr.Resource, err)
		}
		for _, o := range l.Items {
			ann := o.GetAnnotations()
			if ann[v1.RaiseCPULimitAnnotation] == "true" || ann[v1.RemovedCPULimitsAnnotation] == "" {
				continue
			}
			var kept map[string]string
			if err := json.Unmarshal([]byte(ann[v1.RemovedCPULimitsAnnotation]), &kept); err != nil {
				continue
			}
			for c := range kept {
				out = append(out, Fixed{k.kind, o.GetNamespace(), o.GetName(), c})
			}
		}
	}
	slices.SortFunc(out, func(a, b Fixed) int {
		return strings.Compare(a.Kind+"/"+a.Namespace+"/"+a.Name+"/"+a.Container, b.Kind+"/"+b.Namespace+"/"+b.Name+"/"+b.Container)
	})
	return out, nil
}

// Name is the ValidatingAdmissionPolicy and its binding.
const Name = "unthrottle-keep-cpu-limits-off"

// Admission renders a ValidatingAdmissionPolicy and its binding: a create or update that puts limits.cpu back on
// a container unthrottle fixed fails the check, and action (Deny, Warn or Audit) says what that does.
func Admission(fixed []Fixed, action string) ([]byte, error) {
	removed := map[string][]string{}
	for _, f := range fixed {
		k := f.Kind + "/" + f.Namespace + "/" + f.Name
		removed[k] = append(removed[k], f.Container)
	}
	lit, err := json.Marshal(removed) // a JSON object of string lists is also a CEL map literal
	if err != nil {
		return nil, err
	}
	policy, err := yaml.Marshal(map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1",
		"kind":       "ValidatingAdmissionPolicy",
		"metadata":   map[string]any{"name": Name, "annotations": map[string]string{"unthrottle.quench-works.com/generated-by": "unthrottle policy"}},
		"spec": map[string]any{
			"failurePolicy": "Fail",
			"matchConstraints": map[string]any{"resourceRules": []any{
				map[string]any{"apiGroups": []string{"apps"}, "apiVersions": []string{"v1"}, "operations": []string{"CREATE", "UPDATE"}, "resources": []string{"deployments", "statefulsets", "daemonsets"}},
				map[string]any{"apiGroups": []string{"batch"}, "apiVersions": []string{"v1"}, "operations": []string{"CREATE", "UPDATE"}, "resources": []string{"jobs"}},
			}},
			"variables": []any{
				map[string]any{"name": "removed", "expression": string(lit)},
				map[string]any{"name": "key", "expression": "object.kind + '/' + request.namespace + '/' + object.metadata.name"},
				map[string]any{"name": "fixed", "expression": "variables.key in variables.removed ? variables.removed[variables.key] : []"},
				map[string]any{"name": "limited", "expression": "object.spec.template.spec.containers.filter(c, c.name in variables.fixed && has(c.resources) && has(c.resources.limits) && 'cpu' in c.resources.limits).map(c, c.name)"},
			},
			"validations": []any{map[string]any{
				"expression":        "size(variables.limited) == 0",
				"messageExpression": "'unthrottle removed limits.cpu from ' + variables.limited.join(', ') + ' in ' + variables.key + ' because the limit throttled it; keep it unset (requests.cpu still applies)'",
				"reason":            "Forbidden",
			}},
		},
	})
	if err != nil {
		return nil, err
	}
	binding, err := yaml.Marshal(map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1",
		"kind":       "ValidatingAdmissionPolicyBinding",
		"metadata":   map[string]any{"name": Name},
		"spec":       map[string]any{"policyName": Name, "validationActions": []string{action}},
	})
	if err != nil {
		return nil, err
	}
	return append(append(policy, "---\n"...), binding...), nil
}
