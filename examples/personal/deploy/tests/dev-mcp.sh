#!/usr/bin/env bash
set -euo pipefail

url=${1:?supply the kind NodePort URL}
unset CODEX_AUTH_JSON ALOOP_WEB_PASSWORD
server=(kubectl -n aloop)
client=(kubectl -n default)
assert_disabled() {
  "${server[@]}" exec deployment/aloop -- sh -ec '
    test -z "${ALOOP_MCP_TOKEN:-}${ALOOP_ARTIFACT_TOKEN:-}"
    node -e "const c = require(\"/etc/aloop/aloop.json\"); if (c.mcp || c.artifacts) process.exit(1)"
  '
}
assert_disabled

export ALOOP_MCP_NAMESPACE=default
reject_deploy() {
  if bash deploy.sh aloop > "$RUNNER_TEMP/mcp-error.log" 2>&1; then
    echo "Expected deployment to fail with $1" >&2
    exit 1
  fi
  grep -Fq "$1" "$RUNNER_TEMP/mcp-error.log"
}
ALOOP_MCP_NAMESPACE=aloop reject_deploy 'must be separate'
"${server[@]}" create secret generic aloop-mcp --from-literal=namespace=default --from-literal=ALOOP_MCP_TOKEN=partial
reject_deploy 'ALOOP_ARTIFACT_TOKEN'
"${server[@]}" delete secret aloop-mcp
"${client[@]}" create secret generic aloop-mcp-headers --from-literal=other=unexpected
reject_deploy 'Expected only Authorization'
"${client[@]}" delete secret aloop-mcp-headers
assert_disabled

# Adopt an existing Authorization key and use the cluster-managed dashboard password.
"${client[@]}" create secret generic aloop-mcp-headers --from-literal=Authorization=fixture
bash deploy.sh aloop
header() {
  "${client[@]}" get secret aloop-mcp-headers -o json |
    jq -erj '.data | select(keys == ["Authorization"]) | .Authorization | @base64d'
}
verify_credentials() {
  test -z "$("${client[@]}" get secret aloop-mcp --ignore-not-found -o name)"
  "${server[@]}" get secret aloop-mcp -o json |
    jq -e --rawfile header <(header) '.data |
      .ALOOP_MCP_TOKEN != .ALOOP_ARTIFACT_TOKEN and
      $header == ("Bearer " + (.ALOOP_MCP_TOKEN | @base64d))' >/dev/null
}
verify_credentials
first=$(header)
bash deploy.sh aloop
test "$(header)" = "$first"

# Publish only inside the disposable cluster. Never follow the returned viewer URL.
printf 'Authorization: %s\n' "$first" |
  curl -fsS -H @- -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    -H 'MCP-Protocol-Version: 2025-11-25' -d '{
      "jsonrpc":"2.0","id":1,"method":"tools/call","params":{
        "name":"publish_site","arguments":{"request_id":"ci","files":[{"path":"index.html","text":"fixture"}]}
      }}' "$url/mcp" |
  jq -e '.result.structuredContent | .url == ("https://dev-aloop.kelos.dev/artifacts/" + .id)' >/dev/null

"${server[@]}" delete secret aloop-mcp
bash deploy.sh aloop
verify_credentials
test "$(header)" != "$first"
test "$(printf 'Authorization: %s\n' "$first" | curl -sS -H @- -X POST -o /dev/null -w '%{http_code}' "$url/mcp")" = 401

unset ALOOP_MCP_NAMESPACE
bash deploy.sh aloop
assert_disabled
