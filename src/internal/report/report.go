// Package report is the JSON the agent serves on /report and the operator reads.
package report

import "time"

// Node is one agent's view of its node at one moment.
type Node struct {
	Node       string      `json:"node"`
	Time       time.Time   `json:"time"`
	Containers []Container `json:"containers"`
}

// Container carries cumulative counters; the operator turns two samples into a rate.
type Container struct {
	Namespace   string `json:"namespace"`
	Pod         string `json:"pod"`
	PodUID      string `json:"podUID"`
	Container   string `json:"container"`
	ContainerID string `json:"containerID"`
	// OwnerKind and OwnerName are the pod's controller (ReplicaSet, StatefulSet, ...); empty for a bare pod.
	OwnerKind string `json:"ownerKind,omitempty"`
	OwnerName string `json:"ownerName,omitempty"`
	// Threshold is the pod's throttle-threshold annotation as written, set through the workload's pod template;
	// the operator validates it.
	Threshold string `json:"threshold,omitempty"`
	// From the pod spec, in cores; 0 when unset.
	RequestCores float64 `json:"requestCores"`
	LimitCores   float64 `json:"limitCores"`

	UsageUsec     uint64 `json:"usageUsec"`
	Periods       uint64 `json:"periods"`
	Throttled     uint64 `json:"throttled"`
	ThrottledUsec uint64 `json:"throttledUsec"`
	// From cpu.pressure; 0 when the node runs with PSI off.
	PressureSomeUsec uint64 `json:"pressureSomeUsec,omitempty"`
	PressureFullUsec uint64 `json:"pressureFullUsec,omitempty"`
}
