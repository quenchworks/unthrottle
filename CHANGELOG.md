# Changelog

What changed in each release, newest first. Versions are MAJOR.MINOR.YYYYMMDDNN; a minor can ship more
than once in a day, and each line names the issue that tracked it. What comes next is in [ROADMAP.md](ROADMAP.md).

## 1.10 (2026-12-15)

Released as [v1.10.2026121500](https://github.com/quenchworks/unthrottle/releases/tag/v1.10.2026121500).

- **Kyverno and Gatekeeper export.** `unthrottle policy --format kyverno` prints a `policies.kyverno.io/v1`
  ValidatingPolicy (Kyverno 1.20+); `--format gatekeeper` prints a ConstraintTemplate on the CEL engine and its
  Constraint (Gatekeeper 3.16+, `--action Audit` becomes `dryrun`). All three formats carry the same check;
  `vap` stays the default. Proven on kind against the catalog's Kyverno 1.20 and Gatekeeper 3.23 (#32).
- **Diagrams.** The architecture and flow diagrams show cgroup v1, per-workload thresholds, raise and restore,
  the VPA and whole-core skips, Grafana and the admission step; a new one shows the policy export (#32).

## 1.9 (2026-12-15)

Released as [v1.9.2026121501](https://github.com/quenchworks/unthrottle/releases/tag/v1.9.2026121501).

- **Dashboard as a release asset.** Each release carries `unthrottle-dashboard_<version>.json`, in the signed
  checksums, so Grafana without the dashboard sidecar can import it by URL; the notes give the link (#29).
- **`unthrottle_build_info`.** Both servers export a constant 1 with component and version, so a scrape can tell
  "up, nothing to report" from "down" on a cluster with no limited workloads (#30).
- **`UnthrottleOperatorDown`.** The PrometheusRule fires when `unthrottle_build_info{component="operator"}` is
  absent for 15m, next to the existing `UnthrottleAgentMissing` (#30).
- **`UnthrottleAgentMissing` counts scheduled agents.** It compared against every node, so a DaemonSet kept off
  tainted or unselected nodes alerted forever, and with no agent up `count()` was empty and never fired. It now
  compares against `kube_daemonset_status_desired_number_scheduled` and treats no agents as zero (#30).

## 1.8 (2026-12-15)

Released as [v1.8.2026121500](https://github.com/quenchworks/unthrottle/releases/tag/v1.8.2026121500).

- **Dashboard shows the verdict.** A top panel lists the containers the operator judges throttled
  (`unthrottle_workload_throttling == 1`), each ratio beside its own threshold, so the dashboard agrees with the
  reports and the alert (#27).
- **`helm test`.** A test Pod runs the image's hidden `probe` command against the operator's and an agent's
  `/metrics` (each must answer 200), so an install proves itself without a Prometheus. `make e2e` runs it (#28).

## 1.7 (2026-12-15)

Released as [v1.7.2026121500](https://github.com/quenchworks/unthrottle/releases/tag/v1.7.2026121500).

- **Alert at the workload's threshold.** The operator exports `unthrottle_workload_threshold_ratio` and
  `unthrottle_workload_throttling` (its verdict, 0 or 1), and the chart's `CPULimitThrottling` rule fires on the
  verdict. Before, the rule divided the agent counters against `prometheusRule.threshold`, so a workload with its
  own threshold alerted at the wrong level. Alerts are per workload container now; `prometheusRule.threshold` is
  ignored (#25).
- **Package page shows the release.** Image signatures go to `ghcr.io/quenchworks/unthrottle-signatures`, so a
  signature can no longer become the newest version of the image package and take over its pull command. Verify
  with `COSIGN_REPOSITORY=ghcr.io/quenchworks/unthrottle-signatures cosign verify ...`, as the release notes show (#26).

## 1.6 (2026-12-15)

Released as [v1.6.2026121500](https://github.com/quenchworks/unthrottle/releases/tag/v1.6.2026121500).

- **Namespace threshold.** `throttle-threshold` on a Namespace, a ratio in (0, 1], replaces `--threshold` for its
  workloads: reports, events, alerts and remediation judge against it. Read from the Namespace opt-in cache, so
  it costs no API call per workload (#22).
- **Workload threshold.** The same annotation on a workload's pod template beats the Namespace value. The node
  agent reports it with each container from the pods it already lists, so judgement still reads no workload
  objects (#23).
- **Threshold in the report.** Each ThrottleReport carries the threshold it was judged at and its source
  (`pod`, `namespace` or `flag`), shown by `kubectl get throttlereports -o wide`, so a quiet workload with a loose
  threshold is visible as such (#24).

## 1.5 (2026-12-15)

Released as [v1.5.2026121500](https://github.com/quenchworks/unthrottle/releases/tag/v1.5.2026121500).

- **Raise on running pods.** `raise-cpu-limit` on a bare Pod or a Job resizes its running pods in place through
  the `resize` subresource, and restore puts the first limit back the same way. Removal stays a report: a resize
  never drops a limit or changes the QoS class (#19).
- **Excluded containers.** `exclude-containers` on a workload or its Namespace names containers that are reported
  but never changed, such as a mesh sidecar whose limit the mesh owns (#20).
- **Raise ceiling.** `max-cpu-limit` on a workload or its Namespace caps `raise-cpu-limit`: a step stops at it and
  a container already there is left alone, for template raises and in-place resizes alike (#21).

## 1.4 (2026-12-14)

Released as [v1.4.2026121400](https://github.com/quenchworks/unthrottle/releases/tag/v1.4.2026121400).

- **Persisted window.** On start, and when a replica takes the Lease, the operator seeds each workload's window
  from its ThrottleReport when the report is younger than the window and no action falls inside it, so a restart
  judges at once instead of after 10 minutes. The report already holds the totals; no Prometheus needed (#16).
- **Namespace opt-in.** `remove-cpu-limit` or `raise-cpu-limit` on a Namespace opts in every workload there that
  does not set the annotation itself; a workload's own `false` opts it out, and restore writes that `false` so the
  namespace does not take the limit again. The operator needs `get` on namespaces (#17).
- **Admission warning.** `operator.admissionWarning` installs a ValidatingAdmissionPolicy whose param is the
  workload's own ThrottleReport: an apply that keeps `limits.cpu` at or below the limit measured throttling above
  the threshold gets a warning, never a denial. The API server reads the reports, so there is no webhook (#18).
- Fix: a workload deleted while its pods drained out of the window logged a remediate warning every interval and
  got an ownerless ThrottleReport that nothing cleaned up. The window is dropped and no report is written.

## 1.3 (2026-12-14)

Released as [v1.3.2026121400](https://github.com/quenchworks/unthrottle/releases/tag/v1.3.2026121400).

- **Raise instead of remove.** `unthrottle.quench-works.com/raise-cpu-limit: "true"` multiplies `limits.cpu` by
  `--raise-factor` (1.5) each time a judgement still finds the container throttled, then starts that workload's
  window over. Usage is capped at the limit while throttled, so a factor step stands in for "p99 plus headroom".
  `restore` puts the first limit back.
- **cgroup v1.** Amazon Linux 2 and unconverted RHEL 8 nodes: the agent reads the `cpu,cpuacct` controller
  (`throttled_time` and `cpuacct.usage`, both nanoseconds) under the same kubepods layout; PSI stays empty (#13).
- **`unthrottle top`.** Lists the most throttled containers from every kubelet's cAdvisor counters through the
  API server node proxy, two samples `--interval` apart; no install, only list nodes and get nodes/proxy (#14).
- **`unthrottle policy`.** Prints a ValidatingAdmissionPolicy and binding that deny, warn about or audit a
  `limits.cpu` coming back on the containers unthrottle fixed. Kubernetes' own admission policies (GA in 1.30)
  replace the Kyverno or Gatekeeper export: nothing to install, and Kyverno 1.20 no longer runs `kyverno.io/v1`
  policies (#15).

## 1.2 (2026-12-14)

Released as [v1.2.2026121400](https://github.com/quenchworks/unthrottle/releases/tag/v1.2.2026121400).

- `operator.namespaceSelector`: watch only namespaces whose labels match, re-read every reconcile (#6).
- VPA awareness: a workload a VerticalPodAutoscaler updates keeps its limit, and the ThrottleReport names the VPA (#7).
- Dry-run diff: `status.proposedPatch` holds the exact JSON patch a workload would get if it opted in (#8).
- Restore: the removed limit is kept in an annotation and `restore=true` puts it back and drops the opt-in (#9).
- Grafana dashboard: `grafanaDashboard.enabled` ships it as a ConfigMap for the Grafana sidecar (#10).
- CPU Manager guard: no remediation for Guaranteed pods with whole-core CPU limits, which would turn Burstable and
  lose static CPU Manager pinning; the recommendation says why (#11).

## 1.1 (2026-12-14)

Released as [v1.1.2026121400](https://github.com/quenchworks/unthrottle/releases/tag/v1.1.2026121400), [v1.1.2026121401](https://github.com/quenchworks/unthrottle/releases/tag/v1.1.2026121401).

- Stall per throttled period in every ThrottleReport, the recommendation and the
  `unthrottle_workload_stall_per_throttled_period_seconds` metric (#3).
- PSI: `cpu.pressure` some and full per container, `cpuPressureSome`/`cpuPressureFull` in the ThrottleReport,
  agent counters and an operator gauge; skipped where PSI is off (#4).
- Leader election: `operator.replicas` above 1 shares a Lease, only the holder reconciles, the e2e runs two
  replicas (#5).
- Fix: `unthrottle_workload_cpu_usage_cores` divided the per-pod average by the pod count a second time.
- Scan reuses one buffer for paths: 23% fewer allocations per scan despite reading one more file.

## 1.0 (2026-12-14)

Released as [v1.0.2026121400](https://github.com/quenchworks/unthrottle/releases/tag/v1.0.2026121400), [v1.0.2026121401](https://github.com/quenchworks/unthrottle/releases/tag/v1.0.2026121401).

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
