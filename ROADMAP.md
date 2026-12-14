# Roadmap

Shipped first, then what comes next in rough order. Each line is one change someone can pick up.

## Unreleased

- `operator.namespaceSelector`: watch only namespaces whose labels match, re-read every reconcile (#6).
- VPA awareness: a workload a VerticalPodAutoscaler updates keeps its limit, and the ThrottleReport names the VPA (#7).
- Dry-run diff: `status.proposedPatch` holds the exact JSON patch a workload would get if it opted in (#8).
- Restore: the removed limit is kept in an annotation and `restore=true` puts it back and drops the opt-in (#9).
- Grafana dashboard: `grafanaDashboard.enabled` ships it as a ConfigMap for the Grafana sidecar (#10).

## 1.1 (shipped 2026-12-14)

- Stall per throttled period in every ThrottleReport, the recommendation and the
  `unthrottle_workload_stall_per_throttled_period_seconds` metric (#3).
- PSI: `cpu.pressure` some and full per container, `cpuPressureSome`/`cpuPressureFull` in the ThrottleReport,
  agent counters and an operator gauge; skipped where PSI is off (#4).
- Leader election: `operator.replicas` above 1 shares a Lease, only the holder reconciles, the e2e runs two
  replicas (#5).
- Fix: `unthrottle_workload_cpu_usage_cores` divided the per-pod average by the pod count a second time.
- Scan reuses one buffer for paths: 23% fewer allocations per scan despite reading one more file.

## 1.0 (shipped 2026-12-14)

- Agent DaemonSet: cgroup v2 `cpu.stat` per container, systemd and cgroupfs drivers, kubelet in its own slice (kind).
- Operator: sliding window per workload, ThrottleReport CRD with printer columns, ownerReference cleanup.
- Opt-in remediation: removes `limits.cpu`, keeps or sets `requests.cpu`, only on annotated workloads.
- Telemetry: Prometheus `/metrics`, ServiceMonitor and PrometheusRule, Alertmanager push, OTLP/HTTP push,
  Kubernetes Events (`CPUThrottled`, `CPULimitRemoved`).
- Namespace include and exclude filters, report-only mode (`operator.remediate=false`).
- Performance: node-scoped pod watch (no API call per sample), parallel agent collection, a scan 82% faster
  with 90% less memory than the first cut.
- Releases: `MAJOR.MINOR.YYYYMMDDNN` counter, Linux and macOS binaries, signed multi-arch image with SBOM and
  provenance, Helm chart on quench-common.

## Next

- **Raise instead of remove.** `unthrottle.quench-works.com/mode: raise` lifts `limits.cpu` to the observed
  p99 usage plus headroom, for teams that must keep a limit.
- **Burst-aware judgement.** Read `nr_bursts` and `burst_usec`; suggest `cpu.max.burst` where the kernel
  supports it instead of removing the limit.
- **cgroup v1.** Optional reader for `cpu,cpuacct` on Amazon Linux 2 and unconverted RHEL 8 nodes.
- **Persisted window.** Seed the window from Prometheus on start so a restart does not forget 10 minutes.
- **CLI report.** `unthrottle top` prints the most throttled workloads from the cluster, no install needed.
- **Policy export.** Generate a Kyverno or Gatekeeper policy that blocks new CPU limits on workloads
  unthrottle had to fix.
- **Fix without a restart.** Where the cluster supports in-place pod resize, lift the limit on running pods through
  the `resize` subresource as well as the workload template, so the fix lands before the next rollout.
- **Admission warning.** An optional validating webhook that returns a warning (never a denial) when a workload
  sets `limits.cpu` below the p99 usage unthrottle has seen for it.
- **CPU Manager awareness.** Recognise Guaranteed pods pinned to whole CPUs by the static CPU Manager policy, where
  the limit cannot be removed without losing the pinning, and say so instead of recommending removal.
