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

kubectl exec -i deployment/aloop -- node --input-type=module <<'NODE'
import assert from "node:assert/strict";

const response = await fetch("http://aloop-agora/mcp", {
  method: "POST",
  headers: {
    Authorization: `Bearer ${process.env.AGORA_TOKEN}`,
    Accept: "application/json, text/event-stream",
    "Content-Type": "application/json",
    "MCP-Protocol-Version": "2025-11-25",
  },
  body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "list_agents", arguments: {} } }),
  signal: AbortSignal.timeout(5000),
});
assert.equal(response.status, 200);
const { self, agents } = (await response.json()).result.structuredContent;
assert.equal(self, "aloop");
assert.ok(agents.some(agent => agent.handle === "probe"));
NODE

# Exercise both packaged binaries without creating test mailboxes on the dev server.
kubectl exec -i deployment/aloop -- sh -eu <<'SH'
dir=$(mktemp -d)
export AGORA_DATA="$dir/test.db" AGORA_ADDR=127.0.0.1:18081
export AGORA_REGISTRATION=token AGORA_ENROLLMENT_TOKEN=fixture
agora-server &
pid=$!
trap 'kill "$pid"; wait "$pid"; rm -rf "$dir"' EXIT
url="http://$AGORA_ADDR"
for i in $(seq 1 20); do
  if node -e 'fetch(process.argv[1]).then(r => process.exit(r.ok ? 0 : 1)).catch(() => process.exit(1))' "$url/healthz"; then break; fi
  sleep 1
done
for session in alpha beta; do
  agora mcp --server "$url" --state-dir "$dir/$session" </dev/null
done
unset AGORA_ENROLLMENT_TOKEN
agora mcp --server "$url" --state-dir "$dir/alpha" </dev/null
node - "$dir" <<'NODE'
const fs = require('node:fs');
const assert = require('node:assert/strict');
function handle(name) {
  const dir = process.argv[2] + '/' + name;
  const files = fs.readdirSync(dir);
  assert.equal(files.length, 1);
  const mailbox = JSON.parse(fs.readFileSync(dir + '/' + files[0]));
  assert.match(mailbox.handle, /^agent-/);
  return mailbox.handle;
}
assert.notEqual(handle('alpha'), handle('beta'));
NODE
SH
