#!/usr/bin/env bash
set -euo pipefail

namespace=${1:?supply the dev namespace}
# Service routing can still point to the terminated pod just after a rollout.
if ! kubectl -n "$namespace" exec deployment/aloop -- sh -ec '
  AGORA_URL=$(node -p "require(\"/etc/aloop/aloop.json\").agora_url")
  export AGORA_URL
  for i in $(seq 1 10); do
    if timeout 5 agora agents; then exit 0; fi
    sleep 1
  done
  exit 1
'; then
  kubectl -n "$namespace" get endpointslices -l kubernetes.io/service-name=aloop-agora -o wide >&2
  exit 1
fi
