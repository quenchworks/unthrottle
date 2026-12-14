#!/usr/bin/env bash
# Waits for the operator to report the sample Deployment as throttled and then to remove its CPU limit.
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
echo "e2e ok: report written, events recorded, limits.cpu removed, requests.cpu=$req"
