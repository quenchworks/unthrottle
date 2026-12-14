#!/usr/bin/env bash
# Waits for the operator to report the sample Deployment as throttled and remove its CPU limit, then for a second
# one opted into raising to get 1.5 times its limit and, on restore, the old limit back, and for a Deployment in a
# namespace annotated remove-cpu-limit to lose its limit without an annotation of its own, and for a bare pod to be
# resized in place. Last, a restarted
# operator has to seed its window from the report-only workload's ThrottleReport.
set -euo pipefail
deadline=$((SECONDS + ${E2E_TIMEOUT:-600}))
ns=unthrottle-system
# On failure, print what explains it: pod state, both components' logs, the agent's own report and the
# node's cgroup tree (an empty report usually means the agent found no containers).
diag() {
  set +e
  kubectl get pods -A -o wide
  for c in agent operator; do echo "=== $c logs"; kubectl -n $ns logs -l app.kubernetes.io/component=$c --tail=80; done
  pod=$(kubectl -n $ns get pod -l app.kubernetes.io/component=agent -o name | head -1)
  echo "=== agent /report"; kubectl -n $ns exec "$pod" -- /usr/bin/unthrottle version
  kubectl -n $ns port-forward "$pod" 19810:9810 >/dev/null 2>&1 & pf=$!; sleep 3
  curl -s http://127.0.0.1:19810/report | head -c 3000; echo; kill $pf
  echo "=== node cgroup tree"
  for n in $(kubectl get nodes -o name | cut -d/ -f2); do
    docker exec "$n" sh -c 'cat /proc/self/cgroup; find /sys/fs/cgroup -maxdepth 4 -type d -name "*kube*" | head -30'
  done
}
fail() { echo "$1"; diag; exit 1; }
limit() { kubectl get deploy "$1" -o jsonpath='{.spec.template.spec.containers[0].resources.limits.cpu}'; }
sed -e 's/name: burn$/name: burn-raise/' -e 's/app: burn }/app: burn-raise }/g' -e 's|remove-cpu-limit: "true"|raise-cpu-limit: "true"|' \
  examples/throttled-deployment.yaml | kubectl apply -f -
sed -e 's/name: burn$/name: burn-watch/' -e 's/app: burn }/app: burn-watch }/g' -e '/remove-cpu-limit: "true"/d' \
  examples/throttled-deployment.yaml | kubectl apply -f -
# a bare pod cannot take a template change: raising resizes it in place (Burstable, so resize keeps its QoS)
kubectl apply -f - <<'POD'
apiVersion: v1
kind: Pod
metadata:
  name: burn-pod
  annotations: { unthrottle.quench-works.com/raise-cpu-limit: "true" }
spec:
  containers:
    - name: burn
      image: ghcr.io/quenchworks/images/busybox@sha256:5c357f5a8445ac363c19e994059a1bc2b5a3c060ca3a37eda53a95ffd9eb295b
      command: ["sh", "-c", "for i in 1 2 3 4; do (while :; do :; done) & done; wait"]
      resources: { requests: { cpu: 100m, memory: 32Mi }, limits: { cpu: 200m, memory: 64Mi } }
POD
kubectl create namespace optin --dry-run=client -o yaml | kubectl apply -f -
kubectl annotate --overwrite namespace optin unthrottle.quench-works.com/remove-cpu-limit=true
sed -e '/remove-cpu-limit: "true"/d' examples/throttled-deployment.yaml | kubectl -n optin apply -f -
# Throttled shows in the recommendation only until the operator acts, which can fall between two polls; lastAction
# records the removal that only a throttled judgement triggers, so either one proves the judgement.
judged() {
  local r
  r=$(kubectl get throttlereport deployment-burn -o jsonpath='{.status.containers[0].recommendation}|{.status.lastAction.message}' 2>/dev/null) || return 1
  [[ "$r" == throttled* || "${r#*|}" == removed\ limits.cpu* ]]
}
until judged; do
  ((SECONDS < deadline)) || { kubectl get throttlereports -A -o yaml; fail "no throttled report"; }
  sleep 10
done
kubectl get throttlereports
until [[ -z "$(kubectl get deploy burn -o jsonpath='{.spec.template.spec.containers[0].resources.limits.cpu}')" ]]; do
  ((SECONDS < deadline)) || { kubectl get deploy burn -o yaml; fail "limit not removed"; }
  sleep 10
done
req=$(kubectl get deploy burn -o jsonpath='{.spec.template.spec.containers[0].resources.requests.cpu}')
[[ "$req" == 200m ]] || { echo "requests.cpu is $req, want 200m"; exit 1; }
for reason in CPUThrottled CPULimitRemoved; do
  [[ -n "$(kubectl get events --field-selector reason=$reason,involvedObject.name=burn -o name)" ]] || { echo "no $reason event"; kubectl get events; exit 1; }
done
kubectl delete deploy burn --wait=false
until [[ -z "$(kubectl -n optin get deploy burn -o jsonpath='{.spec.template.spec.containers[0].resources.limits.cpu}')" ]]; do
  ((SECONDS < deadline)) || { kubectl -n optin get deploy burn -o yaml; fail "namespace opt-in did not remove the limit"; }
  sleep 10
done
kubectl delete namespace optin --wait=false
# 200m steps to 300m, then 450m, 680m: a refilled window can take a second step between two polls
until [[ " 300m 450m 680m 1020m " == *" $(limit burn-raise) "* ]]; do
  ((SECONDS < deadline)) || { kubectl get deploy burn-raise -o yaml; fail "limit not raised"; }
  sleep 10
done
raised=$(limit burn-raise)
[[ -n "$(kubectl get events --field-selector reason=CPULimitRaised,involvedObject.name=burn-raise -o name)" ]] || { echo "no CPULimitRaised event"; kubectl get events; exit 1; }
req=$(kubectl get deploy burn-raise -o jsonpath='{.spec.template.spec.containers[0].resources.requests.cpu}')
[[ "$req" == 200m ]] || { echo "raised: requests.cpu is $req, want 200m"; exit 1; }
kubectl annotate deploy burn-raise unthrottle.quench-works.com/restore=true
until [[ "$(limit burn-raise)" == 200m ]]; do
  ((SECONDS < deadline)) || { kubectl get deploy burn-raise -o yaml; fail "restore did not put 200m back"; }
  sleep 10
done
podlimit() { kubectl get pod burn-pod -o jsonpath="{.$1.containers[0].resources.limits.cpu}{.$1.containerStatuses[0].resources.limits.cpu}"; }
until [[ " 300m 450m 680m 1020m " == *" $(podlimit spec) "* ]]; do
  ((SECONDS < deadline)) || { kubectl get pod burn-pod -o yaml; fail "running pod not resized"; }
  sleep 10
done
# the kubelet applied it: the container status reports the spec's new limit
until [[ "$(podlimit status)" == "$(podlimit spec)" ]]; do
  ((SECONDS < deadline)) || { kubectl get pod burn-pod -o yaml; fail "kubelet did not apply the resize"; }
  sleep 5
done
kubectl annotate pod burn-pod unthrottle.quench-works.com/restore=true
until [[ "$(podlimit spec)" == 200m ]]; do
  ((SECONDS < deadline)) || { kubectl get pod burn-pod -o yaml; fail "restore did not resize the pod back to 200m"; }
  sleep 10
done
kubectl delete pod burn-pod --wait=false
# burn-watch still runs at its throttled 200m: an apply that keeps a limit at or below it draws the admission
# warning, one that raises it does not
warn() { kubectl set resources deploy burn-watch --limits=cpu="$1" --dry-run=server 2>&1 >/dev/null; }
until grep -q 'unthrottle: burn.* keep limits.cpu' <<<"$(warn 190m)"; do
  ((SECONDS < deadline)) || { warn 190m; kubectl get throttlereport deployment-burn-watch -o yaml; fail "no admission warning for a throttled limit"; }
  sleep 5
done
[[ -z "$(warn 2)" ]] || fail "admission warning for a raised limit: $(warn 2)"
# burn-watch is report-only, so its report is the one a restarted operator can seed its window from
kubectl -n $ns rollout restart deploy -l app.kubernetes.io/component=operator
kubectl -n $ns rollout status deploy -l app.kubernetes.io/component=operator --timeout=120s
oplogs() { kubectl -n $ns logs -l app.kubernetes.io/component=operator --tail=-1; }
until grep -q '"msg":"seeded window","workloads":[1-9]' <<<"$(oplogs)"; do
  ((SECONDS < deadline)) || fail "restarted operator did not seed its window from ThrottleReports"
  sleep 5
done
! grep -q 'seed window from ThrottleReports' <<<"$(oplogs)" || fail "seed failed"
echo "e2e ok: report written, events recorded, limits.cpu removed (requests.cpu=200m), raised 200m to $raised and restored, namespace opt-in removed a limit, admission warned on a throttled limit, a running pod resized up and back, window seeded after a restart"
