#!/usr/bin/env bash
set -euo pipefail

namespace=${1:?supply the dev namespace}
target=${2:?supply the Session namespace}
header=${3:?supply the staged Authorization file}

# Probe discovery with the exact header before distributing it to Sessions.
kubectl -n "$namespace" exec -i deployment/aloop -- node --input-type=module -e '
  import { readFileSync } from "node:fs";
  const response = await fetch("http://127.0.0.1:8080/mcp", {
    method: "POST",
    headers: {
      Authorization: readFileSync(0, "utf8"),
      Accept: "application/json, text/event-stream",
      "Content-Type": "application/json",
      "MCP-Protocol-Version": "2025-11-25",
    },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" }),
    signal: AbortSignal.timeout(5000),
  });
  if (!response.ok) throw Error("MCP discovery failed with HTTP " + response.status);
  const { result } = await response.json();
  if (result?.tools.map(tool => tool.name).sort().join(",") !== "notify_owner,publish_site") {
    throw Error("Expected only notify_owner and publish_site from Aloop MCP");
  }
' < "$header"

# Take ownership of Authorization even if kubectl-create provisioned the dedicated Secret.
if ! kubectl -n "$target" create secret generic aloop-mcp-headers --from-file="$header" --dry-run=client -o json |
    kubectl -n "$target" apply --server-side --force-conflicts --field-manager=aloop-mcp -f - 2>/dev/null; then
  echo "Could not store aloop-mcp-headers in $target" >&2
  exit 1
fi
