# Publish Aloop artifacts from a Kelos Session

The optional `aloop-artifact-mcp` command runs inside the Session over stdio.
It reads the selected files locally and uploads them directly to the
[private artifact API](../personal/README.md#private-web-artifacts).
Only paths or an origin name go through the model. No extra listener is needed.

## Install and enable

1. [Enable artifacts](../personal/README.md#configure-the-server) on an HTTPS
   dashboard reachable by both the worker and the viewer. Configure any live
   origins there. The example uses the name `docs`.
2. Build from a trusted Aloop checkout with Go 1.25 or later. Set `GOARCH` to
   the worker architecture. The worker needs Linux with `openat2` permitted
   (kernel 5.6 or later) and CA certificates for the dashboard.

   ```sh
   make build-artifact-mcp GOARCH=amd64
   ```

   Include the binary in your Kelos worker image. For example, extend your
   usual Codex worker image with this line using the repository as build context.

   ```dockerfile
   COPY --chmod=0755 bin/aloop-artifact-mcp /usr/local/bin/aloop-artifact-mcp
   ```

3. In the Session namespace, provision the Secret `aloop-artifact-publisher`
   with key `token` containing the server's exact `ALOOP_ARTIFACT_TOKEN`
   (at least 32 printable ASCII characters, no spaces or newline). Keep it out
   of source control, arguments, logs and the site. Never give the publisher
   the dashboard password.

   **Only enable this for trusted workers and workspaces.** Kelos resolves
   `secretKeyRef` into the worker's MCP configuration. Protect the Pod,
   configuration and Session volume accordingly. Anyone with the token can
   use the HTTP API to create and delete any artifact. MCP exposes no delete tool.
4. Set `ALOOP_BASE_URL` in [agentconfig.yaml](agentconfig.yaml) to the
   dashboard HTTPS origin without credentials, path, query or fragment.
   Apply the AgentConfig in the Session namespace and add the following
   fields to `spec.worker` in your Session manifest before creating the
   Session. Keep your credentials and workspace settings and use the image
   containing the binary.

   ```sh
   kubectl apply -f examples/artifact-mcp/agentconfig.yaml
   ```

   ```yaml
   spec:
     worker:
       type: codex
       image: registry.example.com/kelos-codex:with-aloop
       agentConfigRefs:
         - name: aloop-artifacts
   ```

The AgentConfig creates `/workspace/aloop-site` and launches the command
without arguments. To use another stdio client, set the same three environment
variables, create the dedicated directory first and run `bin/aloop-artifact-mcp`.
The command opens `ALOOP_SITE_ROOT` at startup. Use a clean absolute path,
keep the directory in place and write only publishable output there.
Never point it at a checkout, home directory or volume containing secrets.

## Use the tools

| Tool | Example arguments | Effect |
| --- | --- | --- |
| `publish_site` | `{"files":["index.html","assets/site.js"]}` | Upload exactly these files, preserving paths. |
| `publish_proxy` | `{"origin":"docs"}` | Create a live view by Aloop's configured name. The Session never fetches the origin. |

Include a root `index.html`. Use unique, slash-separated paths of at most
256 bytes with ASCII letters, digits, hyphens, underscores and dots. No segment
may start with a dot. Supported extensions are `.html`, `.css`, `.js`, `.svg`,
`.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`, `.ico`, `.woff` and `.woff2`.
The publisher rejects links, nested mounts, non-regular files, common sensitive
names such as `credentials.js` and uploads containing the publisher token.
Review the output for other secrets before publishing. The upload can contain
up to 128 files and must fit in 4 MiB including multipart overhead.

Both tools return the ID and the absolute viewer link in this format.

```json
{"id":"52b672776f1c406cbe1fd958cb32a3e0","url":"https://aloop.example.com/artifacts/52b672776f1c406cbe1fd958cb32a3e0"}
```

Open the link in a browser and sign in to Aloop. The usual
[viewing restrictions](../personal/README.md#viewing-limits) apply.
The publisher refuses redirects. HTTP 400 can indicate an unknown origin,
401 a token mismatch and 507 a full store. Ask an operator to revoke
unneeded artifacts through the HTTP API.

To exercise discovery, both tools and signed-in viewing against a temporary
local HTTPS dashboard with synthetic credentials, run this on Linux.

```sh
go test -count=1 -run '^TestArtifactStdio$' ./cmd/aloop-artifact-mcp
```
