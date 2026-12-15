// Package v1alpha1 is the unthrottle.quench-works.com/v1alpha1 API: the ThrottleReport the operator keeps per
// workload. charts/unthrottle/crds holds its CustomResourceDefinition; keep the two in step.
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Group is the API group of every unthrottle resource.
const Group = "unthrottle.quench-works.com"

// RemoveCPULimitAnnotation opts a Deployment, StatefulSet or DaemonSet into having limits.cpu removed from
// containers the operator finds throttled.
const RemoveCPULimitAnnotation = Group + "/remove-cpu-limit"

// RemovedCPULimitsAnnotation is where the operator keeps the limits it removed, as a JSON map of container name
// to limit, so a restore can put them back.
const RemovedCPULimitsAnnotation = Group + "/removed-cpu-limits"

// RestoreAnnotation set to "true" on a workload the operator changed puts the removed limits back and drops the
// opt-in, so the operator leaves it alone afterwards.
const RestoreAnnotation = Group + "/restore"

// RaiseCPULimitAnnotation opts a workload into having limits.cpu raised by the operator's raise factor, one
// step per judgement, while a container stays throttled. remove-cpu-limit wins when both are set.
const RaiseCPULimitAnnotation = Group + "/raise-cpu-limit"

// ExcludeContainersAnnotation lists, comma separated, containers the operator reports on but never changes, such
// as an injected service-mesh sidecar. Set on a Namespace it covers every workload there that does not set it.
const ExcludeContainersAnnotation = Group + "/exclude-containers"

// MaxCPULimitAnnotation on a workload or its Namespace is the most limits.cpu a raise goes to, as a quantity
// ("2" or "1500m"). A container already at it is left alone and keeps being reported.
const MaxCPULimitAnnotation = Group + "/max-cpu-limit"

// ThresholdAnnotation on a Namespace sets the throttled share of CFS periods, a ratio in (0, 1], at which its
// workloads count as hurting, in place of --threshold: stricter for latency-sensitive namespaces, looser for
// batch. It drives reports, events, alerts and remediation alike.
const ThresholdAnnotation = Group + "/throttle-threshold"

// KindLabel on a ThrottleReport names the kind of workload it covers.
const KindLabel = Group + "/kind"

var GroupVersion = schema.GroupVersion{Group: Group, Version: "v1alpha1"}

// ThrottleReportResource is the plural resource the dynamic client addresses.
var ThrottleReportResource = GroupVersion.WithResource("throttlereports")

// ThrottleReport is CPU throttling for one workload over the operator's window. It has no spec: the operator
// writes the status and nothing reads a desired state.
type ThrottleReport struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Status            ThrottleReportStatus `json:"status,omitempty"`
}

// ThrottleReportStatus is the measurement and what to do about it.
type ThrottleReportStatus struct {
	Workload WorkloadRef `json:"workload"`
	// Window is how much history the numbers cover, e.g. "10m0s".
	Window string `json:"window"`
	// Updated is when the operator last wrote this status (RFC 3339).
	Updated string `json:"updated"`
	// Throttled is ThrottledRatio as a percentage, for kubectl get.
	Throttled string `json:"throttled"`
	// ThrottledRatio is the worst container's share of runnable CFS periods that were throttled, 0..1.
	ThrottledRatio float64           `json:"throttledRatio"`
	Recommendation string            `json:"recommendation"`
	Containers     []ContainerStatus `json:"containers"`
	// Threshold is the throttled share the workload was judged at, and ThresholdSource where it came from:
	// "pod" (its pods' ThresholdAnnotation), "namespace" or "flag" (--threshold).
	Threshold       float64 `json:"threshold,omitempty"`
	ThresholdSource string  `json:"thresholdSource,omitempty"`
	// LastAction is the operator's last change to the workload, if it made one.
	LastAction *Action `json:"lastAction,omitempty"`
	// ProposedPatch is the JSON patch the operator would apply to the workload if it carried the
	// remove-cpu-limit annotation; empty when nothing would change or the workload has opted in.
	ProposedPatch string `json:"proposedPatch,omitempty"`
}

// WorkloadRef names the workload a report covers.
type WorkloadRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// ContainerStatus is one container summed across all of the workload's pods.
type ContainerStatus struct {
	Name             string  `json:"name"`
	Pods             int     `json:"pods"`
	RequestCores     float64 `json:"requestCores"`
	LimitCores       float64 `json:"limitCores"`
	Periods          uint64  `json:"periods"`
	ThrottledPeriods uint64  `json:"throttledPeriods"`
	ThrottledRatio   float64 `json:"throttledRatio"`
	ThrottledSeconds float64 `json:"throttledSeconds"`
	// StallPerThrottledPeriodMs is the average time a throttled period kept the container off the CPU, in
	// milliseconds: the latency a request pays each time it hits the limit. 0 when nothing was throttled.
	StallPerThrottledPeriodMs float64 `json:"stallPerThrottledPeriodMs"`
	// UsageCores is the CPU one pod used over the window on average, in cores.
	UsageCores float64 `json:"usageCores"`
	// CPUPressureSome and CPUPressureFull are the share of wall time, 0..1, in which at least one task (some)
	// or every task (full) of a pod waited for CPU, from PSI. Unlike throttling they also count contention on
	// a busy node. 0 when the node runs with PSI off.
	CPUPressureSome float64 `json:"cpuPressureSome"`
	CPUPressureFull float64 `json:"cpuPressureFull"`
	Recommendation  string  `json:"recommendation"`
}

// Action records a change the operator made.
type Action struct {
	Time    string `json:"time"`
	Message string `json:"message"`
}
