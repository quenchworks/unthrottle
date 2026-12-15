package operator

import (
	"context"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	v1 "github.com/quenchworks/unthrottle/src/api/v1alpha1"
)

func deployment(annotated bool) *unstructured.Unstructured {
	d := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "web", "namespace": "ns"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
			map[string]any{"name": "app", "resources": map[string]any{"limits": map[string]any{"cpu": "500m"}}},
		}}}},
	}}
	if annotated {
		d.SetAnnotations(map[string]string{v1.RemoveCPULimitAnnotation: "true"})
	}
	return d
}

// Without the annotation the workload is untouched and the patch comes back as a proposal; with it the same
// patch is applied.
func TestRemediate(t *testing.T) {
	wk := workloadKey{Namespace: "ns", Kind: "Deployment", Name: "web"}
	st := v1.ThrottleReportStatus{Containers: []v1.ContainerStatus{{Name: "app", LimitCores: 0.5, Periods: 1000, ThrottledRatio: 0.5}}}
	for _, annotated := range []bool{false, true} {
		dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), deployment(annotated))
		o := &operator{cfg: Config{Threshold: 0.05, MinPeriods: 100}, dyn: dyn, removed: map[workloadKey]bool{}}
		msg, proposed, err := o.remediate(context.Background(), wk, st)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := dyn.Resource(workloadGVR["Deployment"]).Namespace("ns").Get(context.Background(), "web", metav1.GetOptions{})
		ctr := got.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
		_, limited, _ := unstructured.NestedString(ctr, "resources", "limits", "cpu")
		req, _, _ := unstructured.NestedString(ctr, "resources", "requests", "cpu")
		if !annotated {
			if msg != "" || !limited || !strings.Contains(proposed, `"op":"remove","path":"/spec/template/spec/containers/0/resources/limits/cpu"`) {
				t.Fatalf("dry run: msg=%q limited=%v proposed=%s", msg, limited, proposed)
			}
			continue
		}
		if proposed != "" || limited || req != "500m" || !strings.HasPrefix(msg, "removed limits.cpu from app") {
			t.Fatalf("opted in: msg=%q proposed=%q limited=%v request=%q", msg, proposed, limited, req)
		}
	}
}

// An excluded container keeps its limit, from the workload's own annotation or its namespace's, while the
// other hurting container loses it.
func TestRemediateExcludesContainers(t *testing.T) {
	wk := workloadKey{Namespace: "ns", Kind: "Deployment", Name: "web"}
	st := v1.ThrottleReportStatus{Containers: []v1.ContainerStatus{
		{Name: "app", LimitCores: 0.5, Periods: 1000, ThrottledRatio: 0.5},
		{Name: "istio-proxy", LimitCores: 0.5, Periods: 1000, ThrottledRatio: 0.5},
	}}
	for _, onNamespace := range []bool{false, true} {
		d := deployment(true)
		ctrs, _, _ := unstructured.NestedSlice(d.Object, "spec", "template", "spec", "containers")
		ctrs = append(ctrs, map[string]any{"name": "istio-proxy", "resources": map[string]any{"limits": map[string]any{"cpu": "500m"}}})
		_ = unstructured.SetNestedSlice(d.Object, ctrs, "spec", "template", "spec", "containers")
		ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "ns"}}}
		if onNamespace {
			ns.SetAnnotations(map[string]string{v1.ExcludeContainersAnnotation: "linkerd-proxy, istio-proxy"})
		} else {
			d.SetAnnotations(map[string]string{v1.RemoveCPULimitAnnotation: "true", v1.ExcludeContainersAnnotation: "istio-proxy"})
		}
		dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), d, ns)
		o := &operator{cfg: Config{Threshold: 0.05, MinPeriods: 100}, dyn: dyn, removed: map[workloadKey]bool{}}
		msg, _, err := o.remediate(context.Background(), wk, st)
		if err != nil || msg != "removed limits.cpu from app (limit 500m)" {
			t.Fatalf("namespace=%v: msg=%q err=%v", onNamespace, msg, err)
		}
		got, _ := dyn.Resource(workloadGVR["Deployment"]).Namespace("ns").Get(context.Background(), "web", metav1.GetOptions{})
		ctrs, _, _ = unstructured.NestedSlice(got.Object, "spec", "template", "spec", "containers")
		if lim, _, _ := unstructured.NestedString(ctrs[1].(map[string]any), "resources", "limits", "cpu"); lim != "500m" {
			t.Fatalf("namespace=%v: istio-proxy lost its limit: %q", onNamespace, lim)
		}
	}
}

// Remediation records the removed limit; restore=true puts it back and drops the opt-in, so the next
// throttled interval does not take it away again.
func TestRestore(t *testing.T) {
	wk := workloadKey{Namespace: "ns", Kind: "Deployment", Name: "web"}
	st := v1.ThrottleReportStatus{Containers: []v1.ContainerStatus{{Name: "app", LimitCores: 0.5, Periods: 1000, ThrottledRatio: 0.5}}}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), deployment(true))
	o := &operator{cfg: Config{Threshold: 0.05, MinPeriods: 100}, dyn: dyn, removed: map[workloadKey]bool{}}
	if _, _, err := o.remediate(context.Background(), wk, st); err != nil {
		t.Fatal(err)
	}
	if msg, err := o.restore(context.Background(), wk); err != nil || msg != "" {
		t.Fatalf("restore without the annotation: %q %v", msg, err)
	}
	rc := dyn.Resource(workloadGVR["Deployment"]).Namespace("ns")
	d, _ := rc.Get(context.Background(), "web", metav1.GetOptions{})
	a := d.GetAnnotations()
	a[v1.RestoreAnnotation] = "true"
	d.SetAnnotations(a)
	if _, err := rc.Update(context.Background(), d, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	msg, err := o.restore(context.Background(), wk)
	if err != nil || msg != "restored limits.cpu on app (500m)" {
		t.Fatalf("restore: %q %v", msg, err)
	}
	d, _ = rc.Get(context.Background(), "web", metav1.GetOptions{})
	ctr := d.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	if lim, _, _ := unstructured.NestedString(ctr, "resources", "limits", "cpu"); lim != "500m" {
		t.Fatalf("limit not back: %q", lim)
	}
	if len(d.GetAnnotations()) != 0 || o.removed[wk] {
		t.Fatalf("annotations left: %v, still tracked: %v", d.GetAnnotations(), o.removed[wk])
	}
}

// A Guaranteed pod with whole-core CPU limits can be pinned by the static CPU Manager and would lose that
// without the limit, so remediation refuses and says why. A fractional limit is never pinned.
func TestRemediateGuaranteed(t *testing.T) {
	d := deployment(true)
	ctrs, _, _ := unstructured.NestedSlice(d.Object, "spec", "template", "spec", "containers")
	ctrs[0].(map[string]any)["resources"] = map[string]any{
		"limits":   map[string]any{"cpu": "2", "memory": "1Gi"},
		"requests": map[string]any{"cpu": "2000m", "memory": "1Gi"},
	}
	_ = unstructured.SetNestedSlice(d.Object, ctrs, "spec", "template", "spec", "containers")
	o := &operator{cfg: Config{Threshold: 0.05, MinPeriods: 100}, dyn: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), d), removed: map[workloadKey]bool{}}
	st := v1.ThrottleReportStatus{Containers: []v1.ContainerStatus{{Name: "app", LimitCores: 2, Periods: 1000, ThrottledRatio: 0.5}}}
	msg, proposed, err := o.remediate(context.Background(), workloadKey{Namespace: "ns", Kind: "Deployment", Name: "web"}, st)
	if !errors.Is(err, errGuaranteed) || msg != "" || proposed != "" {
		t.Fatalf("msg=%q proposed=%q err=%v", msg, proposed, err)
	}
}

func TestPinnable(t *testing.T) {
	ctr := func(cpu string) any {
		return map[string]any{"resources": map[string]any{"limits": map[string]any{"cpu": cpu, "memory": "64Mi"}}}
	}
	if !pinnable([]any{ctr("2")}) || pinnable([]any{ctr("200m")}) || pinnable([]any{ctr("2"), ctr("1500m")}) {
		t.Fatal("whole-core Guaranteed pods only")
	}
}

// Two raises step 500m to 750m to 1130m, keep the request at the first limit, and leave 500m for restore.
func TestRemediateRaise(t *testing.T) {
	wk := workloadKey{Namespace: "ns", Kind: "Deployment", Name: "web"}
	st := v1.ThrottleReportStatus{Containers: []v1.ContainerStatus{{Name: "app", LimitCores: 0.5, Periods: 1000, ThrottledRatio: 0.5}}}
	d := deployment(false)
	d.SetAnnotations(map[string]string{v1.RaiseCPULimitAnnotation: "true"})
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), d)
	o := &operator{cfg: Config{Threshold: 0.05, MinPeriods: 100, RaiseFactor: 1.5}, dyn: dyn, removed: map[workloadKey]bool{}, windows: map[workloadKey]map[string]*series{wk: {}}}
	for _, want := range []string{"750m", "1130m"} {
		msg, proposed, err := o.remediate(context.Background(), wk, st)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := dyn.Resource(workloadGVR["Deployment"]).Namespace("ns").Get(context.Background(), "web", metav1.GetOptions{})
		ctr := got.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
		limit, _, _ := unstructured.NestedString(ctr, "resources", "limits", "cpu")
		req, _, _ := unstructured.NestedString(ctr, "resources", "requests", "cpu")
		kept := got.GetAnnotations()[v1.RemovedCPULimitsAnnotation]
		if proposed != "" || limit != want || req != "500m" || kept != `{"app":"500m"}` || !strings.HasPrefix(msg, "raised limits.cpu on app") || o.windows[wk] != nil {
			t.Fatalf("want %s: msg=%q proposed=%q limit=%q request=%q kept=%s", want, msg, proposed, limit, req, kept)
		}
	}
}

// max-cpu-limit stops the steps at the cap: 500m to 750m, then 1000m instead of 1130m, then nothing more while the
// container stays throttled. A cap that does not parse is an error, never an unbounded raise.
func TestRemediateRaiseCapped(t *testing.T) {
	wk := workloadKey{Namespace: "ns", Kind: "Deployment", Name: "web"}
	st := v1.ThrottleReportStatus{Containers: []v1.ContainerStatus{{Name: "app", LimitCores: 0.5, Periods: 1000, ThrottledRatio: 0.5}}}
	d := deployment(false)
	d.SetAnnotations(map[string]string{v1.RaiseCPULimitAnnotation: "true", v1.MaxCPULimitAnnotation: "1"})
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), d)
	o := &operator{cfg: Config{Threshold: 0.05, MinPeriods: 100, RaiseFactor: 1.5}, dyn: dyn, removed: map[workloadKey]bool{}, windows: map[workloadKey]map[string]*series{}}
	for _, step := range []struct{ limit, msg string }{
		{"750m", "raised limits.cpu on app (500m to 750m)"},
		{"1000m", "raised limits.cpu on app (750m to 1000m)"},
		{"1000m", ""},
	} {
		msg, _, err := o.remediate(context.Background(), wk, st)
		got, _ := dyn.Resource(workloadGVR["Deployment"]).Namespace("ns").Get(context.Background(), "web", metav1.GetOptions{})
		ctrs, _, _ := unstructured.NestedSlice(got.Object, "spec", "template", "spec", "containers")
		limit, _, _ := unstructured.NestedString(ctrs[0].(map[string]any), "resources", "limits", "cpu")
		if err != nil || limit != step.limit || msg != step.msg {
			t.Fatalf("want %s %q: limit=%q msg=%q err=%v", step.limit, step.msg, limit, msg, err)
		}
	}
	if _, err := raised("500m", 1.5, "lots"); err == nil {
		t.Fatal("an unparsable max-cpu-limit raised anyway")
	}
}

// A namespace annotated remove-cpu-limit opts in its workloads; a workload's own "false" opts it out, and restore
// writes that "false" so the namespace does not take the limit away again.
func TestNamespaceOptIn(t *testing.T) {
	ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{
		"name": "ns", "annotations": map[string]any{v1.RemoveCPULimitAnnotation: "true"}}}}
	wk := workloadKey{Namespace: "ns", Kind: "Deployment", Name: "web"}
	st := v1.ThrottleReportStatus{Containers: []v1.ContainerStatus{{Name: "app", LimitCores: 0.5, Periods: 1000, ThrottledRatio: 0.5}}}
	for _, optOut := range []bool{false, true} {
		d := deployment(false)
		if optOut {
			d.SetAnnotations(map[string]string{v1.RemoveCPULimitAnnotation: "false"})
		}
		dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), d, ns)
		o := &operator{cfg: Config{Threshold: 0.05, MinPeriods: 100}, dyn: dyn, removed: map[workloadKey]bool{}}
		msg, proposed, err := o.remediate(context.Background(), wk, st)
		if err != nil {
			t.Fatal(err)
		}
		if optOut != (msg == "" && proposed != "") || !optOut && !strings.HasPrefix(msg, "removed limits.cpu from app") {
			t.Fatalf("opt-out=%v: msg=%q proposed=%q", optOut, msg, proposed)
		}
		if optOut {
			continue
		}
		got, _ := dyn.Resource(workloadGVR["Deployment"]).Namespace("ns").Get(context.Background(), "web", metav1.GetOptions{})
		ann := got.GetAnnotations()
		ann[v1.RestoreAnnotation] = "true"
		got.SetAnnotations(ann)
		if _, err := dyn.Resource(workloadGVR["Deployment"]).Namespace("ns").Update(context.Background(), got, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		o.nsOptIn = nil
		if _, err := o.restore(context.Background(), wk); err != nil {
			t.Fatal(err)
		}
		got, _ = dyn.Resource(workloadGVR["Deployment"]).Namespace("ns").Get(context.Background(), "web", metav1.GetOptions{})
		if v := got.GetAnnotations()[v1.RemoveCPULimitAnnotation]; v != "false" {
			t.Fatalf("after restore under a namespace opt-in, remove-cpu-limit is %q, want false", v)
		}
		if msg, _, _ := o.remediate(context.Background(), wk, st); msg != "" {
			t.Fatalf("restored workload remediated again: %q", msg)
		}
	}
}

// A bare pod opted into raising gets its limit raised in place through the resize subresource, and restore puts
// the first limit back the same way.
func TestRaiseRunningPod(t *testing.T) {
	pod := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{
		"name": "batch", "namespace": "ns", "annotations": map[string]any{v1.RaiseCPULimitAnnotation: "true"}},
		"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "resources": map[string]any{
			"requests": map[string]any{"cpu": "100m"}, "limits": map[string]any{"cpu": "500m"}}}}},
		"status": map[string]any{"phase": "Running"}}}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), pod)
	o := &operator{cfg: Config{Threshold: 0.05, MinPeriods: 100, RaiseFactor: 1.5}, dyn: dyn, removed: map[workloadKey]bool{}}
	wk := workloadKey{Namespace: "ns", Kind: "Pod", Name: "batch"}
	st := v1.ThrottleReportStatus{Containers: []v1.ContainerStatus{{Name: "app", LimitCores: 0.5, Periods: 1000, ThrottledRatio: 0.5}}}
	msg, _, err := o.remediate(context.Background(), wk, st)
	if err != nil || !strings.Contains(msg, "app (500m to 750m)") {
		t.Fatalf("msg=%q err=%v", msg, err)
	}
	get := func() *unstructured.Unstructured {
		p, _ := dyn.Resource(workloadGVR["Pod"]).Namespace("ns").Get(context.Background(), "batch", metav1.GetOptions{})
		return p
	}
	limit := func(p *unstructured.Unstructured) string {
		c, _, _ := unstructured.NestedSlice(p.Object, "spec", "containers")
		v, _, _ := unstructured.NestedString(c[0].(map[string]any), "resources", "limits", "cpu")
		return v
	}
	p := get()
	if limit(p) != "750m" || p.GetAnnotations()[v1.RemovedCPULimitsAnnotation] != `{"app":"500m"}` {
		t.Fatalf("after raise: limit %s, annotations %v", limit(p), p.GetAnnotations())
	}
	ann := p.GetAnnotations()
	ann[v1.RestoreAnnotation] = "true"
	p.SetAnnotations(ann)
	if _, err := dyn.Resource(workloadGVR["Pod"]).Namespace("ns").Update(context.Background(), p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if msg, err := o.restore(context.Background(), wk); err != nil || !strings.Contains(msg, "750m to 500m") {
		t.Fatalf("restore msg=%q err=%v", msg, err)
	}
	p = get()
	if limit(p) != "500m" || len(p.GetAnnotations()) != 0 {
		t.Fatalf("after restore: limit %s, annotations %v", limit(p), p.GetAnnotations())
	}
}

// A workload's pod throttle-threshold beats its Namespace's, which beats --threshold; a value that is not a
// ratio in (0, 1] is skipped for the next one down.
func TestThreshold(t *testing.T) {
	ns := func(name, v string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{
			"name": name, "annotations": map[string]any{v1.ThresholdAnnotation: v}}}}
	}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), ns("batch", "0.5"), ns("bad", "2"), ns("pct", "10%"))
	o := &operator{cfg: Config{Threshold: 0.05, MinPeriods: 100}, dyn: dyn}
	wk := func(ns string) workloadKey { return workloadKey{ns, "Deployment", "web"} }
	o.podThreshold = map[workloadKey]string{wk("batch"): "0.02", {"batch", "Deployment", "junk"}: "x"}
	ctx := context.Background()
	c := v1.ContainerStatus{LimitCores: 1, Periods: 500, ThrottledRatio: 0.3}
	for _, tc := range []struct {
		wk   workloadKey
		want float64
		src  string
		hurt bool
	}{
		{wk("batch"), 0.02, "pod", true},
		{workloadKey{"batch", "Deployment", "junk"}, 0.5, "namespace", false},
		{workloadKey{"batch", "Deployment", "other"}, 0.5, "namespace", false},
		{wk("bad"), 0.05, "flag", true}, {wk("pct"), 0.05, "flag", true}, {wk("none"), 0.05, "flag", true},
	} {
		thr, src := o.threshold(ctx, tc.wk)
		if thr != tc.want || src != tc.src || o.hurting(c, thr) != tc.hurt {
			t.Errorf("%v: threshold %v from %s hurting %v, want %v from %s %v", tc.wk, thr, src, o.hurting(c, thr), tc.want, tc.src, tc.hurt)
		}
	}
}
