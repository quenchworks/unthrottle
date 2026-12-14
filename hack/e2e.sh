#!/usr/bin/env bash
# Waits for the operator to report the sample Deployment as throttled and then to remove its CPU limit.
set -euo pipefail
deadline=$((SECONDS + ${E2E_TIMEOUT:-600}))
until [[ "$(kubectl get throttlereport deployment-burn -o jsonpath='{.status.containers[0].recommendation}' 2>/dev/null)" == throttled* ]]; do
  ((SECONDS < deadline)) || { echo "no throttled report"; kubectl get throttlereports -A -o yaml; exit 1; }
  sleep 10
done
kubectl get throttlereports
until [[ -z "$(kubectl get deploy burn -o jsonpath='{.spec.template.spec.containers[0].resources.limits.cpu}')" ]]; do
  ((SECONDS < deadline)) || { echo "limit not removed"; kubectl get deploy burn -o yaml; exit 1; }
  sleep 10
done
req=$(kubectl get deploy burn -o jsonpath='{.spec.template.spec.containers[0].resources.requests.cpu}')
[[ "$req" == 200m ]] || { echo "requests.cpu is $req, want 200m"; exit 1; }
for reason in CPUThrottled CPULimitRemoved; do
  [[ -n "$(kubectl get events --field-selector reason=$reason,involvedObject.name=burn -o name)" ]] || { echo "no $reason event"; kubectl get events; exit 1; }
done
echo "e2e ok: report written, events recorded, limits.cpu removed, requests.cpu=$req"
