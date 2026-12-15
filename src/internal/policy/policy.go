// Package policy turns the workloads unthrottle removed a CPU limit from into an admission policy (Kubernetes,
// Kyverno or Gatekeeper) that keeps the limit off, so a later deploy does not bring the throttling back.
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

// Name names every exported object; Gatekeeper's ConstraintTemplate takes the lowercase of its Kind instead.
const Name = "unthrottle-keep-cpu-limits-off"

// Formats Render accepts.
var Formats = []string{"vap", "kyverno", "gatekeeper"}

// Render prints the guard in one admission engine's format: a create or update that puts limits.cpu back on a
// container unthrottle fixed fails the check, and action (Deny, Warn or Audit) says what that does. Every
// format carries the same CEL: vap (ValidatingAdmissionPolicy and binding, Kubernetes 1.30+), kyverno
// (policies.kyverno.io/v1 ValidatingPolicy, Kyverno 1.20+) and gatekeeper (a K8sNativeValidation
// ConstraintTemplate and its Constraint, Gatekeeper 3.16+).
func Render(fixed []Fixed, action, format string) ([]byte, error) {
	removed := map[string][]string{}
	for _, f := range fixed {
		k := f.Kind + "/" + f.Namespace + "/" + f.Name
		removed[k] = append(removed[k], f.Container)
	}
	lit, err := json.Marshal(removed) // a JSON object of string lists is also a CEL map literal
	if err != nil {
		return nil, err
	}
	variables := []any{
		map[string]any{"name": "removed", "expression": string(lit)},
		// Gatekeeper's audit has no request; an object it audits always carries its namespace
		map[string]any{"name": "key", "expression": "object.kind + '/' + (has(object.metadata.namespace) && object.metadata.namespace != '' ? object.metadata.namespace : request.namespace) + '/' + object.metadata.name"},
		map[string]any{"name": "fixed", "expression": "variables.key in variables.removed ? variables.removed[variables.key] : []"},
		map[string]any{"name": "limited", "expression": "object.spec.template.spec.containers.filter(c, c.name in variables.fixed && has(c.resources) && has(c.resources.limits) && 'cpu' in c.resources.limits).map(c, c.name)"},
	}
	validations := []any{map[string]any{
		"expression":        "size(variables.limited) == 0",
		"messageExpression": "'unthrottle removed limits.cpu from ' + variables.limited.join(', ') + ' in ' + variables.key + ' because the limit throttled it; keep it unset (requests.cpu still applies)'",
		"reason":            "Forbidden",
	}}
	match := map[string]any{"resourceRules": []any{
		map[string]any{"apiGroups": []string{"apps"}, "apiVersions": []string{"v1"}, "operations": []string{"CREATE", "UPDATE"}, "resources": []string{"deployments", "statefulsets", "daemonsets"}},
		map[string]any{"apiGroups": []string{"batch"}, "apiVersions": []string{"v1"}, "operations": []string{"CREATE", "UPDATE"}, "resources": []string{"jobs"}},
	}}
	meta := map[string]any{"name": Name, "annotations": map[string]string{"unthrottle.quench-works.com/generated-by": "unthrottle policy"}}
	var docs []any
	switch format {
	case "vap":
		docs = []any{
			map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicy", "metadata": meta,
				"spec": map[string]any{"failurePolicy": "Fail", "matchConstraints": match, "variables": variables, "validations": validations}},
			map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicyBinding", "metadata": map[string]any{"name": Name},
				"spec": map[string]any{"policyName": Name, "validationActions": []string{action}}},
		}
	case "kyverno":
		docs = []any{map[string]any{"apiVersion": "policies.kyverno.io/v1", "kind": "ValidatingPolicy", "metadata": meta,
			"spec": map[string]any{"validationActions": []string{action}, "matchConstraints": match, "variables": variables, "validations": validations}}}
	case "gatekeeper":
		const kind = "UnthrottleKeepCPULimitsOff"
		enforcement := map[string]string{"Deny": "deny", "Warn": "warn", "Audit": "dryrun"}[action]
		docs = []any{
			map[string]any{"apiVersion": "templates.gatekeeper.sh/v1", "kind": "ConstraintTemplate",
				"metadata": map[string]any{"name": strings.ToLower(kind), "annotations": meta["annotations"]},
				"spec": map[string]any{
					"crd": map[string]any{"spec": map[string]any{"names": map[string]any{"kind": kind}}},
					"targets": []any{map[string]any{"target": "admission.k8s.gatekeeper.sh", "code": []any{map[string]any{
						"engine": "K8sNativeValidation", "source": map[string]any{"variables": variables, "validations": validations}}}}},
				}},
			map[string]any{"apiVersion": "constraints.gatekeeper.sh/v1beta1", "kind": kind, "metadata": map[string]any{"name": Name},
				"spec": map[string]any{"enforcementAction": enforcement, "match": map[string]any{"kinds": []any{
					map[string]any{"apiGroups": []string{"apps"}, "kinds": []string{"Deployment", "StatefulSet", "DaemonSet"}},
					map[string]any{"apiGroups": []string{"batch"}, "kinds": []string{"Job"}},
				}}}},
		}
	default:
		return nil, fmt.Errorf("unknown format %q (want %s)", format, strings.Join(Formats, ", "))
	}
	var out []byte
	for i, d := range docs {
		b, err := yaml.Marshal(d)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out = append(out, "---\n"...)
		}
		out = append(out, b...)
	}
	return out, nil
}
