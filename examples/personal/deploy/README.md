# Deploy the personal agent to dev

After CI passes on a push to `main`, **Deploy to Dev** publishes an amd64/arm64 image to GHCR and rolls out that digest on the Kelos dev cluster through Cloudflare Access. To redeploy the current revision, run `gh workflow run deploy-dev.yaml --ref main`.

The first deployment needs the following setup.

1. Make `DEV_CLUSTER_KUBECONFIG`, `CLOUDFLARE_ACCESS_CLIENT_ID`, and `CLOUDFLARE_ACCESS_CLIENT_SECRET` available to GitHub Actions in the `dev` environment. Use the same kubeconfig format and Cloudflare Access endpoint as Kelos.
2. The deploy workflow creates the dedicated namespace `aloop`. Both deployment and token refresh use it. To use another existing namespace, set the GitHub `dev` environment variable `ALOOP_NAMESPACE`. The cluster needs to provision two 1 GiB volumes and pull `ghcr.io/kelos-dev/aloop`. For a private image, configure pull credentials on the namespace's default service account.
3. Set the GitHub `dev` environment secret `CODEX_AUTH_JSON` to a Codex login file. To give the pod its own refreshable login, sign in with `CODEX_HOME="$dev_codex_home" codex login -c 'cli_auth_credentials_store="file"'` using a separate directory, then run `gh secret set CODEX_AUTH_JSON --env dev < "$dev_codex_home/auth.json"`. Optionally set `ALOOP_WEB_PASSWORD` for private views. The workflow applies each supplied key to the Kubernetes secret `aloop-credentials`. If you leave the GitHub password unset, you can manage `ALOOP_WEB_PASSWORD` directly in the Kubernetes Secret. Redeploy after replacing the login or password.
4. Include `kelos-dev/aloop` in the `kelos-secret-manager` GitHub App installation and make `KELOS_SECRET_MANAGER_APP_ID` and `KELOS_SECRET_MANAGER_PRIVATE_KEY` available to the `dev` workflow. It requests an installation token scoped to aloop with **Environments: write** permission.

Decisions triage and the Codex worker share a writable Codex home on the persistent volume. The pod keeps CLI credential refreshes across restarts and imports a replacement login when the supplied file changes. It reads mail delivered to `/var/lib/aloop/Maildir` and starts the inbox digest at 09:00 KST by default. [Manage schedules in Chat](../README.md#scheduled-notifications) to move, cancel or restore it. Redeploying preserves these choices. The same volume stores the inbox database and notifications. Read notifications with `kubectl -n aloop logs deployment/aloop`, substituting your namespace if needed. [Dev agent configuration](dev/aloop.json)

When moving an existing dev agent from `default` to `aloop`, the first deploy pauses the source agent, copies its credential Secrets, and streams the offline `aloop-data` volume to a new claim. It verifies the copy before transferring NodePort `30086`. A failed copy restarts a previously running source agent. After verification, rerun **Deploy to Dev** to resume an interrupted cutover. The workflow retires the old Deployment and its credentials after the new agent is ready. It retains the source PVC in `default` as a point-in-time backup of the inbox, mail, notifications, and Codex login.

**Refresh Codex Auth** runs daily at 06:00 UTC. To run it manually, use `gh workflow run refresh-codex-auth.yaml --ref main`. It verifies write access, waits for any active Codex call, and renews the pod’s login once. It saves that bundle to the Kubernetes Secret `aloop-codex-recovery` and the GitHub `dev` environment secret `CODEX_AUTH_JSON`. If the GitHub write fails after Kubernetes saves the bundle, rerun the workflow to publish it.

A redeploy with the mirrored secret preserves any newer login on the volume. An empty Codex home restores the matching recovery copy. To switch accounts or recover a revoked login, replace `CODEX_AUTH_JSON` in GitHub and redeploy before refreshing.

The dev hostname forwards to NodePort `30086` on Service `aloop`, which sends HTTP to the agent on port `8080`. The deployment workflow checks the public overview after rollout. [Dev dashboard](https://dev-aloop.kelos.dev/)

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

For peers that need a fixed handle, run `agora-server create HANDLE` inside `deployment/aloop-agora` and capture its output privately. The command prints the credential once. If the agent's token is lost, remove only the `AGORA_TOKEN` key from `aloop-credentials` and rerun **Deploy to Dev**. The workflow issues a replacement token for the existing handle.

The image also includes `agora mcp` for clients that register their own mailboxes. Start it over stdio with `--server http://aloop-agora.aloop.svc` and give each Session its own persistent `--state-dir`. This requires registration to be enabled on the server. Clients with an existing mailbox can connect directly to `http://aloop-agora.aloop.svc/mcp` with their own bearer token. Keep `aloop-credentials` private to the personal agent.
