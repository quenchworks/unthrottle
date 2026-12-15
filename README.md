# unthrottle

**English** · [العربية](README.ar.md) · [Español](README.es.md)

<p align="center">
  <a href="https://github.com/quenchworks/unthrottle/actions/workflows/ci.yml"><img src="https://github.com/quenchworks/unthrottle/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="https://quench-works.com/images/unthrottle"><img src="https://img.shields.io/badge/image-ghcr.io%2Fquenchworks-black" alt="image"></a>
  <a href="https://quench-works.com/charts/unthrottle"><img src="https://img.shields.io/badge/helm-chart-black" alt="helm chart"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-black" alt="MIT"></a>
</p>

unthrottle finds Kubernetes containers that their CPU limit is slowing down, tells you which workloads they belong to, and, where you opt in, removes the limit.

A container with `limits.cpu` gets a CFS quota: once it spends its share of a 100 ms period it is paused until the next one, even on an idle node. Average CPU can sit at 30% while requests stall for tens of milliseconds. The kernel counts every one of those pauses; unthrottle reads the counters, joins them with the pods that own them, and turns them into a per-workload answer.

## How it works

<p align="center"><img src=".github/assets/architecture.svg" alt="Architecture: an agent DaemonSet reads cpu.stat from cgroup v2 (or v1) on every node; the operator judges each workload against its threshold, writes ThrottleReports and Events, removes or raises opted-in limits, and feeds Prometheus, Grafana, Alertmanager and OTLP." width="860"></p>

<p align="center"><img src=".github/assets/flow.svg" alt="Flow: measure, judge, report, opt in, fix, keep." width="860"></p>

- **agent**, one per node: reads `nr_periods`, `nr_throttled`, `throttled_usec` and `usage_usec` from every container cgroup, plus the PSI stall totals in `cpu.pressure` when the kernel has PSI on, read-only and unprivileged. Serves Prometheus `/metrics` and a JSON `/report`.
- **operator**, one replica by default (`operator.replicas: 2` or more elects a leader through a Lease, so a standby takes over in about 15 s): collects every agent's report, rolls containers up to their Deployment, StatefulSet, DaemonSet or Job, and judges each container over a sliding window (10 minutes by default). On start it seeds each window from the workload's ThrottleReport when that report is younger than the window, so a restart or a new leader does not wait a whole window to judge again.

A container counts as **throttled** when its CPU limit paused it in at least 5% of the periods it wanted to run, over at least 300 periods (30 s of runnable time). Both are flags. Each report also gives the stall per throttled period (`throttled_usec / nr_throttled`): how long a request waits every time it hits the limit.

## Install

```bash
helm install unthrottle oci://ghcr.io/quenchworks/charts/unthrottle -n unthrottle-system --create-namespace
kubectl get throttlereports -A
```

```
NAMESPACE   NAME             KIND         WORKLOAD   THROTTLED   RECOMMENDATION
shop        deployment-api   Deployment   api        38%         remove limits.cpu, keep requests.cpu: api
```

To see what is throttled before installing anything, the CLI samples every kubelet's cAdvisor counters through the API server (it needs list on nodes and get on nodes/proxy):

```bash
unthrottle top --interval 10s
```

```
NAMESPACE  POD                    CONTAINER  THROTTLED  PERIODS  LIMIT
default    burn-6d8f5d579f-mlk2d  burn       100.0%     137      0.2
```

Other ways to get it:

```bash
go install github.com/quenchworks/unthrottle/src/cmd/unthrottle@latest       # the CLI
docker pull ghcr.io/quenchworks/images/unthrottle:<version>                  # catalog image, CVE-gated
docker pull ghcr.io/quenchworks/unthrottle:<version>                         # release image
```

Release tarballs for Linux and macOS (amd64, arm64), the packaged chart and signed checksums are on the
[releases page](https://github.com/quenchworks/unthrottle/releases).

Let unthrottle fix a workload by annotating it. It removes `limits.cpu` from the throttled containers only, and sets `requests.cpu` to the old limit when the container had no request:

```bash
kubectl annotate deploy/api unthrottle.quench-works.com/remove-cpu-limit=true
```

The removed limit is kept in the `unthrottle.quench-works.com/removed-cpu-limits` annotation. To undo, `kubectl annotate deploy/api unthrottle.quench-works.com/restore=true`: the limit comes back, the opt-in goes, and a `CPULimitRestored` Event records it.

The same annotations on a Namespace opt in every workload in it that does not set them itself (`kubectl annotate namespace batch unthrottle.quench-works.com/remove-cpu-limit=true`); `remove-cpu-limit=false` on a workload keeps it out. Restoring a workload in such a namespace sets its own opt-in to `false`, so the limit stays.

A team that must keep a limit can annotate `unthrottle.quench-works.com/raise-cpu-limit=true` instead: each judgement that still finds a container throttled multiplies its limit by `operator.raiseFactor` (1.5, so 500m becomes 750m, then 1130m) and starts that workload's window over, so the next step only sees pods at the new limit. The first limit stays in `removed-cpu-limits`, and `restore=true` puts it back. When both annotations are set, removal wins. A bare Pod or a Job cannot take a template change, so `raise-cpu-limit` on one resizes its running pods in place through the `resize` subresource (Kubernetes 1.35+, Burstable pods only, since a resize never changes the QoS class); removal has no in-place path and stays a report.

`unthrottle.quench-works.com/max-cpu-limit` (a quantity such as `2` or `1500m`, on the workload or its Namespace) caps the raises: a step stops at it, and a container already there keeps its limit and stays in the report. Throttling that a bigger limit does not cure, such as a single-threaded hot loop, then stops at a ceiling you chose.

`unthrottle.quench-works.com/throttle-threshold` (a ratio in (0, 1], such as `0.02` for latency-sensitive services or `0.25` for batch jobs) replaces `operator.threshold`. Put it on a workload's pod template to judge that workload, or on a Namespace for every workload there that sets none; the node agent reads it from the pods, so it costs no API call. Either way, reports, `CPUThrottled` events, the `CPULimitThrottling` alert and remediation all judge against it. A value outside that range is ignored with a warning. `kubectl get throttlereports -o wide` shows the threshold each report was judged at and where it came from: `pod`, `namespace` or `flag`.

Containers listed in `unthrottle.quench-works.com/exclude-containers` (comma separated, for example `istio-proxy,linkerd-proxy`) are reported but never changed, so an injected sidecar keeps the limit its mesh set while the app container is fixed. Set on a Namespace, the list covers every workload there that does not set its own.

To keep a removed limit from coming back with the next deploy, `unthrottle policy` prints a ValidatingAdmissionPolicy and binding for the containers it fixed (Kubernetes 1.30+, nothing else to install). `--action` is `Warn` by default, or `Deny` or `Audit`:

```bash
unthrottle policy --action Deny | kubectl apply -f -
kubectl -n shop set resources deploy/api --limits=cpu=200m
# ... denied request: unthrottle removed limits.cpu from app in Deployment/shop/api because the limit throttled it
```

<p align="center"><img src=".github/assets/policy.svg" alt="unthrottle policy lists the fixed workloads and prints the same CEL check as a ValidatingAdmissionPolicy, a Kyverno ValidatingPolicy or a Gatekeeper ConstraintTemplate; the next deploy that sets limits.cpu on a fixed container is denied, warned or audited." width="860"></p>

Already running Kyverno or Gatekeeper? `--format` prints the same check for that engine:

```bash
# Kyverno 1.20+: a policies.kyverno.io/v1 ValidatingPolicy
unthrottle policy --format kyverno --action Deny | kubectl apply -f -

# Gatekeeper 3.16+: a ConstraintTemplate on the CEL engine, then its Constraint (apply the template first:
# the Constraint's kind exists only once Gatekeeper has read it). Audit becomes enforcementAction: dryrun.
unthrottle policy --format gatekeeper --action Deny > keep-cpu-limits-off.yaml
kubectl apply -f keep-cpu-limits-off.yaml   # re-run once if the Constraint kind is not there yet
```

The policy lists the workloads by name, so run it again after unthrottle fixes more of them.

For workloads nobody opted in, `--set operator.admissionWarning=true` installs a policy that reads the ThrottleReports directly: applying a Deployment, StatefulSet or DaemonSet whose `limits.cpu` is at or below the limit its report measured throttling above `operator.threshold` returns a warning naming the containers. It never denies.

Without the annotation nothing is changed, and the report shows the exact JSON patch it would apply: `kubectl -n shop get throttlereport deployment-api -o jsonpath='{.status.proposedPatch}'`. `operator.remediate=false` takes the patch permission away entirely. A workload whose pods a VerticalPodAutoscaler updates (any mode but `Off` or `Initial`) is left alone even when annotated, and its ThrottleReport names the VPA. So is a Guaranteed pod with whole-core CPU limits, which the static CPU Manager can pin: without the limit it turns Burstable and loses the pinning, and the report says so.

## Telemetry

| Where | What |
|---|---|
| Prometheus | `unthrottle_cpu_*` counters per container from each agent, `unthrottle_workload_*` gauges from the operator, and `unthrottle_build_info` (1, with component and version) from both, so a scrape shows a server is up before it has anything to report. `serviceMonitor.enabled=true` scrapes both. |
| Grafana | `grafanaDashboard.enabled=true` ships a dashboard ConfigMap for the Grafana sidecar: the containers the operator judges throttled, each beside its own threshold, the most throttled containers, stall per throttled period, usage against the limit and PSI. |
| PrometheusRule | `prometheusRule.enabled=true` adds `CPULimitThrottling`, which fires on the operator's own judgement (`unthrottle_workload_throttling`, next to `unthrottle_workload_threshold_ratio`), and `UnthrottleAgentMissing`. |
| Alertmanager | `operator.alertmanagerURL` makes the operator post `CPULimitThrottling` itself, one alert per throttled container, resolved when it stops. |
| OpenTelemetry | `otlpEndpoint` pushes the same metrics over OTLP/HTTP to a collector. |
| Kubernetes Events | `CPUThrottled` when a workload starts being throttled, `CPULimitRemoved` or `CPULimitRaised` when the operator lifts or raises a limit, `CPULimitRestored` when it puts one back. |

## Configuration

| Value | Default | Meaning |
|---|---|---|
| `operator.window` | `10m` | History a judgement uses |
| `operator.threshold` | `0.05` | Throttled share of runnable periods that counts as hurting |
| `operator.minPeriods` | `300` | Runnable periods needed before judging or acting |
| `operator.remediate` | `true` | Grant patch rights for opt-in limit removal |
| `operator.namespaces` / `excludeNamespaces` | `[]` | Namespace filter |
| `operator.namespaceSelector` | `""` | Only namespaces whose labels match, e.g. `team=payments` |
| `agent.cgroupRoot` | `/sys/fs/cgroup` | cgroup mount on the node (v2, or the v1 hierarchy root) |

The full list is in [charts/unthrottle/values.yaml](charts/unthrottle/values.yaml).

## Performance

Measured on a 110-pod node layout (440 containers, 200 unrelated system services), `go test -bench Scan`:

| | First cut | Now | Change |
|---|---|---|---|
| Scan time per sample | 13.9 ms | 2.47 ms | **82% faster** |
| Memory per sample | 3.59 MB | 0.35 MB | 90% less |
| Allocations per sample | 13,766 | 3,785 | 72% fewer |
| API server calls per sample, per node | 1 pod LIST | 0 (watch cache) | gone |

The operator collects agent reports in parallel, so a cycle takes about one round trip however many nodes the
cluster has. Images are about 48 MB, static, on the QuenchWorks `static` base.

## Requirements

Kubernetes 1.25 or newer. Nodes on cgroup v2 or v1, amd64 or arm64, with containerd or CRI-O and either cgroup driver. The binary is static, so the distribution does not matter. On v1 the agent reads the `cpu,cpuacct` controller, and the PSI fields stay empty because v1 has no `cpu.pressure`:

| Node OS | cgroup |
|---|---|
| Ubuntu 21.10+, Debian 11+, Fedora 31+, Arch | v2 |
| RHEL, Rocky, Alma 9+ | v2 |
| RHEL 8 | v1 (v2 with `systemd.unified_cgroup_hierarchy=1`) |
| Amazon Linux 2023, Bottlerocket, Flatcar, Talos, GKE COS, AKS Azure Linux | v2 |
| Amazon Linux 2 | v1 |

Windows nodes have no CFS quota; the chart keeps both components on `kubernetes.io/os: linux`. The CLI also builds for macOS, to run the operator from a laptop against a kubeconfig.

## Develop

```bash
make help        # every target
make check       # gofmt, vet, tests, CVE scan, chart lint
make dist        # release tarballs, chart and checksums in dist/
make next-version
make e2e         # kind cluster, install, throttle a sample pod, wait for the report and the fix
make kind-down
```

```
go.mod                   module github.com/quenchworks/unthrottle
src/cmd/unthrottle       entrypoint
src/api/v1alpha1         ThrottleReport types
src/internal/agent       per-node sampler and HTTP server
src/internal/cgroup      cgroup v2 and v1 walker, cpu.stat parser
src/internal/operator    window, judgement, reports, remediation
src/internal/policy      unthrottle policy: ValidatingAdmissionPolicy, Kyverno and Gatekeeper export
src/internal/telemetry   Prometheus text, OTLP/HTTP, Alertmanager
src/internal/top         unthrottle top: cAdvisor sampling through the node proxy
charts/unthrottle        Helm chart, CRD in crds/
examples/                a deliberately throttled Deployment
hack/                    e2e assertions, release version counter
```

## Roadmap

See [ROADMAP.md](ROADMAP.md) for what comes next and [CHANGELOG.md](CHANGELOG.md) for what each release changed.

## License

[MIT](LICENSE)
