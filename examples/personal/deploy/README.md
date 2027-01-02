# Deploy the personal agent to dev

After CI passes on a push to `main`, **Deploy to Dev** publishes an amd64/arm64 image to GHCR and rolls out that digest on the Kelos dev cluster through Cloudflare Access. To redeploy the current revision, run `gh workflow run deploy-dev.yaml --ref main`.

The first deployment needs the following setup.

1. Make `DEV_CLUSTER_KUBECONFIG`, `CLOUDFLARE_ACCESS_CLIENT_ID`, and `CLOUDFLARE_ACCESS_CLIENT_SECRET` available to GitHub Actions in the `dev` environment. Use the same kubeconfig format and Cloudflare Access endpoint as Kelos.
2. The deploy workflow creates the dedicated namespace `aloop`. Both deployment and token refresh use it. To use another existing namespace, set the GitHub `dev` environment variable `ALOOP_NAMESPACE`. The cluster needs to provision one 1 GiB volume and pull `ghcr.io/kelos-dev/aloop`. For a private image, configure pull credentials on the namespace's default service account.
3. Set the GitHub `dev` environment secret `CODEX_AUTH_JSON` to a Codex login file. To give the pod its own refreshable login, sign in with `CODEX_HOME="$dev_codex_home" codex login -c 'cli_auth_credentials_store="file"'` using a separate directory, then run `gh secret set CODEX_AUTH_JSON --env dev < "$dev_codex_home/auth.json"`. Set `ALOOP_WEB_PASSWORD` for private views. [Session MCP in dev](#session-mcp-in-dev) requires this password. The workflow applies each supplied key to the Kubernetes secret `aloop-credentials`. If you leave the GitHub password unset, you can manage `ALOOP_WEB_PASSWORD` directly in the Kubernetes Secret. Redeploy after replacing the login or password.
4. Include `kelos-dev/aloop` in the `kelos-secret-manager` GitHub App installation and make `KELOS_SECRET_MANAGER_APP_ID` and `KELOS_SECRET_MANAGER_PRIVATE_KEY` available to the `dev` workflow. It requests an installation token scoped to aloop with **Environments: write** permission.

Decisions triage, the Codex worker and [cached web search](../README.md#web-search) share a writable Codex home on the persistent volume. Dev enables search for Chat and user-scheduled summaries. Keep global instruction files out of that directory so the startup check passes. The pod keeps CLI credential refreshes across restarts and imports a replacement login when the supplied file changes. It reads mail delivered to `/var/lib/aloop/Maildir` and starts the inbox digest at 09:00 KST by default. [Manage schedules in Chat](../README.md#scheduled-notifications) to move, cancel or restore it. Redeploying preserves these choices. The same volume stores the inbox database and notifications. Read notifications with `kubectl -n aloop logs deployment/aloop`, substituting your namespace if needed. [Dev agent configuration](dev/aloop.json)

When moving an existing dev agent from `default` to `aloop`, the first deploy pauses the source agent, copies its credential Secrets, and streams the offline `aloop-data` volume to a new claim. It verifies the copy before transferring NodePort `30086`. A failed copy restarts a previously running source agent. After verification, rerun **Deploy to Dev** to resume an interrupted cutover. The workflow retires the old Deployment and its credentials after the new agent is ready. It retains the source PVC in `default` as a point-in-time backup of the inbox, mail, notifications, and Codex login.

**Refresh Codex Auth** runs daily at 06:00 UTC. To run it manually, use `gh workflow run refresh-codex-auth.yaml --ref main`. It verifies write access, waits for any active Codex call, and renews the pod’s login once. It saves that bundle to the Kubernetes Secret `aloop-codex-recovery` and the GitHub `dev` environment secret `CODEX_AUTH_JSON`. If the GitHub write fails after Kubernetes saves the bundle, rerun the workflow to publish it.

A redeploy with the mirrored secret preserves any newer login on the volume. An empty Codex home restores the matching recovery copy. To switch accounts or recover a revoked login, replace `CODEX_AUTH_JSON` in GitHub and redeploy before refreshing.

The dev hostname forwards to NodePort `30086` on Service `aloop`, which sends HTTP to the agent on port `8080`. The deployment workflow checks the public overview after rollout. [Dev dashboard](https://dev-aloop.kelos.dev/)

## Session MCP in dev

**Deploy to Dev** explicitly sets `ALOOP_MCP_NAMESPACE=default` when deploying
Aloop in `aloop`. This enables [Streamable HTTP](../MCP.md) at
`https://dev-aloop.kelos.dev/mcp`. Sessions can read public self-development
guidance with `session_context`, the only tool on this endpoint. Running
`deploy.sh` without `ALOOP_MCP_NAMESPACE` or using an alternate Aloop
namespace in the workflow leaves MCP off.

Dev omits `artifacts`. Both the publisher API and the viewer are unavailable,
including for existing links. Aloop leaves `inbox.db.artifacts` on the
persistent volume untouched. The workflow ignores `ALOOP_MCP_APPROVED_ORIGINS`
and leaves any stored publisher key in place without injecting it into the Pod.
The [personal sample](../README.md#private-web-artifacts) supports opting in
to artifacts separately.

1. Configure the dashboard password as above. The HTTPS gateway must forward
   Authorization, MCP headers, Host and Fetch Metadata. Disable caching and
   redact credentials in logs. Send MCP requests without an Origin or query.
2. Let **Deploy to Dev** build the image and roll out Aloop. It creates or reuses
   the Secret `aloop/aloop-mcp` with a random 32-byte `ALOOP_MCP_TOKEN`
   encoded as lowercase hex and the destination `namespace`. A malformed
   token, a destination mismatch or reuse of the password stops deployment.
3. After rollout the workflow requires exactly `session_context`.
   It checks discovery inside the pod with the staged header before writing
   `default/aloop-mcp-headers`. Its sole key is `Authorization`, with `Bearer `
   followed by the exact MCP token without a newline. The workflow takes
   ownership of this key even for a manually created Secret. Stop any other
   writer first. Kelos turns every key into a header. Never reference the
   server Secret from a Session.
4. After rollout, configure the Session AgentConfig in `default` to use
   the dev MCP endpoint and `aloop-mcp-headers`. Verify that authenticated
   `tools/list` from a Session returns only `session_context`.

Anyone able to read Secrets or create workloads in `default` may obtain the
bearer. Protect worker configuration, volumes and Pod specs. No additional
RBAC grants are required by Sessions.

For rotation, detach the AgentConfig from affected Sessions, replace only
`ALOOP_MCP_TOKEN` in `aloop/aloop-mcp` and rerun **Deploy to Dev**. The Secret
version triggers a pod restart and the workflow updates the header. Reattach
the AgentConfig to reload it. If the header update fails, retry the deployment
before reattaching.

## Agora in dev

The dev agent has no Agora mailbox configured. It does not receive, acknowledge
or send messages, register messaging tools or provision a mailbox credential.
An existing `AGORA_TOKEN` in `aloop-credentials` stays in the Secret and is
not injected into the Pod.

Omitting `agora_url` stops new deliveries. Pausing previously collected
signals also requires an image with support for pausing inbox sources.
These signals remain visible in the inbox with their deferrals intact.
They cannot wake the worker or join other work while the mailbox is disabled.

Kelos Sessions use a separately managed `aloop-agora` service. Its operator
manages TLS, provisioning, storage and any `agora-enrollment` Secrets needed
by the server and its clients. Aloop rollouts leave these resources alone.
The image still packages the Agora CLI and server for independent use.

Do not prune the shared resources or apply the HTTP-only `agora.yaml` to
a server with operator-managed TLS. Keep `prepare-enrollment.sh` out of
the application rollout. It writes enrollment Secrets and adds a patch
that requires the `aloop-agora` Deployment in the working Kustomization.
Running it in `deploy/dev` would leave the application overlay unable to build.
