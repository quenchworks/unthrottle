// Package operator collects every agent's report, turns the cumulative cgroup counters into throttling over a
// sliding window per workload, keeps one ThrottleReport per workload, and removes limits.cpu from workloads
// that opt in with the remove-cpu-limit annotation.
package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"

	v1 "github.com/quenchworks/unthrottle/src/api/v1alpha1"
	"github.com/quenchworks/unthrottle/src/internal/report"
	"github.com/quenchworks/unthrottle/src/internal/telemetry"
)

var namespaceGVR = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}

var workloadGVR = map[string]schema.GroupVersionResource{
	"Deployment":  {Group: "apps", Version: "v1", Resource: "deployments"},
	"StatefulSet": {Group: "apps", Version: "v1", Resource: "statefulsets"},
	"DaemonSet":   {Group: "apps", Version: "v1", Resource: "daemonsets"},
	"Job":         {Group: "batch", Version: "v1", Resource: "jobs"},
	"Pod":         {Group: "", Version: "v1", Resource: "pods"},
}

// errGuaranteed stops remediation of a pod the static CPU Manager can pin; its text goes into the recommendation.
var errGuaranteed = errors.New("Guaranteed QoS with whole-core CPU: without limits.cpu the pods turn Burstable and lose static CPU Manager pinning; lower requests.cpu or keep the limit")

var vpaGVR = schema.GroupVersionResource{Group: "autoscaling.k8s.io", Version: "v1", Resource: "verticalpodautoscalers"}

type Config struct {
	AgentNamespace string
	AgentSelector  string
	AgentPort      int
	Listen         string
	Interval       time.Duration
	Window         time.Duration
	// Threshold is the share of runnable CFS periods that were throttled, 0..1, at which a CPU limit counts as
	// hurting the workload.
	Threshold float64
	// MinPeriods is how many runnable periods the window needs before the operator judges or acts.
	MinPeriods uint64
	// RaiseFactor multiplies limits.cpu on workloads opted into raising, once per judgement that finds them hurting.
	RaiseFactor float64
	// OTLPEndpoint, when set, receives the per-workload metrics over OTLP/HTTP (http://otel-collector:4318).
	OTLPEndpoint string
	// AlertmanagerURL, when set, receives a CPULimitThrottling alert per hurting container (http://alertmanager:9093).
	AlertmanagerURL string
	// Namespaces limits the operator to these namespaces; empty means all. ExcludeNamespaces wins over it.
	Namespaces        []string
	ExcludeNamespaces []string
	// NamespaceSelector, a label selector, further limits the operator to namespaces whose labels match it.
	NamespaceSelector string
	Version           string
	// LeaderElect makes replicas share one Lease (LeaseNamespace/LeaseName); only the holder reconciles. Identity
	// names this replica in the Lease, normally the pod name.
	LeaderElect    bool
	LeaseNamespace string
	LeaseName      string
	Identity       string
}

type workloadKey struct{ Namespace, Kind, Name string }

type delta struct {
	at                              time.Time
	periods, throttled, throttledUs uint64
	usageUs, someUs, fullUs         uint64
	seconds                         float64
}

type series struct {
	request, limit float64
	pods           map[string]bool
	deltas         []delta
}

type operator struct {
	cfg  Config
	kube kubernetes.Interface
	dyn  dynamic.Interface
	http *http.Client

	prev    map[string]report.Container // podUID/containerID -> last sample
	prevAt  map[string]time.Time
	windows map[workloadKey]map[string]*series // container name -> series
	rsOwner map[string]string                  // namespace/replicaset -> deployment ("" for a bare ReplicaSet)

	start     time.Time
	throttled map[workloadKey]bool // last judgement, so Events fire on change and not every interval

	mu      sync.RWMutex
	metrics []telemetry.Point

	// selected holds the namespaces NamespaceSelector matched at the start of this reconcile.
	selected map[string]bool
	// nsOptIn caches each namespace's opt-in annotations for one reconcile.
	nsOptIn map[string]map[string]string
	// podThreshold holds each workload's pod throttle-threshold annotation, rebuilt every reconcile from the reports.
	podThreshold map[workloadKey]string
	// removed holds the workloads whose limits the operator removed, the only ones restore has to check.
	removed map[workloadKey]bool
}

// Run serves /metrics and /healthz and reconciles every Interval until ctx ends. With LeaderElect it reconciles
// only while it holds the Lease; a replica that loses it returns an error so the pod restarts with an empty
// window instead of acting on numbers another replica has moved past.
func Run(ctx context.Context, cfg Config, kube kubernetes.Interface, dyn dynamic.Interface) error {
	if cfg.NamespaceSelector != "" {
		if _, err := labels.Parse(cfg.NamespaceSelector); err != nil {
			return fmt.Errorf("--namespace-selector: %w", err)
		}
	}
	o := &operator{
		cfg: cfg, kube: kube, dyn: dyn, http: &http.Client{Timeout: 5 * time.Second},
		prev: map[string]report.Container{}, prevAt: map[string]time.Time{},
		windows: map[workloadKey]map[string]*series{}, rsOwner: map[string]string{}, start: time.Now(), throttled: map[workloadKey]bool{}, removed: map[workloadKey]bool{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", o.serveMetrics)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	srv := &http.Server{Addr: cfg.Listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("metrics server", "err", err)
		}
	}()
	defer srv.Close()
	slog.Info("operator running", "agents", cfg.AgentNamespace+"/"+cfg.AgentSelector, "window", cfg.Window, "threshold", cfg.Threshold, "leaderElect", cfg.LeaderElect)
	if !cfg.LeaderElect {
		o.loop(ctx)
		return nil
	}
	var lost bool
	le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: &resourcelock.LeaseLock{
			LeaseMeta:  metav1.ObjectMeta{Namespace: cfg.LeaseNamespace, Name: cfg.LeaseName},
			Client:     kube.CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{Identity: cfg.Identity},
		},
		LeaseDuration:   15 * time.Second,
		RenewDeadline:   10 * time.Second,
		RetryPeriod:     2 * time.Second,
		ReleaseOnCancel: true,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(ctx context.Context) {
				slog.Info("leading", "lease", cfg.LeaseNamespace+"/"+cfg.LeaseName, "identity", cfg.Identity)
				o.loop(ctx)
			},
			OnStoppedLeading: func() { lost = ctx.Err() == nil },
		},
	})
	if err != nil {
		return fmt.Errorf("leader election: %w", err)
	}
	le.Run(ctx)
	if lost {
		return errors.New("lost the leader lease")
	}
	return nil
}

func (o *operator) loop(ctx context.Context) {
	if err := o.seed(ctx); err != nil {
		slog.Warn("seed window from ThrottleReports", "err", err)
	}
	t := time.NewTicker(o.cfg.Interval)
	defer t.Stop()
	for {
		if err := o.reconcile(ctx); err != nil {
			slog.Warn("reconcile", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// seed starts each workload's window from its ThrottleReport, so a restart or a new leader judges on the
// history the last one saw instead of waiting a whole window. Reports older than the window are skipped, and so
// are reports whose last action is inside it: their numbers predate the change.
func (o *operator) seed(ctx context.Context) error {
	if err := o.selectNamespaces(ctx); err != nil {
		return err
	}
	list, err := o.dyn.Resource(v1.ThrottleReportResource).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	now := time.Now()
	var seeded int
	for _, item := range list.Items {
		var st v1.ThrottleReportStatus
		raw, _, _ := unstructured.NestedMap(item.Object, "status")
		b, _ := json.Marshal(raw)
		if json.Unmarshal(b, &st) != nil || !o.watched(item.GetNamespace()) {
			continue
		}
		at, err := time.Parse(time.RFC3339, st.Updated)
		if err != nil || now.Sub(at) >= o.cfg.Window {
			continue
		}
		if st.LastAction != nil {
			if acted, err := time.Parse(time.RFC3339, st.LastAction.Time); err == nil && now.Sub(acted) < o.cfg.Window {
				continue
			}
		}
		wk := workloadKey{item.GetNamespace(), st.Workload.Kind, st.Workload.Name}
		if o.windows[wk] != nil {
			continue
		}
		for _, c := range st.Containers {
			// ponytail: one delta per container ages out whole at updated+window, not sample by sample.
			secs := o.cfg.Window.Seconds() * float64(max(c.Pods, 1))
			o.add(wk, report.Container{Container: c.Name, RequestCores: c.RequestCores, LimitCores: c.LimitCores}, delta{
				at: at, periods: c.Periods, throttled: c.ThrottledPeriods, throttledUs: uint64(c.ThrottledSeconds * 1e6),
				usageUs: uint64(c.UsageCores * secs * 1e6), someUs: uint64(c.CPUPressureSome * secs * 1e6),
				fullUs: uint64(c.CPUPressureFull * secs * 1e6), seconds: secs,
			})
		}
		seeded++
	}
	slog.Info("seeded window", "workloads", seeded, "reports", len(list.Items))
	return nil
}

func (o *operator) reconcile(ctx context.Context) error {
	agents, err := o.kube.CoreV1().Pods(o.cfg.AgentNamespace).List(ctx, metav1.ListOptions{LabelSelector: o.cfg.AgentSelector})
	if err != nil {
		return fmt.Errorf("list agents: %w", err)
	}
	if err := o.selectNamespaces(ctx); err != nil {
		return err
	}
	o.nsOptIn = map[string]map[string]string{}
	o.podThreshold = map[workloadKey]string{}
	now := time.Now()
	seen := map[string]bool{}
	for _, r := range o.fetchAll(ctx, agents.Items) {
		for _, c := range r.Containers {
			if !o.watched(c.Namespace) {
				continue
			}
			key := c.PodUID + "/" + c.ContainerID
			seen[key] = true
			wk, err := o.workload(ctx, c)
			if err != nil {
				slog.Warn("resolve workload", "pod", c.Namespace+"/"+c.Pod, "err", err)
				continue
			}
			if c.Threshold != "" {
				o.podThreshold[wk] = c.Threshold // ponytail: last pod wins while a rollout changes the value
			}
			if pc, ok := o.prev[key]; ok && c.Periods >= pc.Periods && c.Throttled >= pc.Throttled {
				o.add(wk, c, delta{
					at: now, periods: c.Periods - pc.Periods, throttled: c.Throttled - pc.Throttled,
					throttledUs: c.ThrottledUsec - pc.ThrottledUsec, usageUs: c.UsageUsec - pc.UsageUsec,
					someUs: sub(c.PressureSomeUsec, pc.PressureSomeUsec), fullUs: sub(c.PressureFullUsec, pc.PressureFullUsec),
					seconds: r.Time.Sub(o.prevAt[key]).Seconds(),
				})
			} else {
				o.add(wk, c, delta{at: now}) // first sight: register the series, no rate yet
			}
			o.prev[key], o.prevAt[key] = c, r.Time
		}
	}
	for k := range o.prev {
		if !seen[k] {
			delete(o.prev, k)
			delete(o.prevAt, k)
		}
	}
	var pts []telemetry.Point
	var alerts []telemetry.Alert
	vpas := map[string][]unstructured.Unstructured{} // per namespace, listed at most once per reconcile
	for wk, ctrs := range o.windows {
		var keep bool
		for _, s := range ctrs {
			s.deltas = trim(s.deltas, now.Add(-o.cfg.Window))
			keep = keep || len(s.deltas) > 0
		}
		if !keep {
			delete(o.windows, wk)
			delete(o.throttled, wk)
			continue
		}
		thr, src := o.threshold(ctx, wk)
		st := o.summarize(wk, ctrs, thr)
		st.Threshold, st.ThresholdSource = thr, src
		var hurt []string
		for _, c := range st.Containers {
			if o.hurting(c, thr) {
				hurt = append(hurt, c.Name)
			}
		}
		if len(hurt) > 0 != o.throttled[wk] {
			o.throttled[wk] = len(hurt) > 0
			if len(hurt) > 0 {
				o.event(ctx, wk, corev1.EventTypeWarning, "CPUThrottled", fmt.Sprintf("%s: %s", strings.Join(hurt, ", "), st.Recommendation))
			}
		}
		if o.removed[wk] {
			if msg, err := o.restore(ctx, wk); err != nil {
				slog.Warn("restore", "workload", wk, "err", err)
			} else if msg != "" {
				st.LastAction = &v1.Action{Time: now.UTC().Format(time.RFC3339), Message: msg}
				slog.Info("restored", "workload", wk, "action", msg)
				o.event(ctx, wk, corev1.EventTypeNormal, "CPULimitRestored", msg)
				hurt = nil
			}
		}
		var vpa string
		if len(hurt) > 0 {
			vpa = o.vpaFor(ctx, wk, vpas)
		}
		if vpa != "" {
			st.Recommendation += "; VerticalPodAutoscaler " + vpa + " controls its CPU, limits.cpu left alone"
		} else {
			msg, proposed, err := o.remediate(ctx, wk, st)
			st.ProposedPatch = proposed
			if errors.Is(err, errGuaranteed) {
				st.Recommendation += "; " + err.Error()
			} else if apierrors.IsNotFound(err) {
				// deleted: its pods are still terminating or draining out of the window
				delete(o.windows, wk)
				delete(o.throttled, wk)
				continue
			} else if err != nil {
				slog.Warn("remediate", "workload", wk, "err", err)
			} else if msg != "" {
				st.LastAction = &v1.Action{Time: now.UTC().Format(time.RFC3339), Message: msg}
				slog.Info("remediated", "workload", wk, "action", msg)
				reason := "CPULimitRemoved"
				if strings.HasPrefix(msg, "raised") {
					reason = "CPULimitRaised"
				}
				o.event(ctx, wk, corev1.EventTypeNormal, reason, msg)
			}
		}
		if err := o.writeReport(ctx, wk, st); err != nil {
			slog.Warn("write report", "workload", wk, "err", err)
		}
		for _, c := range st.Containers {
			pts = append(pts, containerPoints(wk, c, thr, o.hurting(c, thr))...)
			if o.hurting(c, thr) {
				alerts = append(alerts, telemetry.Alert{
					Labels: map[string]string{"alertname": "CPULimitThrottling", "severity": "warning", "namespace": wk.Namespace,
						"workload_kind": wk.Kind, "workload": wk.Name, "container": c.Name},
					Annotations: map[string]string{
						"summary": fmt.Sprintf("%s/%s container %s is throttled by its CPU limit", wk.Kind, wk.Name, c.Name),
						"description": fmt.Sprintf("Throttled in %.0f%% of runnable CFS periods over %s (limit %g cores, request %g). Remove limits.cpu and keep requests.cpu, or annotate the workload %s=true to let unthrottle do it.",
							c.ThrottledRatio*100, o.cfg.Window, c.LimitCores, c.RequestCores, v1.RemoveCPULimitAnnotation),
					},
					StartsAt: now, EndsAt: now.Add(3 * o.cfg.Interval),
				})
			}
		}
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].Name < pts[j].Name })
	o.mu.Lock()
	o.metrics = pts
	o.mu.Unlock()
	if o.cfg.OTLPEndpoint != "" {
		if err := telemetry.OTLP(ctx, o.cfg.OTLPEndpoint, "unthrottle-operator", o.cfg.Version, o.start, pts); err != nil {
			slog.Warn("otlp push", "err", err)
		}
	}
	if o.cfg.AlertmanagerURL != "" {
		if err := telemetry.Alertmanager(ctx, o.cfg.AlertmanagerURL, alerts); err != nil {
			slog.Warn("alertmanager push", "err", err)
		}
	}
	return nil
}

// fetchAll pulls every running agent's report concurrently, at most 16 in flight, so one cycle takes about one
// round trip however many nodes there are. Failed agents are logged and left out.
func (o *operator) fetchAll(ctx context.Context, pods []corev1.Pod) []report.Node {
	out := make([]*report.Node, len(pods))
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i := range pods {
		p := &pods[i]
		if p.Status.Phase != corev1.PodRunning || p.Status.PodIP == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r, err := o.fetch(ctx, p.Status.PodIP)
			if err != nil {
				slog.Warn("agent report", "pod", p.Name, "err", err)
				return
			}
			out[i] = &r
		}()
	}
	wg.Wait()
	var rs []report.Node
	for _, r := range out {
		if r != nil {
			rs = append(rs, *r)
		}
	}
	return rs
}

func (o *operator) fetch(ctx context.Context, ip string) (report.Node, error) {
	var r report.Node
	u := "http://" + net.JoinHostPort(ip, strconv.Itoa(o.cfg.AgentPort)) + "/report"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return r, err
	}
	resp, err := o.http.Do(req)
	if err != nil {
		return r, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return r, fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	}
	return r, json.NewDecoder(resp.Body).Decode(&r)
}

// workload maps a container to the object that owns its pod: a ReplicaSet's Deployment, a StatefulSet,
// DaemonSet or Job, or the pod itself.
func (o *operator) workload(ctx context.Context, c report.Container) (workloadKey, error) {
	switch c.OwnerKind {
	case "":
		return workloadKey{c.Namespace, "Pod", c.Pod}, nil
	case "ReplicaSet":
		k := c.Namespace + "/" + c.OwnerName
		dep, ok := o.rsOwner[k]
		if !ok {
			rs, err := o.kube.AppsV1().ReplicaSets(c.Namespace).Get(ctx, c.OwnerName, metav1.GetOptions{})
			if err != nil {
				return workloadKey{}, err
			}
			if ref := metav1.GetControllerOf(rs); ref != nil && ref.Kind == "Deployment" {
				dep = ref.Name
			}
			o.rsOwner[k] = dep // ponytail: never evicted; one short string per ReplicaSet ever seen
		}
		if dep == "" {
			return workloadKey{c.Namespace, "ReplicaSet", c.OwnerName}, nil
		}
		return workloadKey{c.Namespace, "Deployment", dep}, nil
	default:
		return workloadKey{c.Namespace, c.OwnerKind, c.OwnerName}, nil
	}
}

func (o *operator) add(wk workloadKey, c report.Container, d delta) {
	ctrs := o.windows[wk]
	if ctrs == nil {
		ctrs = map[string]*series{}
		o.windows[wk] = ctrs
	}
	s := ctrs[c.Container]
	if s == nil {
		s = &series{pods: map[string]bool{}}
		ctrs[c.Container] = s
	}
	s.request, s.limit = c.RequestCores, c.LimitCores
	if c.Pod != "" {
		s.pods[c.Pod] = true
	}
	s.deltas = append(s.deltas, d)
}

// sub is a-b for counters that can reset (PSI on a kernel that toggled it); a reset counts as no change.
func sub(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}

func trim(ds []delta, cutoff time.Time) []delta {
	i := 0
	for i < len(ds) && ds[i].at.Before(cutoff) {
		i++
	}
	return ds[i:]
}

func (o *operator) summarize(wk workloadKey, ctrs map[string]*series, thr float64) v1.ThrottleReportStatus {
	st := v1.ThrottleReportStatus{Workload: v1.WorkloadRef{Kind: wk.Kind, Name: wk.Name}, Window: o.cfg.Window.String(), Updated: time.Now().UTC().Format(time.RFC3339)}
	names := make([]string, 0, len(ctrs))
	for n := range ctrs {
		names = append(names, n)
	}
	sort.Strings(names)
	var worst []string
	for _, n := range names {
		s := ctrs[n]
		cs := v1.ContainerStatus{Name: n, Pods: len(s.pods), RequestCores: s.request, LimitCores: s.limit}
		var secs float64
		var usage, some, full uint64
		for _, d := range s.deltas {
			cs.Periods += d.periods
			cs.ThrottledPeriods += d.throttled
			cs.ThrottledSeconds += float64(d.throttledUs) / 1e6
			usage += d.usageUs
			some += d.someUs
			full += d.fullUs
			secs += d.seconds
		}
		if cs.Periods > 0 {
			cs.ThrottledRatio = float64(cs.ThrottledPeriods) / float64(cs.Periods)
		}
		if cs.ThrottledPeriods > 0 {
			cs.StallPerThrottledPeriodMs = math.Round(cs.ThrottledSeconds*1e6/float64(cs.ThrottledPeriods)) / 1e3
		}
		if secs > 0 {
			cs.UsageCores = float64(usage) / 1e6 / secs
			cs.CPUPressureSome = float64(some) / 1e6 / secs
			cs.CPUPressureFull = float64(full) / 1e6 / secs
		}
		cs.Recommendation = o.recommend(cs, thr)
		if cs.ThrottledRatio > st.ThrottledRatio {
			st.ThrottledRatio = cs.ThrottledRatio
		}
		if o.hurting(cs, thr) {
			worst = append(worst, n)
		}
		st.Containers = append(st.Containers, cs)
	}
	st.Throttled = fmt.Sprintf("%.0f%%", st.ThrottledRatio*100)
	switch {
	case len(worst) > 0:
		st.Recommendation = "remove limits.cpu, keep requests.cpu: " + strings.Join(worst, ", ")
	case anyLimit(st.Containers):
		st.Recommendation = "CPU limit set, not throttling over the window"
	default:
		st.Recommendation = "no CPU limit"
	}
	return st
}

// containerPoints are the operator's gauges for one container: the measurement, the threshold it was judged at,
// and the judgement itself, so an alert rule on unthrottle_workload_throttling agrees with the operator.
func containerPoints(wk workloadKey, c v1.ContainerStatus, thr float64, hurting bool) []telemetry.Point {
	attrs := map[string]string{"namespace": wk.Namespace, "kind": wk.Kind, "name": wk.Name, "container": c.Name}
	judged := 0.0
	if hurting {
		judged = 1
	}
	return []telemetry.Point{
		{Name: "unthrottle_workload_threshold_ratio", Help: "Throttled share the container was judged at: its pods' or Namespace's throttle-threshold, else --threshold.", Value: thr, Attrs: attrs},
		{Name: "unthrottle_workload_throttling", Help: "1 when the operator judges the container throttled: a CPU limit, enough periods and a throttled share at or over its threshold.", Value: judged, Attrs: attrs},
		{Name: "unthrottle_workload_throttled_ratio", Help: "Share of runnable CFS periods throttled by the CPU limit over the window.", Value: c.ThrottledRatio, Attrs: attrs},
		{Name: "unthrottle_workload_throttled_seconds", Help: "Seconds throttled by the CPU limit over the window, all pods.", Value: c.ThrottledSeconds, Attrs: attrs},
		{Name: "unthrottle_workload_stall_per_throttled_period_seconds", Help: "Average time one throttled CFS period kept the container off the CPU over the window.", Value: c.StallPerThrottledPeriodMs / 1e3, Attrs: attrs},
		{Name: "unthrottle_workload_cpu_limit_cores", Help: "limits.cpu of the container in cores; 0 when unset.", Value: c.LimitCores, Attrs: attrs},
		{Name: "unthrottle_workload_cpu_pressure_some_ratio", Help: "Share of time a task of one pod waited for CPU over the window (PSI some); 0 with PSI off.", Value: c.CPUPressureSome, Attrs: attrs},
		{Name: "unthrottle_workload_cpu_usage_cores", Help: "Average CPU used per pod over the window, in cores.", Value: c.UsageCores, Attrs: attrs},
	}
}

func (o *operator) hurting(c v1.ContainerStatus, thr float64) bool {
	return c.LimitCores > 0 && c.Periods >= o.cfg.MinPeriods && c.ThrottledRatio >= thr
}

// threshold is the throttled share a workload is judged at, and where it came from: the ThresholdAnnotation on its
// pods (set through the pod template), else on its Namespace, else --threshold. A value that is not a ratio in
// (0, 1] is skipped.
func (o *operator) threshold(ctx context.Context, wk workloadKey) (float64, string) {
	if v := o.podThreshold[wk]; v != "" {
		if t, ok := ratio(v); ok {
			return t, "pod"
		}
		slog.Warn("ignoring workload threshold, want a ratio in (0, 1]", "workload", wk, "value", v)
	}
	if v, ok := o.namespaceOptIn(ctx, wk.Namespace)[v1.ThresholdAnnotation]; ok {
		if t, ok := ratio(v); ok {
			return t, "namespace"
		}
		slog.Warn("ignoring namespace threshold, want a ratio in (0, 1]", "namespace", wk.Namespace, "value", v)
	}
	return o.cfg.Threshold, "flag"
}

func ratio(v string) (float64, bool) {
	t, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	return t, err == nil && t > 0 && t <= 1
}

func (o *operator) recommend(c v1.ContainerStatus, thr float64) string {
	switch {
	case c.LimitCores == 0:
		return "no CPU limit"
	case c.Periods < o.cfg.MinPeriods:
		return "collecting"
	case c.ThrottledRatio >= thr:
		r := fmt.Sprintf("throttled in %.0f%% of CFS periods, %g ms stall per throttled period: remove limits.cpu", c.ThrottledRatio*100, c.StallPerThrottledPeriodMs)
		if c.RequestCores == 0 {
			r += " and set requests.cpu"
		}
		return r
	default:
		return "below threshold"
	}
}

func anyLimit(cs []v1.ContainerStatus) bool {
	for _, c := range cs {
		if c.LimitCores > 0 {
			return true
		}
	}
	return false
}

// remediate removes limits.cpu from hurting containers of an opted-in workload, or raises it by RaiseFactor
// when the workload opted into raising. When a container has no requests.cpu, the old limit moves into the
// request so the pod keeps the CPU it was scheduled with. A workload that has not opted in is left alone, and
// the removal patch it would get comes back as proposed instead.
func (o *operator) remediate(ctx context.Context, wk workloadKey, st v1.ThrottleReportStatus) (msg, proposed string, err error) {
	if _, ok := workloadGVR[wk.Kind]; !ok {
		return "", "", nil
	}
	thr, _ := o.threshold(ctx, wk)
	var hurting []string
	for _, c := range st.Containers {
		if o.hurting(c, thr) {
			hurting = append(hurting, c.Name)
		}
	}
	if len(hurting) == 0 {
		return "", "", nil
	}
	if wk.Kind == "Pod" || wk.Kind == "Job" {
		msg, err := o.raiseRunning(ctx, wk, hurting)
		return msg, "", err
	}
	obj, err := o.dyn.Resource(workloadGVR[wk.Kind]).Namespace(wk.Namespace).Get(ctx, wk.Name, metav1.GetOptions{})
	if err != nil {
		return "", "", err
	}
	ctrs, _, _ := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", "containers")
	if pinnable(ctrs) {
		return "", "", errGuaranteed
	}
	type op struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value,omitempty"`
	}
	ann := o.optIn(ctx, wk.Namespace, obj.GetAnnotations())
	raise := ann[v1.RemoveCPULimitAnnotation] != "true" && ann[v1.RaiseCPULimitAnnotation] == "true"
	excluded := excludedContainers(ann)
	var ops []op
	var done []string
	kept := map[string]any{}
	_ = json.Unmarshal([]byte(ann[v1.RemovedCPULimitsAnnotation]), &kept)
	for i, raw := range ctrs {
		c, _ := raw.(map[string]any)
		name, _ := c["name"].(string)
		if !contains(hurting, name) || contains(excluded, name) {
			continue
		}
		limit, ok, _ := unstructured.NestedFieldNoCopy(c, "resources", "limits", "cpu")
		if !ok {
			continue // already gone; old pods are still rolling out
		}
		var next string
		if raise {
			n, err := raised(fmt.Sprint(limit), o.cfg.RaiseFactor, ann[v1.MaxCPULimitAnnotation])
			if err != nil {
				return "", "", fmt.Errorf("%s: %w", name, err)
			}
			if n == "" {
				continue
			}
			next = n
		}
		base := fmt.Sprintf("/spec/template/spec/containers/%d/resources", i)
		ops = append(ops, op{Op: "test", Path: base + "/limits/cpu", Value: limit})
		if _, has, _ := unstructured.NestedFieldNoCopy(c, "resources", "requests", "cpu"); !has {
			if _, hasReq, _ := unstructured.NestedMap(c, "resources", "requests"); !hasReq {
				ops = append(ops, op{Op: "add", Path: base + "/requests", Value: map[string]any{}})
			}
			ops = append(ops, op{Op: "add", Path: base + "/requests/cpu", Value: limit})
		}
		if _, seen := kept[name]; !seen {
			kept[name] = limit // the original, which restore puts back after any number of raises
		}
		if !raise {
			ops = append(ops, op{Op: "remove", Path: base + "/limits/cpu"})
			done = append(done, fmt.Sprintf("%s (limit %v)", name, limit))
			continue
		}
		ops = append(ops, op{Op: "replace", Path: base + "/limits/cpu", Value: next})
		done = append(done, fmt.Sprintf("%s (%v to %s)", name, limit, next))
	}
	if len(ops) == 0 {
		return "", "", nil
	}
	b, _ := json.Marshal(kept)
	if obj.GetAnnotations() == nil {
		// opted in by its namespace, so the workload may carry no annotations at all
		ops = append(ops, op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
	}
	ops = append(ops, op{Op: "add", Path: annotationPath(v1.RemovedCPULimitsAnnotation), Value: string(b)})
	b, _ = json.Marshal(ops)
	if ann[v1.RemoveCPULimitAnnotation] != "true" && !raise {
		return "", string(b), nil
	}
	if _, err := o.dyn.Resource(workloadGVR[wk.Kind]).Namespace(wk.Namespace).Patch(ctx, wk.Name, types.JSONPatchType, b, metav1.PatchOptions{}); err != nil {
		return "", "", fmt.Errorf("patch %s/%s: %w", wk.Kind, wk.Name, err)
	}
	o.removed[wk] = true
	if raise {
		// judge the next step on pods at the new limit only.
		// ponytail: old pods still rolling out can report into the fresh window and cost one extra step.
		delete(o.windows, wk)
		return "raised limits.cpu on " + strings.Join(done, ", "), "", nil
	}
	return "removed limits.cpu from " + strings.Join(done, ", "), "", nil
}

// raised returns limit times factor in millicores, rounded up to 10m and capped at max when max is set. It returns
// "" when the limit is already at the cap.
func raised(limit string, factor float64, max string) (string, error) {
	q, err := resource.ParseQuantity(limit)
	if err != nil {
		return "", err
	}
	m := int64(math.Ceil(float64(q.MilliValue())*factor/10)) * 10
	if max != "" {
		c, err := resource.ParseQuantity(max)
		if err != nil {
			return "", fmt.Errorf("%s: %w", v1.MaxCPULimitAnnotation, err)
		}
		m = min(m, c.MilliValue())
	}
	if m <= q.MilliValue() {
		return "", nil
	}
	return fmt.Sprintf("%dm", m), nil
}

// restore puts back the limits remediate removed once the workload carries restore=true, and drops the opt-in
// and bookkeeping annotations with it.
func (o *operator) restore(ctx context.Context, wk workloadKey) (string, error) {
	rc := o.dyn.Resource(workloadGVR[wk.Kind]).Namespace(wk.Namespace)
	obj, err := rc.Get(ctx, wk.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		delete(o.removed, wk)
		return "", nil
	} else if err != nil {
		return "", err
	}
	ann := obj.GetAnnotations()
	if ann[v1.RestoreAnnotation] != "true" {
		return "", nil
	}
	var kept map[string]any
	_ = json.Unmarshal([]byte(ann[v1.RemovedCPULimitsAnnotation]), &kept)
	type op struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value,omitempty"`
	}
	var ops []op
	var done []string
	var ctrs []any
	if wk.Kind == "Pod" || wk.Kind == "Job" {
		done, err = o.resizeRunning(ctx, wk, func(name string, _ any) string { s, _ := kept[name].(string); return s })
		if err != nil {
			return "", err
		}
	} else {
		ctrs, _, _ = unstructured.NestedSlice(obj.Object, "spec", "template", "spec", "containers")
	}
	for i, raw := range ctrs {
		c, _ := raw.(map[string]any)
		name, _ := c["name"].(string)
		limit, ok := kept[name]
		if !ok {
			continue
		}
		base := fmt.Sprintf("/spec/template/spec/containers/%d/resources", i)
		if _, has, _ := unstructured.NestedMap(c, "resources", "limits"); has {
			ops = append(ops, op{Op: "add", Path: base + "/limits/cpu", Value: limit})
		} else {
			ops = append(ops, op{Op: "add", Path: base + "/limits", Value: map[string]any{"cpu": limit}})
		}
		done = append(done, fmt.Sprintf("%s (%v)", name, limit))
	}
	nsAnn := o.namespaceOptIn(ctx, wk.Namespace)
	for _, k := range []string{v1.RestoreAnnotation, v1.RemovedCPULimitsAnnotation, v1.RemoveCPULimitAnnotation, v1.RaiseCPULimitAnnotation} {
		if nsAnn[k] == "true" {
			// dropping the key would hand the workload back to its namespace's opt-in
			ops = append(ops, op{Op: "add", Path: annotationPath(k), Value: "false"})
		} else if _, ok := ann[k]; ok {
			ops = append(ops, op{Op: "remove", Path: annotationPath(k)})
		}
	}
	b, _ := json.Marshal(ops)
	if _, err := rc.Patch(ctx, wk.Name, types.JSONPatchType, b, metav1.PatchOptions{}); err != nil {
		return "", fmt.Errorf("patch %s/%s: %w", wk.Kind, wk.Name, err)
	}
	delete(o.removed, wk)
	if len(done) == 0 {
		return "restore: no recorded limit to put back, opt-in removed", nil
	}
	return "restored limits.cpu on " + strings.Join(done, ", "), nil
}

// raiseRunning raises limits.cpu by RaiseFactor on the running pods of a bare Pod or a Job opted into raising,
// through the pod resize subresource: neither can take a template change. Removal has no such path (resize never
// drops a limit or changes the QoS class), so a Pod or Job opted into removal only gets its report.
func (o *operator) raiseRunning(ctx context.Context, wk workloadKey, hurting []string) (string, error) {
	rc := o.dyn.Resource(workloadGVR[wk.Kind]).Namespace(wk.Namespace)
	obj, err := rc.Get(ctx, wk.Name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	ann := o.optIn(ctx, wk.Namespace, obj.GetAnnotations())
	if ann[v1.RemoveCPULimitAnnotation] == "true" || ann[v1.RaiseCPULimitAnnotation] != "true" {
		return "", nil
	}
	path := []string{"spec", "template", "spec", "containers"}
	if wk.Kind == "Pod" {
		path = []string{"spec", "containers"}
	}
	if ctrs, _, _ := unstructured.NestedSlice(obj.Object, path...); pinnable(ctrs) {
		return "", errGuaranteed
	}
	kept := map[string]any{}
	_ = json.Unmarshal([]byte(ann[v1.RemovedCPULimitsAnnotation]), &kept)
	excluded := excludedContainers(ann)
	done, err := o.resizeRunning(ctx, wk, func(name string, limit any) string {
		if !contains(hurting, name) || contains(excluded, name) {
			return ""
		}
		next, err := raised(fmt.Sprint(limit), o.cfg.RaiseFactor, ann[v1.MaxCPULimitAnnotation])
		if err != nil || next == "" {
			return ""
		}
		if _, seen := kept[name]; !seen {
			kept[name] = limit
		}
		return next
	})
	if err != nil || len(done) == 0 {
		return "", err
	}
	k, _ := json.Marshal(kept)
	b, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{v1.RemovedCPULimitsAnnotation: string(k)}}})
	if _, err := rc.Patch(ctx, wk.Name, types.MergePatchType, b, metav1.PatchOptions{}); err != nil {
		return "", fmt.Errorf("patch %s/%s: %w", wk.Kind, wk.Name, err)
	}
	o.removed[wk] = true
	delete(o.windows, wk)
	return "raised limits.cpu on running pods: " + strings.Join(done, ", "), nil
}

// resizeRunning sets limits.cpu on the running pods of a bare Pod or a Job through the resize subresource;
// to(container, current limit) names the new limit, or "" to leave that container alone.
func (o *operator) resizeRunning(ctx context.Context, wk workloadKey, to func(string, any) string) ([]string, error) {
	pc := o.dyn.Resource(workloadGVR["Pod"]).Namespace(wk.Namespace)
	var pods []unstructured.Unstructured
	if wk.Kind == "Pod" {
		p, err := pc.Get(ctx, wk.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		pods = []unstructured.Unstructured{*p}
	} else {
		l, err := pc.List(ctx, metav1.ListOptions{LabelSelector: "batch.kubernetes.io/job-name=" + wk.Name})
		if err != nil {
			return nil, err
		}
		pods = l.Items
	}
	type op struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}
	seen := map[string]bool{}
	var done []string
	for _, p := range pods {
		if phase, _, _ := unstructured.NestedString(p.Object, "status", "phase"); phase != "Running" {
			continue
		}
		ctrs, _, _ := unstructured.NestedSlice(p.Object, "spec", "containers")
		var ops []op
		for i, raw := range ctrs {
			c, _ := raw.(map[string]any)
			name, _ := c["name"].(string)
			limit, ok, _ := unstructured.NestedFieldNoCopy(c, "resources", "limits", "cpu")
			next := to(name, limit)
			if next == "" || next == fmt.Sprint(limit) {
				continue
			}
			if ok {
				ops = append(ops, op{"replace", fmt.Sprintf("/spec/containers/%d/resources/limits/cpu", i), next})
			} else {
				ops = append(ops, op{"add", fmt.Sprintf("/spec/containers/%d/resources/limits", i), map[string]any{"cpu": next}})
			}
			if !seen[name] {
				seen[name] = true
				done = append(done, fmt.Sprintf("%s (%v to %s)", name, limit, next))
			}
		}
		if len(ops) == 0 {
			continue
		}
		b, _ := json.Marshal(ops)
		if _, err := pc.Patch(ctx, p.GetName(), types.JSONPatchType, b, metav1.PatchOptions{}, "resize"); err != nil {
			return done, fmt.Errorf("resize pod %s: %w", p.GetName(), err)
		}
	}
	return done, nil
}

// optIn returns the workload's annotations with its namespace's remove-cpu-limit, raise-cpu-limit,
// exclude-containers and max-cpu-limit filled in where the workload does not set that key itself, so "false" on a workload opts it out of a namespace opt-in.
func (o *operator) optIn(ctx context.Context, ns string, ann map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range ann {
		out[k] = v
	}
	for k, v := range o.namespaceOptIn(ctx, ns) {
		if _, set := out[k]; !set {
			out[k] = v
		}
	}
	return out
}

func (o *operator) namespaceOptIn(ctx context.Context, ns string) map[string]string {
	if m, ok := o.nsOptIn[ns]; ok {
		return m
	}
	m := map[string]string{}
	if obj, err := o.dyn.Resource(namespaceGVR).Get(ctx, ns, metav1.GetOptions{}); err == nil {
		for _, k := range []string{v1.RemoveCPULimitAnnotation, v1.RaiseCPULimitAnnotation, v1.ExcludeContainersAnnotation, v1.MaxCPULimitAnnotation, v1.ThresholdAnnotation} {
			if v, ok := obj.GetAnnotations()[k]; ok {
				m[k] = v
			}
		}
	} else if !apierrors.IsNotFound(err) {
		slog.Warn("read namespace opt-in", "namespace", ns, "err", err)
	}
	if o.nsOptIn == nil {
		o.nsOptIn = map[string]map[string]string{}
	}
	o.nsOptIn[ns] = m
	return m
}

func excludedContainers(ann map[string]string) []string {
	return strings.FieldsFunc(ann[v1.ExcludeContainersAnnotation], func(r rune) bool { return r == ',' || r == ' ' })
}

// pinnable reports whether the static CPU Manager can give these pods exclusive CPUs: Guaranteed QoS (every
// container sets cpu and memory limits, and any request equals its limit; an unset request defaults to it) with
// whole-core CPU limits. ponytail: init containers are not checked.
func pinnable(ctrs []any) bool {
	if len(ctrs) == 0 {
		return false
	}
	for _, raw := range ctrs {
		c, _ := raw.(map[string]any)
		for _, r := range []string{"cpu", "memory"} {
			lim, ok, _ := unstructured.NestedFieldNoCopy(c, "resources", "limits", r)
			if !ok {
				return false
			}
			l, err := resource.ParseQuantity(fmt.Sprint(lim))
			if err != nil || r == "cpu" && l.MilliValue()%1000 != 0 {
				return false
			}
			if req, ok, _ := unstructured.NestedFieldNoCopy(c, "resources", "requests", r); ok {
				q, err := resource.ParseQuantity(fmt.Sprint(req))
				if err != nil || l.Cmp(q) != 0 {
					return false
				}
			}
		}
	}
	return true
}

// annotationPath is the JSON pointer to an annotation; "/" in the key is escaped as "~1".
func annotationPath(key string) string {
	return "/metadata/annotations/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
}

// vpaFor names the VerticalPodAutoscaler that updates wk's pods, or "" when none does. A VPA in Off or Initial
// mode only recommends, so it does not count. Without the VPA CRD, or without RBAC to list it, there is none.
// ponytail: a containerPolicy that excludes one container still counts for the whole workload.
func (o *operator) vpaFor(ctx context.Context, wk workloadKey, cache map[string][]unstructured.Unstructured) string {
	items, ok := cache[wk.Namespace]
	if !ok {
		if l, err := o.dyn.Resource(vpaGVR).Namespace(wk.Namespace).List(ctx, metav1.ListOptions{}); err == nil {
			items = l.Items
		} else if !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) {
			slog.Debug("list VerticalPodAutoscalers", "namespace", wk.Namespace, "err", err)
		}
		cache[wk.Namespace] = items
	}
	for _, v := range items {
		kind, _, _ := unstructured.NestedString(v.Object, "spec", "targetRef", "kind")
		name, _, _ := unstructured.NestedString(v.Object, "spec", "targetRef", "name")
		mode, _, _ := unstructured.NestedString(v.Object, "spec", "updatePolicy", "updateMode")
		if kind == wk.Kind && name == wk.Name && mode != "Off" && mode != "Initial" {
			return v.GetName()
		}
	}
	return ""
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func reportName(wk workloadKey) string {
	n := strings.ToLower(wk.Kind) + "-" + wk.Name
	if len(n) > 253 {
		n = n[:253]
	}
	return n
}

func (o *operator) writeReport(ctx context.Context, wk workloadKey, st v1.ThrottleReportStatus) error {
	rc := o.dyn.Resource(v1.ThrottleReportResource).Namespace(wk.Namespace)
	name := reportName(wk)
	cur, err := rc.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": v1.GroupVersion.String(),
			"kind":       "ThrottleReport",
			"metadata": map[string]any{
				"name": name, "namespace": wk.Namespace,
				"labels": map[string]any{v1.KindLabel: wk.Kind},
			},
		}}
		w, err := o.dyn.Resource(workloadGVR[wk.Kind]).Namespace(wk.Namespace).Get(ctx, wk.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil // an ownerless report for a deleted workload would never be cleaned up
		}
		if err == nil {
			// owned by the workload, so the report goes when the workload does
			obj.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: w.GetAPIVersion(), Kind: w.GetKind(), Name: w.GetName(), UID: w.GetUID()}})
		}
		if cur, err = rc.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if st.LastAction == nil {
		if prev, ok, _ := unstructured.NestedMap(cur.Object, "status", "lastAction"); ok {
			st.LastAction = &v1.Action{Time: fmt.Sprint(prev["time"]), Message: fmt.Sprint(prev["message"])}
		}
	}
	if st.LastAction != nil && (strings.HasPrefix(st.LastAction.Message, "removed limits.cpu") || strings.HasPrefix(st.LastAction.Message, "raised limits.cpu")) {
		o.removed[wk] = true // after a restart the report is the only record of what was removed
	}
	b, _ := json.Marshal(st)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	cur.Object["status"] = m
	_, err = rc.UpdateStatus(ctx, cur, metav1.UpdateOptions{})
	return err
}

func (o *operator) serveMetrics(w http.ResponseWriter, _ *http.Request) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	telemetry.WriteProm(w, append(o.metrics[:len(o.metrics):len(o.metrics)], telemetry.BuildInfo("operator", o.cfg.Version)))
}

func (o *operator) watched(ns string) bool {
	if contains(o.cfg.ExcludeNamespaces, ns) {
		return false
	}
	if o.cfg.NamespaceSelector != "" && !o.selected[ns] {
		return false
	}
	return len(o.cfg.Namespaces) == 0 || contains(o.cfg.Namespaces, ns)
}

// selectNamespaces lists the namespaces NamespaceSelector matches, once per reconcile, so a namespace labelled
// or unlabelled while the operator runs is picked up or dropped on the next tick.
func (o *operator) selectNamespaces(ctx context.Context) error {
	if o.cfg.NamespaceSelector == "" {
		return nil
	}
	l, err := o.kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: o.cfg.NamespaceSelector})
	if err != nil {
		return fmt.Errorf("list namespaces %q: %w", o.cfg.NamespaceSelector, err)
	}
	o.selected = make(map[string]bool, len(l.Items))
	for _, n := range l.Items {
		o.selected[n.Name] = true
	}
	return nil
}

// event records a Kubernetes Event on the workload, so kubectl describe and event exporters see it.
func (o *operator) event(ctx context.Context, wk workloadKey, typ, reason, msg string) {
	now := metav1.Now()
	api := "apps/v1"
	if wk.Kind == "Job" || wk.Kind == "CronJob" {
		api = "batch/v1"
	} else if wk.Kind == "Pod" {
		api = "v1"
	}
	_, err := o.kube.CoreV1().Events(wk.Namespace).Create(ctx, &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{GenerateName: strings.ToLower(wk.Name) + "-", Namespace: wk.Namespace},
		InvolvedObject: corev1.ObjectReference{APIVersion: api, Kind: wk.Kind, Name: wk.Name, Namespace: wk.Namespace},
		Type:           typ, Reason: reason, Message: msg,
		Source:         corev1.EventSource{Component: "unthrottle"},
		FirstTimestamp: now, LastTimestamp: now, Count: 1,
	}, metav1.CreateOptions{})
	if err != nil {
		slog.Warn("event", "workload", wk, "reason", reason, "err", err)
	}
}
