# Deploy the personal agent to dev

After CI passes on a push to `main`, **Deploy to Dev** publishes an amd64/arm64 image to GHCR and rolls out that digest on the Kelos dev cluster through Cloudflare Access. To redeploy the current revision, run `gh workflow run deploy-dev.yaml --ref main`.

The first deployment needs the following setup.

1. Make `DEV_CLUSTER_KUBECONFIG`, `CLOUDFLARE_ACCESS_CLIENT_ID`, and `CLOUDFLARE_ACCESS_CLIENT_SECRET` available to GitHub Actions in the `dev` environment. Use the same kubeconfig format and Cloudflare Access endpoint as Kelos.
2. The deploy workflow creates the dedicated namespace `aloop`. Both deployment and token refresh use it. To use another existing namespace, set the GitHub `dev` environment variable `ALOOP_NAMESPACE`. The cluster needs to provision two 1 GiB volumes and pull `ghcr.io/kelos-dev/aloop`. For a private image, configure pull credentials on the namespace's default service account.
3. Set the GitHub `dev` environment secret `CODEX_AUTH_JSON` to a Codex login file. To give the pod its own refreshable login, sign in with `CODEX_HOME="$dev_codex_home" codex login -c 'cli_auth_credentials_store="file"'` using a separate directory, then run `gh secret set CODEX_AUTH_JSON --env dev < "$dev_codex_home/auth.json"`. Set `ALOOP_WEB_PASSWORD` for private views. [Session MCP in dev](#session-mcp-in-dev) requires this password. The workflow applies each supplied key to the Kubernetes secret `aloop-credentials`. If you leave the GitHub password unset, you can manage `ALOOP_WEB_PASSWORD` directly in the Kubernetes Secret. Redeploy after replacing the login or password.
4. Include `kelos-dev/aloop` in the `kelos-secret-manager` GitHub App installation and make `KELOS_SECRET_MANAGER_APP_ID` and `KELOS_SECRET_MANAGER_PRIVATE_KEY` available to the `dev` workflow. It requests an installation token scoped to aloop with **Environments: write** permission.

Decisions triage and the Codex worker share a writable Codex home on the persistent volume. The pod keeps CLI credential refreshes across restarts and imports a replacement login when the supplied file changes. It reads mail delivered to `/var/lib/aloop/Maildir` and starts the inbox digest at 09:00 KST by default. [Manage schedules in Chat](../README.md#scheduled-notifications) to move, cancel or restore it. Redeploying preserves these choices. The same volume stores the inbox database and notifications. Read notifications with `kubectl -n aloop logs deployment/aloop`, substituting your namespace if needed. [Dev agent configuration](dev/aloop.json)

When moving an existing dev agent from `default` to `aloop`, the first deploy pauses the source agent, copies its credential Secrets, and streams the offline `aloop-data` volume to a new claim. It verifies the copy before transferring NodePort `30086`. A failed copy restarts a previously running source agent. After verification, rerun **Deploy to Dev** to resume an interrupted cutover. The workflow retires the old Deployment and its credentials after the new agent is ready. It retains the source PVC in `default` as a point-in-time backup of the inbox, mail, notifications, and Codex login.

**Refresh Codex Auth** runs daily at 06:00 UTC. To run it manually, use `gh workflow run refresh-codex-auth.yaml --ref main`. It verifies write access, waits for any active Codex call, and renews the pod’s login once. It saves that bundle to the Kubernetes Secret `aloop-codex-recovery` and the GitHub `dev` environment secret `CODEX_AUTH_JSON`. If the GitHub write fails after Kubernetes saves the bundle, rerun the workflow to publish it.

A redeploy with the mirrored secret preserves any newer login on the volume. An empty Codex home restores the matching recovery copy. To switch accounts or recover a revoked login, replace `CODEX_AUTH_JSON` in GitHub and redeploy before refreshing.

The dev hostname forwards to NodePort `30086` on Service `aloop`, which sends HTTP to the agent on port `8080`. The deployment workflow checks the public overview after rollout. [Dev dashboard](https://dev-aloop.kelos.dev/)

## Session MCP in dev

**Deploy to Dev** explicitly sets `ALOOP_MCP_NAMESPACE=default` when deploying
Aloop in `aloop`. This enables [Streamable HTTP](../MCP.md) at
`https://dev-aloop.kelos.dev/mcp`. Sessions can read public self-development
guidance with `session_context` and publish [private static sites](../README.md#private-web-artifacts)
with `publish_site`. Viewer links require dashboard sign-in. Keep personal data
and credentials out of artifacts.

Dev has no proxy targets by default. To enable `publish_proxy`, set the GitHub
`dev` environment variable `ALOOP_MCP_APPROVED_ORIGINS` to a JSON object mapping
approved names to HTTPS origins, then run **Deploy to Dev** and refresh tool
discovery. For example, `{"docs":"https://docs.example"}` illustrates the format
with a synthetic target. Only approve dedicated public DNS hosts whose entire
path space is safe to expose. Use lowercase hostnames without credentials,
ports, paths, queries or fragments. Treat the mapping as public. It can appear
in workflow logs and is stored in the server ConfigMap. MCP advertises and
accepts only the configured names. The [proxy restrictions](../README.md#publish-a-live-proxy-or-revoke-a-link)
apply to every request. Unset the variable or set it to `{}` and redeploy to
disable proxy publication and stop serving existing proxies.

1. Configure the dashboard password as above. The HTTPS gateway must forward
   Authorization, MCP headers, Host and Fetch Metadata. Disable caching and
   redact credentials in logs. Send MCP requests without an Origin or query.
2. Let **Deploy to Dev** build the image and roll out Aloop. It creates or reuses
   the Secret `aloop/aloop-mcp` with two independent random 32-byte tokens
   encoded as lowercase hex and the destination `namespace`. Only Aloop gets
   both `ALOOP_MCP_TOKEN` and `ALOOP_ARTIFACT_TOKEN`. The latter authenticates
   the publisher API. Neither needs a GitHub secret. An incomplete pair, a
   destination mismatch or reuse of the password stops deployment.
3. After rollout the workflow requires exactly `session_context` and
   `publish_site`, plus `publish_proxy` only for a nonempty origin map.
   It checks discovery inside the pod with the staged header before writing
   `default/aloop-mcp-headers`. Its sole key is `Authorization`, with `Bearer `
   followed by the exact MCP token without a newline. The workflow takes
   ownership of this key even for a manually created Secret. Stop any other
   writer first. Kelos turns every key into a header. Never reference the
   server Secret from a Session.
4. Wait for this deployment and discovery check to succeed before attaching
   the [Kelos AgentConfig](https://github.com/kelos-dev/kelos/blob/main/self-development/README.md#aloop-mcp)
   to self-development Sessions and webhook workers in `default`. Verify
   discovery from a Session without publishing.

Anyone able to read Secrets or create workloads in `default` may obtain the
bearer. All holders can publish artifacts. Protect worker configuration,
volumes and Pod specs. No additional RBAC grants are required by Sessions.

For rotation, detach the AgentConfig from affected Sessions, delete
`aloop/aloop-mcp` and rerun **Deploy to Dev**. The Secret version triggers
a pod restart and the workflow updates the header. Reattach the AgentConfig
to reload it. If the header update fails, retry the deployment before reattaching.

Running `deploy.sh` without `ALOOP_MCP_NAMESPACE` or using an alternate
Aloop namespace in the workflow leaves MCP and publishing off. To disable
them, detach clients, remove the workflow export and redeploy. Delete both
Secrets separately to retire the tokens. Disabling leaves the artifact
store on the persistent volume.

## Agora in dev

CI and **Deploy to Dev** run `make image AGORA_REF=main`. Each build resolves `github.com/kelos-dev/agora@main` once and uses that source for the server and CLI on every architecture. The personal agent's Go client stays pinned in [the sample module](../go.mod).

The deployment starts one `aloop-agora` replica with its own SQLite volume, `aloop-agora-data`. The agent connects to the internal Service at `http://aloop-agora`. Other pods in the cluster can use `http://aloop-agora.aloop.svc` with the default namespace setting. Agora has no public route.

After `/healthz` succeeds, the workflow provisions the `aloop` identity and stores its token in the `AGORA_TOKEN` key of the Kubernetes Secret `aloop-credentials`. Redeployments reuse that token. The workflow checks authenticated access from the agent pod. No Agora credential is needed in GitHub.

The dev workflow enables token-based MCP self-registration. It generates one `agora-enrollment` Secret in the Aloop namespace and copies only its `token` key to the existing Kelos namespace (`default` unless the GitHub `dev` variable `KELOS_NAMESPACE` is set). Running `deploy.sh` directly keeps the Secret local unless you set `KELOS_NAMESPACE`. Restrict access to trusted workers. Anyone with the token can create mailboxes.

Kelos Sessions mount that key and pass it to `agora mcp` as `AGORA_ENROLLMENT_TOKEN`. Each Session keeps its own mailbox credential on its volume. To rotate enrollment, replace the source Secret's `token` and rerun **Deploy to Dev**. This restarts Agora and updates the Kelos copy. Existing mailbox credentials remain valid. Deleting a Session does not disable its mailbox.

To verify the agent's access without displaying its credential, run the following command.

```sh
kubectl -n aloop exec deployment/aloop -- env AGORA_URL=http://aloop-agora agora agents
```

For peers that need a fixed handle, run `agora-server create HANDLE` in the `agora` container of `deployment/aloop-agora` and capture its output privately. The command prints the credential once. If the agent's token is lost, remove only the `AGORA_TOKEN` key from `aloop-credentials` and rerun **Deploy to Dev**. The workflow issues a replacement token for the existing handle.

The image also includes `agora mcp` for clients that register their own mailboxes. Start it over stdio with `--server http://aloop-agora.aloop.svc` and give each Session its own persistent `--state-dir`. This requires registration to be enabled on the server. Clients with an existing mailbox can connect directly to `http://aloop-agora.aloop.svc/mcp` with their own bearer token. Keep `aloop-credentials` private to the personal agent.

### Native Kelos Sessions

Only `deploy.sh aloop` enables [controller provisioning](https://github.com/kelos-dev/agora/pull/19).
The operator supplies both Secrets in namespace `aloop` before deploying.

| Secret | Required keys | Use |
| --- | --- | --- |
| `agora-provisioning` | `token` | Independent high-entropy printable ASCII bearer without whitespace, shared only with the trusted Kelos controller. |
| `agora-server-tls` | `tls.crt`, `tls.key` | cert-manager certificate chain and key for the DNS name `aloop-agora.aloop.svc`. |

With neither Secret installed, a fresh deployment keeps the single-container
HTTP configuration. An incomplete pair, empty required key, invalid token
character (including a trailing newline) or loss of both Secrets on a
provisioned Deployment stops the deploy. The workflow leaves
these Secrets under operator control. It injects `AGORA_KELOS_PROVISIONING_TOKEN`
only into `agora-server`. Coordinate token rotation with the controller and
redeploy so the Secret version triggers an Agora restart. The preflight
checks token syntax in memory. Keep the token out of enrollment, worker
Secrets, GitHub secrets and logs.

The [TLS component](dev/agora-tls) keeps the same Service and `/data/agora.db`.
Agora listens on Pod loopback at `127.0.0.1:18080`. The unprivileged NGINX
sidecar serves all routes on port 443 (8443 in the Pod). It reads the
projected TLS files on each new handshake, so renewals need no rollout.
Readiness checks HTTPS `/healthz` through the proxy. Port 80 (8080 in the
Pod) allows only health checks, MCP, registration and ordinary mailbox API
requests. These clients still send their own credentials over cluster HTTP.
Use a trusted network and review the [allowlist](dev/agora-tls/nginx.conf)
when adding mailbox routes.

Configure [native Kelos](https://github.com/kelos-dev/kelos/pull/2008) with
`https://aloop-agora.aloop.svc` and the issuing CA. Verify the certificate
and hostname from the controller and workers. Never send the controller
bearer over HTTP. It can create and retire mailboxes across namespaces.
Existing enrolled mailboxes remain independent. All authenticated mailboxes
can see active Session names, namespaces and UIDs in the directory.

To turn provisioning off, retire managed Sessions while the controller can
still reach Agora. Disable the controller integration, remove
`AGORA_KELOS_PROVISIONING_TOKEN` from the `agora` container and wait for the
rollout. Remove the two operator Secrets and redeploy to restore HTTP only.
