#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Toluwalase Akinyemi
#
# Kubernetes failover test (Build Order C31), run in a kind cluster that has
# the image pentym:ci loaded: two replicas of one target's Deployment share
# a repository; the replica holding the capture lease is killed outright,
# and the other must take over capture.
set -euo pipefail
cd "$(dirname "$0")"

dump() {
  kubectl get pods -o wide || true
  kubectl logs -l app.kubernetes.io/name=pentym --all-containers --tail=100 --prefix || true
  kubectl logs job/pentym-init --all-containers || true
}
trap 'echo "failover test failed"; dump' ERR

kubectl apply -k .
kubectl rollout status deploy/postgres --timeout=300s
kubectl wait --for=condition=complete job/pentym-init --timeout=300s
kubectl rollout status deploy/pentym-prod-pg --timeout=300s

# holder prints "<host> <state>" for prod-pg, as pentym status reads them
# from the repository.
holder() {
  kubectl exec deploy/pentym-prod-pg -- pentym --json status 2>/dev/null |
    jq -r '.targets[] | select(.name == "prod-pg") | "\(.agent.host) \(.agent.state)"'
}

wait_holder() { # wait_holder <not this host> <seconds>
  local not=$1 deadline=$((SECONDS + $2)) h s
  while ((SECONDS < deadline)); do
    if read -r h s < <(holder) && [[ $s == capturing && -n $h && $h != "$not" ]] &&
      kubectl get pod "$h" >/dev/null 2>&1; then
      echo "$h"
      return 0
    fi
    sleep 5
  done
  return 1
}

first=$(wait_holder "" 300)
echo "lease held by $first"
standby=$(kubectl get pods -l app.kubernetes.io/instance=prod-pg -o name | sed 's|pod/||' | grep -v "^$first$" | head -1)
echo "standby is $standby; killing $first"
kubectl delete pod "$first" --grace-period=0 --force --wait=false

# The lease expires 2 minutes after its last renewal; the standby checks
# every 15 s.
second=$(wait_holder "$first" 240)
echo "lease taken over by $second"
if [[ $second != "$standby" ]]; then
  # The replacement pod may win the race instead; either way exactly one
  # live replica captures.
  echo "note: the replacement pod $second took over, not $standby"
fi
kubectl exec deploy/pentym-prod-pg -- pentym history prod-pg --since 1h || true
echo "failover test passed"
