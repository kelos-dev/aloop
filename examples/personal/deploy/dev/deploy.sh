#!/usr/bin/env bash
set -euo pipefail

namespace=${1:?supply the dev namespace}
migrating=false
namespace_ready=
if [[ $namespace == aloop ]]; then
  if [[ -z $(kubectl get namespace aloop --ignore-not-found -o name) ]]; then
    kubectl create namespace aloop
  fi
  claim=$(kubectl -n aloop get pvc aloop-data --ignore-not-found -o json)
  namespace_ready=$(jq -r '.metadata.annotations["aloop.kelos.dev/namespace-ready"] // empty' <<< "$claim")
  if [[ $namespace_ready != true ]]; then
    original=$(kubectl -n default get deployment aloop --ignore-not-found -o name)
    if [[ -n $original ]]; then
      migrating=true
    elif [[ -n $claim ]] && jq -e '.metadata.annotations["aloop.kelos.dev/copy-source"] and
        .metadata.annotations["aloop.kelos.dev/copy-complete"] != "true"' <<< "$claim" >/dev/null; then
      echo 'The source deployment is missing before the data copy completed' >&2
      exit 1
    fi
  fi
fi

if [[ -n ${ALOOP_MCP_NAMESPACE:-} ]]; then
  # Keep the opt-in configuration out of subsequent runs from this checkout.
  umask 077
  directory=$(mktemp -d)
  trap 'rm -rf "$directory"' EXIT
  mkdir "$directory/dev"
  cp *.sh *.yaml codex "$directory/dev/"
  jq '.mcp = {public_origin: "https://dev-aloop.kelos.dev"} | .artifacts = {}' aloop.json > "$directory/dev/aloop.json"
  cd "$directory/dev"
  credentials_namespace=$namespace
  if [[ $migrating == true ]]; then
    # After the verified copy, cleanup can already have removed the source Secret.
    copied=$(jq -r '.metadata.annotations["aloop.kelos.dev/copy-complete"] // empty' <<< "$claim")
    if [[ $copied != true ]]; then credentials_namespace=default; fi
  fi
  bash prepare-mcp.sh "$namespace" "$ALOOP_MCP_NAMESPACE" "$credentials_namespace" "$directory"
fi

if [[ $migrating == true ]]; then
  bash migrate-from-default.sh
fi

kustomize edit set namespace "$namespace"
bash prepare-enrollment.sh "$namespace" "${KELOS_NAMESPACE:-$namespace}"
kubectl -n "$namespace" apply -k . -l app.kubernetes.io/name=aloop-agora
kubectl -n "$namespace" rollout status deployment/aloop-agora --timeout=5m
bash prepare-credentials.sh "$namespace"
kubectl -n "$namespace" apply -k .
kubectl -n "$namespace" rollout status deployment/aloop --timeout=5m
bash check-agora.sh "$namespace" >/dev/null
if [[ -n ${ALOOP_MCP_NAMESPACE:-} ]]; then
  bash provision-headers.sh "$namespace" "$ALOOP_MCP_NAMESPACE" "$directory/Authorization"
fi

if [[ $migrating == true ]]; then
  # Delete the old Deployment last so an interrupted cleanup resumes on the next rollout.
  config=$(kubectl -n default get deployment aloop -o jsonpath='{.spec.template.spec.volumes[?(@.name=="config")].configMap.name}')
  if [[ $config == aloop-config-* ]]; then
    kubectl -n default delete configmap "$config" --ignore-not-found
  fi
  kubectl -n default delete secret aloop-credentials aloop-codex-recovery --ignore-not-found
  kubectl -n default delete deployment aloop
fi
if [[ $namespace == aloop && $namespace_ready != true ]]; then
  kubectl -n aloop annotate pvc aloop-data aloop.kelos.dev/namespace-ready=true
fi
