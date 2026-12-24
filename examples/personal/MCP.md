# Aloop MCP for Kelos Sessions

The personal application serves Streamable HTTP at `/mcp` on its existing
listener. The Go MCP SDK runs statelessly. Each request authenticates
independently. Only enable this endpoint for trusted workers. Anyone with
the token can send notifications to the owner, read the same shared guidance
and publish artifacts when configured.

## What a Session can do

| Tool | Availability and behavior |
| --- | --- |
| `session_context` | Only when `mcp.shared_context` contains nonblank text. Returns exactly that text as `guidance`. |
| `notify_owner` | Available whenever MCP is enabled. Send a `message` of up to 4096 bytes to the Aloop owner. Returns only an acknowledgement. |
| `publish_site` | Requires `artifacts`. Submit a static site and get its ID and private viewer URL. |
| `publish_proxy` | Requires a named proxy in `artifacts.origins`. Supply its configured name to get an ID and private viewer URL. |

Each notification appears in the owner's Notifications and Chat with the
prefix **Kelos Session (MCP)**. Delivery confirms that Aloop saved the
notification. Posting it does not start a model request. When the owner
later asks a question, Aloop includes recent notifications as untrusted
text in the owner's chat model prompt. The shared bearer identifies
the integration, so claims about individual senders in a message are
unverified.

Sessions cannot choose recipients, read notifications, access the owner's
chat, inbox, profile or accounts, run agent tools, manage Kelos, or delete
artifacts. Tool inputs and results can enter model context and Session
history. Keep credentials, personal information and private links out of
the shared text and site files.

## Server setup

Build the application with `make build` from the repository root. Add these
fields to the [personal configuration](README.md) and run in continuous mode.

```json
{
  "web_listen": "127.0.0.1:8080",
  "mcp": {
    "public_origin": "https://aloop.example.com",
    "shared_context": "Use make build from the repo root. Project guide at https://guide.example.com"
  },
  "artifacts": {"origins": {"docs": "https://docs.example.com"}}
}
```

- Omit `mcp` to disable the endpoint. Set `ALOOP_WEB_PASSWORD` for the
  dashboard and inject a dedicated random `ALOOP_MCP_TOKEN` of at least 32
  bearer characters (for example, generate with `openssl rand -hex 32`).
  Supply the raw token to Aloop without the Bearer prefix. Keep it separate
  from the dashboard password, publisher token and all provider credentials.
- Write only instructions and links intended for **every** Session using
  this endpoint in `shared_context` (8192 bytes maximum). No owner data is
  inferred or added. Omit this field to disable the read tool. Restart
  Aloop after configuration changes and refresh tool discovery.
- Use the HTTPS dashboard origin without a trailing slash, path or credentials.
  Terminate TLS at a trusted gateway. Keep the listener private, forward
  Authorization and MCP headers, disable caching and redact logs. Requests
  with any Origin header or query string are rejected. Use server clients
  that send JSON POSTs accepting both JSON and event streams. The SDK checks
  Host for loopback listeners. When proxying to loopback, use a loopback
  Host for `/mcp` and preserve the dashboard Host for artifact viewing.
- Omit `artifacts` to disable publishing. When enabled, configure the
  [private artifact API](README.md#private-web-artifacts) including the
  separate server-side `ALOOP_ARTIFACT_TOKEN`. Only Aloop needs that token.
  Omit `origins` to allow static sites alone.

## Kelos setup

Use [kelos-mcp.yaml](kelos-mcp.yaml) in a trusted namespace with a default
StorageClass, access to the example repository and a `codex-credentials`
Secret containing `CODEX_API_KEY`. Replace the example host. For an existing
Session configuration, use the AgentConfig and add its name to
`spec.worker.agentConfigRefs`.

Create a dedicated `aloop-mcp-headers` Secret in that namespace. Each key
becomes a header. The only key should be `Authorization`, whose value is
`Bearer ` followed by the exact MCP token with no newline. With the token
available in a secure shell, run from `examples/personal` with tracing off.

```sh
printf 'Bearer %s' "${ALOOP_MCP_TOKEN:?}" |
  kubectl create secret generic aloop-mcp-headers --from-file=Authorization=/dev/stdin
kubectl apply -f kelos-mcp.yaml
kelos session connect aloop-client
```

The example asks for shared guidance and performs no writes. Protect the
worker configuration and volume because Kelos resolves the Secret into the
worker's MCP configuration. Rotate the token on both sides, restart Aloop
and recreate affected workers to pick up changes. Keep credentials out of
URLs, repository files and prompts.

## Writes and retries

Supply a fresh, globally unique `request_id` (1–64 ASCII letters, digits,
underscores or hyphens) for each write, for example a UUID. All Sessions
share the same ID space. Reuse the ID only for an identical retry. Replays
return the acknowledgement or original artifact link. Conflicting payloads
are rejected. Only the owner or a separately authorized publisher can
remove an artifact through the private artifact API. A retry after removal
fails without restoring the artifact.

For example, call `notify_owner` with
`{"request_id":"build-42","message":"The build report is ready."}`.

### Create a private artifact

Omit both `artifact_id` and `creation_request_id`. Generate a random
`request_id` for each publication, for example a UUIDv4. Save the creation
`request_id` privately alongside the returned `id`. Anyone with MCP access
and both values can replace the artifact. Never put the creation proof in
the viewer URL, site content, shared guidance or a notification.

Requests are capped at 8 MiB. For static sites supply file contents
in the request. No server path is read. The multipart limit includes headers
and is 4 MiB for up to 128 files including `index.html`. Example `publish_site`
arguments follow.

```json
{
  "request_id": "17bf4968-ea96-4a3d-9cec-b2d55666c943",
  "files": [
    {"path": "index.html", "text": "<h1>Report</h1>"},
    {"path": "data/sample.bin", "base64": "AP8="}
  ]
}
```

For `publish_proxy`, pass `{"request_id":"53196e9e-b8f8-4ac9-80e7-b011b24c0a23","origin":"docs"}`.
The server resolves the configured name and enforces the artifact API's
proxy restrictions. Both types of viewer URL require dashboard sign-in.

### Replace at the same viewer URL

Check that the tool schema advertises both update fields. Use the returned
`id` as `artifact_id`, the original creation `request_id` as
`creation_request_id` and a fresh `request_id` for each replacement.
For example, if the site above returned ID `52b672776f1c406cbe1fd958cb32a3e0`,
call `publish_site` with these arguments.

```json
{
  "request_id": "35426520-cdd0-4bdc-959b-f6e9c0a8f340",
  "artifact_id": "52b672776f1c406cbe1fd958cb32a3e0",
  "creation_request_id": "17bf4968-ea96-4a3d-9cec-b2d55666c943",
  "files": [{"path": "index.html", "text": "<h1>Final report</h1>"}]
}
```

This removes `data/sample.bin`. The complete replacement takes effect
atomically and returns the same `id` and `url`. To serve an approved proxy
instead, use `publish_proxy` with the same ID fields and an `origin` in
place of `files`. The original creation proof works across replacements
and for artifacts already created through MCP. Update IDs cannot act as proof.

**Check existing artifacts.** If the creation `request_id` was predictable
or shared, any MCP caller who knows the viewer URL may be able to replace
the content. An in-place update keeps the same proof. To retire an exposed
proof, have an authorized publisher revoke the artifact and, with the
owner's approval, publish it again with a random, private `request_id`.
This gives the artifact a different URL.

If the proof is unavailable or the target is invalid or revoked, stop.
A viewer link alone cannot authorize a write. Omitting the fields would
create a separate artifact. Only retry with the identical arguments.
A delayed retry returns the link without undoing later changes. The store
retains hashed receipts after deletion so a retry cannot restore the link.
