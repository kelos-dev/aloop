#!/usr/bin/env bash
set -euo pipefail

kubectl get secret aloop-credentials -o json | jq -e '.data | has("AGORA_TOKEN") | not' >/dev/null
kubectl exec deployment/aloop -- node -e '
  const assert = require("node:assert/strict");
  const config = require("/etc/aloop/aloop.json");
  assert.equal(config.agora_url, undefined);
  assert.doesNotMatch(config.prompt, /agora/i);
  assert.equal(process.env.AGORA_TOKEN, undefined);
'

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
