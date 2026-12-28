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
reject_deploy '64-digit hex ALOOP_MCP_TOKEN'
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
      keys == ["ALOOP_MCP_TOKEN","namespace"] and
      $header == ("Bearer " + (.ALOOP_MCP_TOKEN | @base64d))' >/dev/null
}
verify_credentials
first=$(header)
mcp() {
  local request
  request=$(jq -cn --arg method "$1" --argjson params "$2" '{jsonrpc:"2.0",id:1,method:$method,params:$params}')
  printf 'Authorization: %s\n' "$first" |
    curl -fsS -H @- -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
      -H 'MCP-Protocol-Version: 2025-11-25' -d "$request" "$url/mcp"
}
assert_context_only() {
  mcp tools/list '{}' | jq -e '[.result.tools[].name] == ["session_context"]' >/dev/null
  mcp tools/call '{"name":"session_context","arguments":{}}' |
    jq -e '.result.structuredContent.guidance |
      contains("Kelos self-development") and (test("artifact|publish|agora"; "i") | not)' >/dev/null
  for tool in notify_owner publish_site publish_proxy; do
    mcp tools/call "{\"name\":\"$tool\",\"arguments\":{}}" |
      jq -e '.error.message | contains("unknown tool")' >/dev/null
  done
  "${server[@]}" exec deployment/aloop -- node -e '
    const assert = require("node:assert/strict");
    const config = require("/etc/aloop/aloop.json");
    assert.equal(config.artifacts, undefined);
    assert.equal(config.agora_url, undefined);
    assert.equal(process.env.ALOOP_ARTIFACT_TOKEN, undefined);
    assert.equal(process.env.AGORA_TOKEN, undefined);
  '
  test "$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$url/api/artifacts")" = 404
  test "$(curl -sS -o /dev/null -w '%{http_code}' "$url/artifacts/0123456789abcdef0123456789abcdef")" = 404
}
assert_context_only

# Stored keys and a configured origin must not restore either integration.
"${server[@]}" patch secret aloop-mcp --type=merge -p '{"stringData":{"ALOOP_ARTIFACT_TOKEN":"publisher-fixture"}}'
"${server[@]}" patch secret aloop-credentials --type=merge -p '{"stringData":{"AGORA_TOKEN":"mailbox-fixture"}}'
"${server[@]}" exec deployment/aloop -- sh -ec 'test ! -e inbox.db.artifacts && printf fixture > inbox.db.artifacts'
ALOOP_MCP_APPROVED_ORIGINS='{"docs":"https://docs.example"}' bash deploy.sh aloop
test "$(header)" = "$first"
assert_context_only
test "$("${server[@]}" get secret aloop-mcp -o jsonpath='{.data.ALOOP_ARTIFACT_TOKEN}' | base64 -d)" = publisher-fixture
test "$("${server[@]}" get secret aloop-credentials -o jsonpath='{.data.AGORA_TOKEN}' | base64 -d)" = mailbox-fixture
test "$("${server[@]}" exec deployment/aloop -- cat inbox.db.artifacts)" = fixture

"${server[@]}" delete secret aloop-mcp
bash deploy.sh aloop
verify_credentials
test "$(header)" != "$first"
test "$(printf 'Authorization: %s\n' "$first" | curl -sS -H @- -X POST -o /dev/null -w '%{http_code}' "$url/mcp")" = 401

unset ALOOP_MCP_NAMESPACE
bash deploy.sh aloop
assert_disabled
