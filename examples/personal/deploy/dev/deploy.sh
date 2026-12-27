#!/usr/bin/env bash
set -euo pipefail

namespace=${1:?supply the dev namespace}
migrating=false
namespace_ready=
provisioning_version=
if [[ $namespace == aloop ]]; then
  if [[ -z $(kubectl get namespace aloop --ignore-not-found -o name) ]]; then
    kubectl create namespace aloop
  fi
  provisioning_version=$(bash agora-provisioning-version.sh)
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

if [[ -n ${ALOOP_MCP_NAMESPACE:-} || -n $provisioning_version ]]; then
  # Keep the opt-in configuration out of subsequent runs from this checkout.
  umask 077
  directory=$(mktemp -d)
  trap 'rm -rf "$directory"' EXIT
  mkdir "$directory/dev"
  cp -R *.sh *.yaml codex aloop.json agora-tls "$directory/dev/"
  cd "$directory/dev"
fi

if [[ -n $provisioning_version ]]; then
  kustomize edit add component agora-tls
  kustomize edit add patch --patch "apiVersion: apps/v1
kind: Deployment
metadata:
  name: aloop-agora
spec:
  template:
    metadata:
      annotations:
        kelos.dev/agora-provisioning-version: \"$provisioning_version\""
fi

if [[ -n ${ALOOP_MCP_NAMESPACE:-} ]]; then
  # Reject invalid targets before writing a ConfigMap or interrupting a running agent.
  origins=${ALOOP_MCP_APPROVED_ORIGINS:-'{}'}
  if ! jq -e --argjson origins "$origins" '
    select($origins | type == "object" and all(to_entries[];
      (.key | test("\\A[A-Za-z0-9_-][A-Za-z0-9_.-]{0,63}\\z")) and
      (.value | length <= 261 and test("\\Ahttps://([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?\\z"))
    )) |
    .mcp = {
      public_origin: "https://dev-aloop.kelos.dev",
      shared_context: ([
        "Kelos self-development artifacts are private to signed-in dashboard users.",
        "Publish only with user authorization. Exclude secrets and personal data. Use only approved proxy names.",
        "Keep request IDs private. Use a fresh random request_id per write and reuse it only for identical retries.",
        "Coordinate updates with the publisher. Stop an update unless you have the creation receipt and the tool advertises both artifact_id and creation_request_id."
      ] | join(" "))
    } |
    .artifacts = {origins: $origins}
  ' aloop.json > "$directory/aloop.json" 2>/dev/null; then
    echo 'ALOOP_MCP_APPROVED_ORIGINS must map names to HTTPS DNS origins without credentials, ports or paths' >&2
    exit 1
  fi
  mv "$directory/aloop.json" aloop.json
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
