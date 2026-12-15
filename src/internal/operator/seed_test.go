package operator

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	v1 "github.com/quenchworks/unthrottle/src/api/v1alpha1"
)

func throttleReport(name string, st v1.ThrottleReportStatus) *unstructured.Unstructured {
	b, _ := json.Marshal(st)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": v1.GroupVersion.String(), "kind": "ThrottleReport",
		"metadata": map[string]any{"name": name, "namespace": "ns"},
		"status":   m,
	}}
}

// A fresh report seeds the window with the numbers it holds; a stale one, or one written right after an action,
// does not.
func TestSeed(t *testing.T) {
	now := time.Now().UTC()
	ctr := v1.ContainerStatus{Name: "app", Pods: 2, LimitCores: 0.5, Periods: 1000, ThrottledPeriods: 400, ThrottledSeconds: 8, UsageCores: 0.45}
	fresh := v1.ThrottleReportStatus{Workload: v1.WorkloadRef{Kind: "Deployment", Name: "web"}, Updated: now.Add(-2 * time.Minute).Format(time.RFC3339), Containers: []v1.ContainerStatus{ctr}}
	stale := fresh
	stale.Workload.Name, stale.Updated = "old", now.Add(-20*time.Minute).Format(time.RFC3339)
	acted := fresh
	acted.Workload.Name, acted.LastAction = "acted", &v1.Action{Time: now.Add(-3 * time.Minute).Format(time.RFC3339), Message: "raised limits.cpu on app (500m to 750m)"}

	gvr := v1.ThrottleReportResource
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "ThrottleReportList"},
		throttleReport("deployment-web", fresh), throttleReport("deployment-old", stale), throttleReport("deployment-acted", acted))
	o := &operator{cfg: Config{Window: 10 * time.Minute, Threshold: 0.05, MinPeriods: 100}, dyn: dyn, windows: map[workloadKey]map[string]*series{}}
	if err := o.seed(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(o.windows) != 1 {
		t.Fatalf("seeded %d workloads, want 1: %v", len(o.windows), o.windows)
	}
	wk := workloadKey{"ns", "Deployment", "web"}
	got := o.summarize(wk, o.windows[wk], o.cfg.Threshold).Containers[0]
	if got.Periods != 1000 || got.ThrottledPeriods != 400 || got.ThrottledRatio != 0.4 || got.ThrottledSeconds != 8 || got.LimitCores != 0.5 {
		t.Fatalf("seeded %+v", got)
	}
	if d := got.UsageCores - 0.45; d > 1e-6 || d < -1e-6 {
		t.Fatalf("usage %v, want 0.45", got.UsageCores)
	}
	if !o.hurting(got, o.cfg.Threshold) {
		t.Fatal("a seeded window above threshold should be judged at once")
	}
}

// A workload deleted while its pods drain out of the window gets no new report: nothing would own it.
func TestNoReportForDeletedWorkload(t *testing.T) {
	gvrs := map[schema.GroupVersionResource]string{v1.ThrottleReportResource: "ThrottleReportList", workloadGVR["Deployment"]: "DeploymentList"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), gvrs, deployment(false))
	o := &operator{dyn: dyn, removed: map[workloadKey]bool{}}
	for _, name := range []string{"gone", "web"} {
		if err := o.writeReport(context.Background(), workloadKey{"ns", "Deployment", name}, v1.ThrottleReportStatus{}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := dyn.Resource(v1.ThrottleReportResource).Namespace("ns").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].GetName() != "deployment-web" || len(list.Items[0].GetOwnerReferences()) != 1 {
		t.Fatalf("reports: %+v", list.Items)
	}
}
