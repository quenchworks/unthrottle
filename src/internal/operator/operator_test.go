package operator

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	v1 "github.com/quenchworks/unthrottle/src/api/v1alpha1"
)

func TestSummarize(t *testing.T) {
	o := &operator{cfg: Config{Window: 10 * time.Minute, Threshold: 0.05, MinPeriods: 300}}
	now := time.Now()
	ctrs := map[string]*series{
		// limited and throttled in 40% of 1000 periods: hurting
		"app": {request: 0.25, limit: 0.5, pods: map[string]bool{"a": true, "b": true},
			deltas: []delta{{at: now, periods: 600, throttled: 240, throttledUs: 3e6, usageUs: 30e6, someUs: 12e6, fullUs: 6e6, seconds: 60}, {at: now, periods: 400, throttled: 160, seconds: 60}}},
		// limited, throttled a lot, but too few periods to judge
		"sidecar": {limit: 0.1, pods: map[string]bool{"a": true}, deltas: []delta{{at: now, periods: 100, throttled: 90}}},
		// no limit at all
		"log": {request: 0.05, pods: map[string]bool{"a": true}, deltas: []delta{{at: now, periods: 2000}}},
	}
	st := o.summarize(workloadKey{"ns", "Deployment", "web"}, ctrs, o.cfg.Threshold)
	if st.Throttled != "90%" || st.Recommendation != "remove limits.cpu, keep requests.cpu: app" {
		t.Fatalf("workload summary wrong: %+v", st)
	}
	got := map[string]v1.ContainerStatus{}
	for _, c := range st.Containers {
		got[c.Name] = c
	}
	app := got["app"]
	if app.ThrottledRatio != 0.4 || app.Pods != 2 || app.ThrottledSeconds != 3 || app.UsageCores != 0.25 || !strings.HasPrefix(app.Recommendation, "throttled in 40%") {
		t.Fatalf("app: %+v", app)
	}
	// 3 s throttled over 400 throttled periods: each one stalled the container 7.5 ms on average
	if app.StallPerThrottledPeriodMs != 7.5 || !strings.Contains(app.Recommendation, "7.5 ms stall per throttled period") {
		t.Fatalf("app stall per period: %+v", app)
	}
	// UsageCores is already a per-pod average; the gauge once divided it by the pod count a second time
	seen := map[string]bool{}
	for _, pt := range containerPoints(workloadKey{"ns", "Deployment", "web"}, app, 0.3, o.hurting(app, 0.3)) {
		seen[pt.Name] = true
		switch {
		case pt.Name == "unthrottle_workload_cpu_usage_cores" && pt.Value != 0.25:
			t.Fatalf("per-pod usage gauge = %v, want 0.25", pt.Value)
		// the alert rule reads these two: the threshold judged at and the verdict, 40% throttled against 30%
		case pt.Name == "unthrottle_workload_threshold_ratio" && pt.Value != 0.3,
			pt.Name == "unthrottle_workload_throttling" && pt.Value != 1:
			t.Fatalf("%s = %v", pt.Name, pt.Value)
		}
	}
	if !seen["unthrottle_workload_threshold_ratio"] || !seen["unthrottle_workload_throttling"] {
		t.Fatalf("judgement gauges missing: %v", seen)
	}
	for _, pt := range containerPoints(workloadKey{"ns", "Deployment", "web"}, app, 0.5, o.hurting(app, 0.5)) {
		if pt.Name == "unthrottle_workload_throttling" && pt.Value != 0 {
			t.Fatalf("40%% throttled against a 50%% threshold judged as throttling")
		}
	}
	// 12 s of some-pressure over 120 pod-seconds: a task waited for CPU 10% of the time
	if app.CPUPressureSome != 0.1 || app.CPUPressureFull != 0.05 {
		t.Fatalf("app cpu pressure: %+v", app)
	}
	if got["log"].StallPerThrottledPeriodMs != 0 {
		t.Fatalf("no throttled periods means no stall: %+v", got["log"])
	}
	if got["sidecar"].Recommendation != "collecting" || o.hurting(got["sidecar"], o.cfg.Threshold) {
		t.Fatalf("sidecar should still be collecting: %+v", got["sidecar"])
	}
	if got["log"].Recommendation != "no CPU limit" {
		t.Fatalf("log: %+v", got["log"])
	}
	if r := o.recommend(v1.ContainerStatus{LimitCores: 1, Periods: 500, ThrottledRatio: 0.5}, o.cfg.Threshold); !strings.HasSuffix(r, "and set requests.cpu") {
		t.Fatalf("a limit without a request should say to set one: %q", r)
	}
}

func TestTrim(t *testing.T) {
	now := time.Now()
	ds := []delta{{at: now.Add(-20 * time.Minute)}, {at: now.Add(-5 * time.Minute)}, {at: now}}
	if got := trim(ds, now.Add(-10*time.Minute)); len(got) != 2 {
		t.Fatalf("want 2 deltas inside the window, got %d", len(got))
	}
}

func TestWatched(t *testing.T) {
	o := &operator{cfg: Config{Namespaces: []string{"a", "b"}, ExcludeNamespaces: []string{"b"}}}
	if !o.watched("a") || o.watched("b") || o.watched("c") {
		t.Fatal("include list or exclude list ignored")
	}
	if all := (&operator{}); !all.watched("anything") {
		t.Fatal("empty include list must watch every namespace")
	}
}

func TestNamespaceSelector(t *testing.T) {
	kube := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "a", Labels: map[string]string{"unthrottle": "on"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "b"}},
	)
	o := &operator{cfg: Config{NamespaceSelector: "unthrottle=on"}, kube: kube}
	if err := o.selectNamespaces(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !o.watched("a") || o.watched("b") {
		t.Fatal("namespace selector ignored")
	}
}
