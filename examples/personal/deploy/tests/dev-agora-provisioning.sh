#!/usr/bin/env bash
set -euo pipefail

# Run after the ordinary mailbox and MCP tests in the disposable kind cluster.
unset CODEX_AUTH_JSON ALOOP_WEB_PASSWORD
directory=$(mktemp -d)
forward=
cleanup() {
  if [[ -n $forward ]]; then kill "$forward" 2>/dev/null || true; fi
  rm -rf "$directory"
}
trap cleanup EXIT
reject_deploy() {
  if bash deploy.sh aloop > "$directory/deploy.log" 2>&1; then
    echo 'Accepted incomplete Agora provisioning' >&2
    exit 1
  fi
  grep -Fq 'Agora provisioning requires' "$directory/deploy.log"
}

host=aloop-agora.aloop.svc
install_certificate() {
  openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=$host" -addext "subjectAltName=DNS:$host" \
    -keyout "$directory/key" -out "$directory/cert" 2>/dev/null
  kubectl create secret tls agora-server-tls --cert="$directory/cert" --key="$directory/key" \
    --dry-run=client -o yaml | kubectl apply -f -
}

claim=$(kubectl get pvc aloop-agora-data -o jsonpath='{.metadata.uid}')
kubectl create secret generic agora-provisioning --from-literal=token=controller-fixture
reject_deploy
kubectl delete secret agora-provisioning
install_certificate
reject_deploy
for invalid in '' $'controller-fixture\n'; do
  kubectl create secret generic agora-provisioning --from-literal="token=$invalid"
  reject_deploy
  kubectl delete secret agora-provisioning
done
kubectl create secret generic agora-provisioning --from-literal=token=controller-fixture
ALOOP_MCP_NAMESPACE=default bash deploy.sh aloop
test "$(kubectl get pvc aloop-agora-data -o jsonpath='{.metadata.uid}')" = "$claim"
bash check-agora.sh aloop | grep -q '^probe[[:space:]]'
kubectl get service aloop-agora -o json | jq -e '
  .spec.type == "ClusterIP" and ([.spec.ports[] | [.name,.port,.targetPort]] | sort ==
    [["http",80,"http"],["https",443,"https"]])' >/dev/null
kubectl get deployment aloop-agora aloop -o json | jq -e '
  [.items[].spec.template.spec.containers[] | .name as $container | .env[]? |
    select(.valueFrom.secretKeyRef.name == "agora-provisioning") |
    [$container,.name,.valueFrom.secretKeyRef.key]] == [["agora","AGORA_KELOS_PROVISIONING_TOKEN","token"]]' >/dev/null
pod_ip=$(kubectl get pod -l app.kubernetes.io/name=aloop-agora -o jsonpath='{.items[0].status.podIP}')
kubectl exec deployment/aloop -- node -e '
  fetch("http://" + process.argv[1] + ":18080/healthz", {signal: AbortSignal.timeout(3000)})
    .then(() => process.exit(1), () => process.exit(0))' "$pod_ip"

kubectl port-forward service/aloop-agora 18080:80 18443:443 > "$directory/forward.log" &
forward=$!
http=http://127.0.0.1:18080
https=https://$host:18443
request=(curl --noproxy '*' --silent --show-error --max-time 5 --path-as-is
  --resolve "$host:18443:127.0.0.1" --cacert "$directory/cert")
expect() {
  local expected=$1 status
  shift
  status=$("${request[@]}" -o "$directory/body" -w '%{http_code}' "$@")
  if [[ $status != "$expected" ]]; then
    echo "Expected HTTP $expected, got $status" >&2
    exit 1
  fi
}
"${request[@]}" --retry 10 --retry-all-errors --retry-delay 1 -f "$https/healthz"
expect 204 "$http/healthz"
path=/v1/kelos/sessions/test-uid
for method in PUT DELETE; do
  expect 404 -X "$method" "$http$path"
  expect 401 -X "$method" "$https$path"
done
for target in "$path" /v1/future /v1//agents /v1/%61gents /v1/messages/../agents \
    '/v1/inbox?_method=DELETE' 'http://aloop-agora/v1/agents'; do
  expect 404 --request-target "$target" "$http/"
done
expect 404 "$https//healthz"
expect 401 "$http/v1/messages/msg_test"
expect 401 "$http/v1/conversations/c_test/messages?limit=1"
for route in register messages deliveries/d_test/ack; do
  expect 401 -X POST "$http/v1/$route"
done
expect 403 -X POST -H 'Origin: https://other.example' "$http/v1/register"

hash=$(printf mailbox-fixture | sha256sum | cut -d ' ' -f 1)
binding=$(jq -cn --arg hash "$hash" '{namespace:"ci",name:"test",token_hash:$hash}')
controller=(-H 'Authorization: Bearer controller-fixture')
mailbox=(-H 'Authorization: Bearer mailbox-fixture')
expect 201 -X PUT "${controller[@]}" --json "$binding" "$https$path"
expect 200 -X PUT "${controller[@]}" --json "$binding" "$https$path"
expect 200 "${mailbox[@]}" "$http/v1/agents"
jq -e 'any(.[]; .kelos_session.uid == "test-uid")' "$directory/body" >/dev/null
expect 200 "${mailbox[@]}" "$http/v1/inbox?after=0&limit=10"
expect 204 "${mailbox[@]}" --json '{"wait_seconds":1}' "$http/v1/deliveries/receive"
for origin in "$http" "$https"; do
  expect 200 "${mailbox[@]}" -H 'Accept: application/json, text/event-stream' -H 'MCP-Protocol-Version: 2025-11-25' \
    --json '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_agents","arguments":{}}}' "$origin/mcp"
  jq -e '.result.structuredContent.self | startswith("agent-")' "$directory/body" >/dev/null
done

# A new self-signed certificate must work on the same Pod once kubelet projects it.
install_certificate
"${request[@]}" --retry 90 --retry-all-errors --retry-delay 2 --no-show-error -f "$https/healthz"
expect 204 -X DELETE "${controller[@]}" "$https$path"
expect 401 "${mailbox[@]}" "$https/v1/agents"
kubectl logs deployment/aloop-agora -c agora-tls > "$directory/proxy.log"
if grep -Eq 'fixture|test-uid|/healthz' "$directory/proxy.log"; then exit 1; fi

kubectl delete secret agora-provisioning agora-server-tls
reject_deploy
