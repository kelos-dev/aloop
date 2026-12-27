#!/usr/bin/env bash
set -euo pipefail

# Check Agora's bearer syntax before Recreate stops the running server.
# Only emit metadata. Never stage the operator's token or private key.
version=$(kubectl -n aloop get secret agora-provisioning --ignore-not-found -o json |
  jq -r 'if (.data.token // "" | @base64d | test("\\A[!-~]+\\z")) then .metadata.resourceVersion else "invalid" end')
tls=$(kubectl -n aloop get secret agora-server-tls --ignore-not-found \
  -o go-template='{{if and .data (index .data "tls.crt") (index .data "tls.key")}}ready{{else}}incomplete{{end}}')
if [[ -z $version && -z $tls ]]; then
  # Losing both Secrets must not silently disable an active controller.
  active=$(kubectl -n aloop get deployment aloop-agora --ignore-not-found \
    -o jsonpath='{.spec.template.spec.containers[*].env[?(@.name=="AGORA_KELOS_PROVISIONING_TOKEN")].name}')
  if [[ -z $active ]]; then exit 0; fi
fi
if [[ -z $version || $version == invalid || $tls != ready ]]; then
  echo 'Agora provisioning requires aloop/agora-provisioning (printable ASCII token without whitespace) and aloop/agora-server-tls (tls.crt and tls.key)' >&2
  exit 1
fi
printf '%s\n' "$version"
