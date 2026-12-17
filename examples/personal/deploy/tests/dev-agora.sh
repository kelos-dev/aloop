#!/usr/bin/env bash
set -euo pipefail

test "$(kubectl get service aloop-agora -o jsonpath='{.spec.type}')" = ClusterIP
kubectl exec deployment/aloop-agora -- sh -ec '
  AGORA_TOKEN=$(agora-server create probe)
  export AGORA_TOKEN AGORA_URL=http://127.0.0.1:8080
  message=$(agora send --key probe aloop "Check mailbox delivery")
  for i in $(seq 1 30); do
    if agora read "${message%% *}" | grep -qx "aloop acknowledged"; then
      exit 0
    fi
    sleep 1
  done
  echo "aloop did not acknowledge the probe" >&2
  exit 1
'

# The agent must keep using its issued credential after a server restart.
kubectl rollout restart deployment/aloop-agora
kubectl rollout status deployment/aloop-agora --timeout=3m
bash check-agora.sh aloop | grep -q '^probe[[:space:]]'
