#!/usr/bin/env bash
set -euo pipefail

namespace=${1:?supply the dev namespace}
kelos_namespace=${2:?supply the Kelos namespace}
umask 077
directory=$(mktemp -d)
trap 'rm -rf "$directory"' EXIT

kubectl -n "$namespace" get secret agora-enrollment --ignore-not-found -o json > "$directory/secret"
if [[ ! -s $directory/secret ]]; then
  openssl rand -hex 32 | tr -d '\n' > "$directory/token"
  kubectl -n "$namespace" create secret generic agora-enrollment --from-file="$directory/token" -o json > "$directory/secret"
fi
jq -erj '.data.token | select(length > 0)' "$directory/secret" | base64 -d > "$directory/token"
if [[ $namespace != "$kelos_namespace" ]]; then
  # During namespace migration, kubectl-create owns the token in the Kelos namespace.
  # Take ownership of that key only. API errors may include the submitted Secret.
  if ! kubectl -n "$kelos_namespace" create secret generic agora-enrollment --from-file="$directory/token" \
      --dry-run=client -o json | kubectl -n "$kelos_namespace" apply --server-side --force-conflicts --field-manager=aloop-enrollment -f - 2>/dev/null; then
    echo "Could not store agora-enrollment in $kelos_namespace" >&2
    exit 1
  fi
fi

version=$(jq -r '.metadata.resourceVersion' "$directory/secret")
kustomize edit add patch --patch "apiVersion: apps/v1
kind: Deployment
metadata:
  name: aloop-agora
spec:
  template:
    metadata:
      annotations:
        aloop.kelos.dev/enrollment-version: \"$version\""
