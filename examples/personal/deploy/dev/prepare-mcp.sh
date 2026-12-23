#!/usr/bin/env bash
set -euo pipefail

namespace=${1:?supply the dev namespace}
target=${2:?supply the Session namespace}
credentials_namespace=${3:?supply the dashboard credentials namespace}
directory=${4:?supply the private staging directory}

if [[ $target == "$namespace" ]]; then
  echo 'ALOOP_MCP_NAMESPACE must be separate from the Aloop namespace' >&2
  exit 1
fi
kubectl get namespace "$target" >/dev/null

# Validate the effective password before updating credentials or stopping a migration source.
if [[ -n ${ALOOP_WEB_PASSWORD:-} ]]; then
  printf '%s' "$ALOOP_WEB_PASSWORD" | base64 -w0 > "$directory/password"
else
  kubectl -n "$credentials_namespace" get secret aloop-credentials --ignore-not-found \
    -o jsonpath='{.data.ALOOP_WEB_PASSWORD}' > "$directory/password"
fi
if [[ ! -s $directory/password ]]; then
  echo 'Session MCP requires ALOOP_WEB_PASSWORD in the workflow or aloop-credentials' >&2
  exit 1
fi

source_secret="$directory/aloop-mcp"
kubectl -n "$namespace" get secret aloop-mcp --ignore-not-found -o json > "$source_secret"
if [[ ! -s $source_secret ]]; then
  for key in ALOOP_MCP_TOKEN ALOOP_ARTIFACT_TOKEN; do
    openssl rand -hex 32 | tr -d '\n' > "$directory/$key"
  done
  # Create the pair atomically. API errors can contain the submitted Secret.
  if ! kubectl -n "$namespace" create secret generic aloop-mcp --from-literal="namespace=$target" \
      --from-file="$directory/ALOOP_MCP_TOKEN" --from-file="$directory/ALOOP_ARTIFACT_TOKEN" \
      -o json > "$source_secret" 2>/dev/null; then
    echo "Could not create aloop-mcp in $namespace" >&2
    exit 1
  fi
fi
if ! jq -e --rawfile password "$directory/password" --arg target "$target" '
    .data | .namespace == ($target | @base64) and
    (.ALOOP_MCP_TOKEN != .ALOOP_ARTIFACT_TOKEN) and
    all(.ALOOP_MCP_TOKEN, .ALOOP_ARTIFACT_TOKEN; . != $password and (@base64d | test("\\A[0-9a-f]{64}\\z")))
  ' "$source_secret" >/dev/null 2>&1; then
  echo 'aloop-mcp must match ALOOP_MCP_NAMESPACE and contain distinct 64-digit hex ALOOP_MCP_TOKEN and ALOOP_ARTIFACT_TOKEN values separate from the dashboard password' >&2
  exit 1
fi
jq -rj '"Bearer " + (.data.ALOOP_MCP_TOKEN | @base64d)' "$source_secret" > "$directory/Authorization"

# Kelos uses every data key as an HTTP header.
kubectl -n "$target" get secret aloop-mcp-headers --ignore-not-found -o json > "$directory/headers"
if [[ -s $directory/headers ]] && ! jq -e '.type == "Opaque" and (.data | keys == ["Authorization"])' "$directory/headers" >/dev/null; then
  echo "Expected only Authorization in $target/aloop-mcp-headers" >&2
  exit 1
fi

version=$(jq -er '.metadata.resourceVersion' "$source_secret")
kustomize edit add patch --patch "apiVersion: apps/v1
kind: Deployment
metadata:
  name: aloop
spec:
  template:
    metadata:
      annotations:
        aloop.kelos.dev/mcp-version: \"$version\"
    spec:
      containers:
        - name: aloop
          env:
            - name: ALOOP_MCP_TOKEN
              valueFrom:
                secretKeyRef:
                  name: aloop-mcp
                  key: ALOOP_MCP_TOKEN
            - name: ALOOP_ARTIFACT_TOKEN
              valueFrom:
                secretKeyRef:
                  name: aloop-mcp
                  key: ALOOP_ARTIFACT_TOKEN"
