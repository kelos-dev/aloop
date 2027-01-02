# Personal agent sample

This Go app uses aloop to process mail, schedule a daily digest and answer questions in a web console. You can add Google Docs, Google Calendar, Todoist and an Agora mailbox. The following commands run from `examples/personal` with Go 1.27.4 or later.

For Kelos Sessions, [enable Aloop MCP](MCP.md) to share selected guidance and publish private artifacts.

## Try it without credentials

```sh
go run ./demo
```

The [demo](demo/main.go) runs a scripted worker with a temporary Maildir and a real aloop inbox. It uses the same `read_email` and `notify` tools as the full app. It ignores your accounts and removes its files when it exits. The first run may download Go dependencies.

```text
From: Maya <maya@example.org>
Subject: Design review

The review moved to Friday at 3 PM.
After two polls: 1 received, 0 pending, 1 notification sent.
```

## Build your own version

| File | What to change |
| --- | --- |
| [aloop.example.json](aloop.example.json) | Set the standing prompt, time zone, model providers and local paths. |
| [main.go](main.go) | Connect services, register tools and signal sources, and start the worker and console. |
| [internal/personal/mail.go](internal/personal/mail.go) | See how a source turns a record into a short summary and stable reference. |
| [internal/personal/personal.go](internal/personal/personal.go) | Choose which tools the worker and chat can use. |
| [agora/](agora/) | Follow an optional integration that wakes the worker independently of polling. |

The sample imports aloop through its public packages. The `replace` directive in [go.mod](go.mod) points to the framework in this checkout. To try it outside the repository, copy this directory, remove the local override in the copy and use the pinned framework revision.

```sh
go mod edit -dropreplace=github.com/kelos-dev/aloop
go mod tidy
go test ./...
```

If you change the module name, also update imports beginning with `github.com/kelos-dev/aloop/examples/personal/`. The [dev deployment](deploy/README.md) is optional for local use.

## Run the app

Sign in to the Codex CLI using file credential storage. The starter configuration uses a local Maildir. The first poll includes all messages in `new` and `cur`. Start with synthetic mail or a mailbox you want your configured model providers to process.

```sh
cp aloop.example.json aloop.json
mkdir -p Maildir/new Maildir/cur Maildir/tmp
go run . -once
go run .
```

The app writes notifications to stdout and `./notifications/`. Edit `aloop.json` to set your time zone, Maildir path and prompt. Set `ALOOP_WEB_PASSWORD` before starting the app to enable private chat at `http://127.0.0.1:8080`. Set `TODOIST_API_TOKEN` to let the worker list, create and update tasks.

The `-once` command collects available signals and runs one snapshot, including any selected tool actions. Without that flag the agent keeps running. The poll interval defaults to 30 seconds. Manage the inbox digest and [scheduled notifications](#scheduled-notifications) in Chat. Both models receive the current time in the configured time zone.

## Connect an Agora mailbox

Use [Agora](https://github.com/kelos-dev/agora) to exchange messages with agents on other hosts. Provision a dedicated handle on the server, supply its token through `AGORA_TOKEN`, and add `agora_url` to the configuration. Omitting `agora_url` keeps messaging disabled even when the token is present. Pending Agora messages stay in the inbox and resume with their saved deferrals when you reconnect the mailbox. Use HTTPS between hosts.

The starter dashboard uses port 8080. To run both services locally, start Agora with `AGORA_ADDR=127.0.0.1:8081 agora-server` and set `agora_url` to `http://127.0.0.1:8081`.

An agent that only handles Agora messages can omit mail, the daily schedule and the triage provider. For example, with a local Agora server and a signed-in Codex CLI, save this as `aloop.json`.

```json
{
  "agora_url": "http://127.0.0.1:8081",
  "inbox": "./reviewer.db",
  "notifications": "./notifications",
  "timezone": "UTC",
  "worker": {"provider": "codex"},
  "prompt": "Read incoming Agora requests. Notify me about review requests from maintainer. Reply once to confirm receipt. Ignore acknowledgements. Keep private data local."
}
```

Start aloop with `go run .`. Continuous mode waits for deliveries independently of the mail poll interval. With `-once`, aloop accepts at most one immediately available delivery and processes the pending snapshot. Use a separate inbox file for each server and mailbox.

An incoming message wakes the worker directly. If the worker defers it, the message stays in the next worker snapshot but only triggers a wakeup when its scheduled time arrives. Other signals still go through triage.

The inbox stores the sender, participants, a short excerpt and a message reference before acknowledging delivery. An acknowledgement means aloop has accepted responsibility. A reply communicates the outcome. Retrying a delivery after a crash reuses its inbox entry.

| Worker tool | Use |
| --- | --- |
| `agora_read` | Read the full message referenced by an Agora entry. |
| `agora_history` | Read up to ten messages in that conversation. Set `after` to `0` or the last sequence number received. |
| `agora_reply` | Send `body` to every other participant in the referenced conversation. |
| `agora_send` | Start a conversation with comma-separated handles in `recipients` and a message in `body`. |

The worker can send and reply once each per entry. Chat can read Agora sources linked to notifications. Only the signal worker can send messages. Specify permitted recipients and actions in the standing prompt, especially when the same worker has access to private mail. The model sees message excerpts and any content it reads. Treat messages from peers as untrusted data.

## Connect Gmail, Google Docs, and Google Calendar

Open private **Chat** and choose **Connect Google**, or send `/connect`. The connection choices open automatically in an empty conversation. Gmail read access is required. Select Google Docs, Google Calendar, or both if you want aloop to read them and monitor changes. Choose **Connect with Google** and approve the permissions on Google. You’ll return to Chat. To change access, open **Manage connections**, adjust the checkboxes and choose **Reconnect with Google**. [Dev chat](https://dev-aloop.kelos.dev/chat)

The operator configures a Google OAuth application once.

1. In Google Cloud, enable the **Gmail API**. Enable the **Google Drive API** for Docs and the **Google Calendar API** for Calendar as needed. Configure the consent screen and add your account as a test user if the app is in Testing.
2. Create a **Web application** OAuth client. Add `https://dev-aloop.kelos.dev/oauth/google/callback` as an authorized redirect URI, save, and download the client JSON. [Google Cloud credentials](https://console.cloud.google.com/apis/credentials)
3. In the repository settings, open **Environments → dev → Environment secrets**. Save the downloaded Web application JSON as `GOOGLE_OAUTH_CLIENT_JSON`. Deploy the PR on merge, or rerun **Deploy to Dev** on main after changing the setting.

For local use, set `google_redirect_url` to a registered callback such as `http://localhost:8080/oauth/google/callback`, set `web_listen`, supply the client JSON through `GOOGLE_OAUTH_CLIENT_JSON`, and set the dashboard password. You can omit `maildir` when Google is configured.

aloop stores the offline grant in a mode-0600 file beside the inbox database on its persistent volume. Access tokens refresh automatically. If Google expires or revokes the grant, use **Reconnect with Google**. External apps in Testing typically receive seven-day refresh tokens. [Google web authorization](https://developers.google.com/identity/protocols/oauth2/web-server) · [Google token expiration](https://developers.google.com/identity/protocols/oauth2#expiration)

Your configured model providers receive signal summaries and any content fetched during a run. Inbox cursors survive restarts. The first grant records the current Gmail mailbox position. Subsequent mail provides short signals to triage. The worker can fetch a body with `read_email`. If Gmail expires a cursor, aloop checks inbox messages received since the saved position.

### Gmail

In Chat, ask “Show my ten latest inbox messages” or “Find the travel confirmation Maya sent last year and tell me the departure time.” Chat can read messages that predate the Google connection or never triggered a notification. These lookups leave Gmail’s read status and aloop’s signal cursor unchanged.

- `list_recent_gmail` lists up to ten inbox messages in Gmail order. `search_gmail` accepts Gmail queries such as `from:maya@example.org subject:travel`, `is:unread` or `in:sent`. Search includes archived mail. Use `in:anywhere` to include spam and trash.
- `search_gmail_page` takes the listing’s `query` and `nextPageToken` as `query` and `page_token` to fetch more results.
- `read_gmail_message` takes the account-specific `id` from a result or recent Gmail sample and a string `offset` starting at `"0"`. It returns up to 16 KiB of body text and gives the next offset for longer messages. It prefers plain text and extracts text and links from HTML when needed. Attachments are excluded.

### User context

With Google connected, aloop samples recent activity for memory reviews, each chat turn and each inbox snapshot that needs triage. For example, if a project name appears in a message, a document title and a meeting, aloop can use those connections to understand a question like “What should I prepare for Friday?” Idle polls skip these extra reads unless a memory review is due.

Your configured models receive the account email and up to five items per granted service.

| Source | Background provided |
| --- | --- |
| Gmail | Inbox messages from the past 14 days, including date, sender, subject and a short preview |
| Google Docs | Titles and modification times of accessible Docs changed in the past 14 days, including shared Docs |
| Google Calendar | Titles and start times of primary calendar events overlapping the next seven days |

The sample can be incomplete. If one service fails, aloop uses the others. These reads do not create inbox entries. With [memory](#memory) enabled, aloop can learn facts from this context.

### Google Docs

In Chat, ask “Find the onboarding plan and summarize it,” paste a Google Docs link, or ask which docs changed recently. Search returns up to ten matches in relevance order, including accessible shared Docs. The recent list is sorted by modification time, newest first. The agent can use `read_google_doc` to read up to 16 KiB of text by document ID.

With Drive access, the first successful poll saves the current position in the account’s Drive change feed. Later polls publish a `google_doc` signal when Drive reports a new or updated version of an accessible Google Doc, including shared Docs. The signal contains the file ID, title, and link. Moves to trash are labeled when Drive includes the document metadata. Files removed from the account and other file types are skipped. Changes to the same Doc between polls can appear as one update. The saved position survives restarts. Triage uses the standing prompt and preferences to decide whether to notify you about a change.

### Google Calendar

Select **Read Google Calendar for upcoming events and changes** to grant `calendar.events.readonly`. aloop reads the connected account’s primary calendar. It cannot create or edit events or respond to invitations.

Starting with the first poll, aloop sends upcoming events to triage when they fall within the next 24 hours. Recurring meetings appear as individual occurrences. All-day events use the calendar’s time zone and include today. Try saving a preference such as “Check my upcoming meetings for conflicts and tell me if any overlap.”

After the first poll, aloop also sends new events, edits, and cancellations to triage, even for events farther out. A meeting booked for next week can trigger a signal when it’s added and another when it enters the 24-hour window. If you book a one-time meeting for later today, the same event revision triggers just one signal. A change to an entire recurring series is labeled separately from its upcoming occurrences. Triage uses your standing prompt and preferences to decide whether to wake the worker.

Ask “What’s on my calendar tomorrow?” or “Where is Friday’s project review?” Chat and the worker can use `list_google_calendar_events` with RFC3339 `start` and `end` times to find up to 25 overlapping events in start order, including recurring instances and all-day events. If the result is truncated, use a narrower range. `read_google_calendar_event` takes an event ID from a listing or signal and returns details including the meeting link and up to 16 KiB of description.

Each `google_calendar` signal includes the event ID, title, timing, status, and link when available. The inbox saves a sync token and deduplicates signals across restarts. If a token expires, aloop checks for changes since the last saved poll. If Google has also expired that history, aloop saves a fresh sync token without replaying existing events. Changes during the gap may be missed. [Google Calendar synchronization](https://developers.google.com/workspace/calendar/api/guides/sync)

## Web dashboard

Set `"web_listen": "127.0.0.1:8080"` in the configuration and start aloop in continuous mode. Open `http://127.0.0.1:8080` to see pending and handled signal counts, the processing flow, and completed tool actions. Refresh the page to read the current state. Leaving out `web_listen` keeps the HTTP listener disabled.

The overview is public. To enable the personal views, supply `ALOOP_WEB_PASSWORD` and enter that password in the dashboard over HTTPS or localhost. **Signal inbox** shows summaries and deferred signals. **Notifications** shows the 30 most recent messages saved by the agent.

Select **Keep me signed in on this device** to stay signed in for 30 days, including after restarting the browser or aloop. With the checkbox cleared, the browser receives a session cookie valid for up to 12 hours. **Sign out** revokes the current device’s session. Changing the dashboard password invalidates existing sessions. If sign-in expires while composing a chat reply, the sign-in form keeps the message and sends it after authentication. HTTP clients can still use Basic authentication with username `aloop`. HTTPS reverse proxies should forward the original `Host` header so aloop can distinguish the public site from loopback HTTP development.

### Kelos Sessions

The private **Kelos** tab is read-only. Set `ALOOP_WEB_PASSWORD`, supply a separate `ALOOP_KELOS_CONSOLE_TOKEN` to the server and add these fields to `aloop.json` in continuous mode. Omit `kelos_dashboard` to disable the tab. An explicit `"manage": false` is accepted. Remove `"manage": true` before starting Aloop. It fails configuration validation.

```json
{
  "web_listen": "127.0.0.1:8080",
  "kelos_dashboard": {
    "origin": "https://console-api.example.org",
    "public_origin": "https://console.example.org",
    "namespace": "studio"
  }
}
```

Anyone with private dashboard access can read **all Session conversations in the configured namespace** that the Console makes available. Set both origins explicitly, even if the same hostname serves both roles. Use trusted HTTPS origins with no credentials, path, query or fragment.

- `origin` is the server endpoint for Console HTTP calls. Numeric loopback HTTP is also supported here for local use. Aloop uses the Console static bearer protocol. Keep the token out of browser settings, prompts and model configuration.
- `public_origin` is the HTTPS Console site that dashboard users can open in their browsers. It must serve the same cluster at `/namespaces/{namespace}/sessions/{name}`. Users sign in to Console separately. Aloop never falls back to the API origin for links.

A static token grants the full authority of its Console. Use a dedicated namespace-restricted Console with limited service account permissions or a trusted gateway that allows only the following reads in your namespace. Never supply a Kubernetes admin credential.

| Console operation | Purpose | Console permissions |
| --- | --- | --- |
| `GET /api/sessions?namespace=studio` | Session summaries | `list sessions` |
| `GET /api/sessions/studio/{name}/history` | Optional recent messages for one selected ready Session | `get sessions` and `create sessions/connect` |

Open `/kelos` or choose **Refresh** for a snapshot of up to 200 recent Sessions from a list of at most 2 MiB. The overview never contacts individual runtimes. **Console** and validated GitHub **PR** links open in new tabs.

- **Map** connects each manager to its direct workers with solid purple arrows. Green counts show Agora traffic in each direction when a matching exchange is available. The map runs from left to right on wide screens and top to bottom on narrow screens. Hover or focus a Session to highlight its chain of managers.
- **List** shows the same Sessions in compact rows and works without JavaScript. Filter either layout by name, status or PR number. Matching Sessions keep their manager chain visible. Changing the layout or filter makes no network request.
- **Agora messages** groups peer exchanges separately with dashed lines, including communications outside the reporting tree. Neither messages nor shared PRs create reporting lines.

**Usage** comes from the [Console summary](https://github.com/kelos-dev/kelos/pull/2001) for each Session. The cumulative provider totals already include subsessions. Aloop displays reported USD, including zero and sub-cent amounts, and available input and output tokens. Missing cost is unavailable, including on older Consoles and providers such as Codex that report only tokens. Aloop never estimates prices or adds transcript usage.

**Recent messages** appear below the overview when you select a name. Aloop requests one [read-only history snapshot](https://github.com/kelos-dev/kelos/pull/2002) of the main conversation, bounded to six seconds, 1 MiB, two concurrent requests and 60 displayed entries. Timestamps appear when supplied. Treat sender labels and Agora envelopes in transcripts as unverified. If history is unsupported or denied, the overview and links remain available. Aloop never uses the interactive bridge, marks results read, wakes a Session or acknowledges a resume.

#### Optional Agora message counts

Add `"message_counts_origin": "https://agora.example.org"` inside `kelos_dashboard` and supply `ALOOP_KELOS_MESSAGE_COUNTS_TOKEN` to Aloop. Use a trusted HTTPS origin or numeric loopback HTTP for local use. The [Agora counts API](https://github.com/kelos-dev/agora/pull/18) requires the same dedicated counts-only credential in `AGORA_MESSAGE_COUNTS_TOKEN` on the Agora server and a literal `AGORA_MESSAGE_COUNTS_PREFIX` of `Kelos Pod ` including the trailing space. Keep it separate from mailbox, enrollment, Console and dashboard credentials. This feature is independent of Aloop's own Agora mailbox.

The credential can reveal traffic between matching agents across the Agora server. Pod labels are unverified and can be reused across namespaces or over time. Use a trusted Agora server where that visibility is appropriate. Only enable this feature if Pod labels identify the intended Sessions.

- Aloop makes one read-only `POST /v1/message-counts` query per snapshot with up to 200 exact Pod descriptions in the body. It asks for no message content, leases or receipts. Aloop bounds this query to two seconds and 8 MiB. Each Session selection loads a fresh snapshot. Avoid frequent or concurrent refreshes because the query shares Agora's only database connection with mailbox operations.
- Each arrow counts distinct retained deliveries from one matched handle to the other, including pending, leased and acknowledged deliveries. Group messages count once per recipient. Retries count once. Aloop never adds transcript entries to these totals.
- Only unique, active agent matches for `Kelos Pod {session-name}-0` qualify. Counts are unknown for ambiguous, missing or disabled matches and names longer than 52 characters, which Kelos shortens. An absent direction between two matched handles means zero. Failed queries leave counts unavailable.
- The panel groups up to 200 pairs with traffic, prioritizing the selected Session and then the highest volumes. Select a Session to include all its matched peers with traffic among the displayed Sessions. The map shows counts for every reporting line with traffic, including pairs outside the panel.

#### Optional reporting lines

The Console Session list provides Session UIDs. Its resource detail endpoint includes full YAML, so Aloop skips it. To display reporting lines, add a `metadata` object **inside** `kelos_dashboard` pointing to the Kubernetes API for the same cluster. Without it, Aloop shows a flat list.

```json
{
  "kelos_dashboard": {
    "origin": "https://console-api.example.org",
    "public_origin": "https://console.example.org",
    "namespace": "studio",
    "metadata": {
      "origin": "https://kubernetes.default.svc",
      "token_file": "/var/run/secrets/aloop/kelos-reader/token",
      "ca_file": "/var/run/secrets/aloop/kelos-reader/ca.crt"
    }
  }
}
```

Mount a dedicated projected service account token and the cluster CA read-only at the configured paths. Aloop reads the token for each snapshot to pick up rotation. The HTTPS origin must match the server certificate. Aloop validates the CA bundle at startup. Omit `ca_file` to use system trust roots. Keep the token separate from the Console credential.

Bind a [Role in the configured namespace](https://kubernetes.io/docs/reference/access-authn-authz/rbac/#rolebinding-and-clusterrolebinding) to that service account with only this rule.

```yaml
rules:
  - apiGroups: ["kelos.dev"]
    resources: ["sessions"]
    verbs: ["list"]
```

**Permission boundary.** Kubernetes RBAC grants list access to entire Session objects. Protect the token accordingly. To enforce metadata-only access outside Aloop, use a trusted gateway that enforces the path and response format. Aloop requests only [PartialObjectMetadataList](https://kubernetes.io/docs/reference/using-api/api-concepts/#metadata-only-fetches) from `GET /apis/kelos.dev/v1alpha2/namespaces/{namespace}/sessions`. There is no full-object fallback. Kubernetes includes other annotations in metadata. Aloop retains only the worker UID and its `kelos.dev/manager-uid` value for the join. It never forwards metadata responses to the browser.

Kelos does not populate this annotation automatically. If your provisioning tooling already sets it, no further change is needed. Otherwise, add `kelos.dev/manager-uid` to the worker's annotations with the **immediate manager's Session UID** from `metadata.uid` in the same namespace. For example, if the Content editor manages Design review, use the Content editor's UID on the Design review Session.

```yaml
metadata:
  name: design-review
  namespace: studio
  annotations:
    kelos.dev/manager-uid: "b890ab50-4e74-4faa-ac7c-296ed66d3c7a"
```

If the Content editor also reports to the Studio lead, set the Studio lead's UID on the Content editor Session. Without any annotations the list stays flat, even when metadata access succeeds.

Aloop matches both UIDs to Console Sessions in the configured namespace. It ignores names, labels, messages and PRs for reporting lines. A recreated manager needs a fresh reference. A manager outside the 200 displayed Sessions appears as **Manager not shown**. Aloop never writes annotations.

Each metadata lookup has a two-second deadline and a total budget of 4 MiB across up to four pages of 100 Sessions. A denied, incomplete or unsupported response leaves the dashboard usable with a flat list and a notice. This includes namespaces with more than 400 Sessions.

## Private web artifacts

Enable this optional API to publish a small static site or a live view of a named HTTPS origin. A publisher can create, replace or delete any artifact using a dedicated bearer token. Anyone signed in to this Aloop dashboard can open an artifact link. The link alone grants no access.

### Configure the server

Add the following fields to `aloop.json` and run in continuous mode. Omit `artifacts` to disable the feature. Omit `origins` to allow only uploads.

```json
{
  "web_listen": "127.0.0.1:8080",
  "artifacts": {
    "origins": {"docs": "https://docs.example.net"}
  }
}
```

- Use the existing HTTPS dashboard host. Preserve `Host` and `Sec-Fetch-*` headers when forwarding to Aloop. Keep the listener private and disable caching for artifact paths.
- Set `ALOOP_WEB_PASSWORD` and a distinct random `ALOOP_ARTIFACT_TOKEN` of at least 32 characters in the server environment. For example, generate the token with `openssl rand -hex 32`. Give the publisher only the token. Keep secrets out of configuration files, URLs, logs and site content.
- The server persists up to 32 artifacts in a separate bbolt file at `<inbox>.artifacts`. Uploads may contain up to 128 files and 4 MiB total including multipart headers. The live payload limit is 128 MiB. Allow extra disk space for database overhead and free pages, which bbolt reuses after deletion.

### Publish and open a site

With the publisher token in your environment, run the following from an empty directory. The multipart field name is the destination path. The client filename is ignored.

```sh
dashboard=https://aloop.example.com
publish() {
  printf 'Authorization: Bearer %s\n' "$ALOOP_ARTIFACT_TOKEN" |
    curl --fail-with-body -sS --header @- "$@"
}

printf '%s\n' '<!doctype html><h1>Waiting for site.js</h1><script src="assets/site.js"></script>' > index.html
printf '%s\n' 'document.querySelector("h1").textContent = "Ready"' > site.js
publish -F 'index.html=@index.html' -F 'assets/site.js=@site.js' "$dashboard/api/artifacts"
```

Both creation endpoints return HTTP 201 with a dashboard-relative URL and an ID. Save the ID for replacement or deletion.

```json
{"id":"52b672776f1c406cbe1fd958cb32a3e0","url":"/artifacts/52b672776f1c406cbe1fd958cb32a3e0"}
```

Append the returned `url` to `$dashboard` and open it in a browser. Sign in with your dashboard password. The example displays **Ready** once the relative script loads.

If the page stays on **Waiting for site.js**, the browser may be partitioning cross-site cookies, as Firefox does by default with [Total Cookie Protection](https://support.mozilla.org/en-US/kb/introducing-total-cookie-protection-standard-mode). In that case the sandbox cannot send the asset cookie and separate files return 403. For broad browser support, publish self-contained HTML with inline CSS, classic scripts and data URL images.

```sh
printf '%s\n' '<!doctype html><h1>Waiting</h1><script>document.querySelector("h1").textContent = "Ready"</script>' > inline.html
publish -F 'index.html=@inline.html' "$dashboard/api/artifacts"
```

Include a root `index.html`. Paths must be unique and at most 256 bytes. Separate segments with `/` and use letters A–Z or a–z, digits, underscores, hyphens and dots. A segment cannot start with a dot. A trailing slash requests that directory's `index.html`. There are no directory listings or single-page app fallbacks.

### Publish a live proxy or revoke a link

```sh
publish -X POST "$dashboard/api/artifacts/proxy/docs"
# Replace this ID with the one returned when publishing.
id=52b672776f1c406cbe1fd958cb32a3e0
publish -X DELETE "$dashboard/api/artifacts/$id"
```

Aloop expands the `docs` name on the server. It fetches `https://docs.example.net/` for the page. A relative link to `assets/site.js` stays under the Aloop viewing path and fetches `https://docs.example.net/assets/site.js` through the proxy. Only configure trusted, dedicated public origins whose **entire path space** is safe to expose. An alias always uses its current mapping. Removing it stops existing proxies for that alias. Origins must be HTTPS DNS names without credentials, ports, paths or queries.

- Only GET and HEAD reach the upstream. The same path restrictions apply. No query, browser headers, credentials or request body go upstream. Aloop checks public IPv4 addresses at connection time, skips environment proxies and never follows redirects. Keep network egress restricted to approved destinations.
- Serve uncompressed HTTP 200 responses with a correct content type. Only the media type and charset carry over. Missing resources return 404. Redirects, other statuses, responses over 4 MiB and requests exceeding 10 seconds return 502.

### Replace an artifact at the same URL

Use PUT with an existing artifact ID and a fresh `Idempotency-Key`. Supply either the complete site or a configured proxy name. For example, to replace the first site with the self-contained page above, use its saved ID.

```sh
id=52b672776f1c406cbe1fd958cb32a3e0
key=$(openssl rand -hex 16)
publish -X PUT -H "Idempotency-Key: $key" -F 'index.html=@inline.html' "$dashboard/api/artifacts/$id"
```

To replace the content with the `docs` proxy, use a separate key.

```sh
key=$(openssl rand -hex 16)
publish -X PUT -H "Idempotency-Key: $key" "$dashboard/api/artifacts/$id/proxy/docs"
```

PUT returns HTTP 200 with the same ID and viewer URL. It atomically replaces the entire site or proxy, removing omitted files and using no additional slot even when all 32 are occupied. A missing target returns 404. Failed writes leave the artifact intact.

The key is optional on POST and required on PUT. Reserve the `kelos-` prefix for [MCP publications](MCP.md#replace-at-the-same-viewer-url), which also require proof of the original creation for updates. Reuse a key only to retry the same operation, target and content. Even after later updates an identical retry returns the original link without changing the content. Conflicting reuse returns 409. After deletion, an identical retry returns 410.

### Viewing limits

Open the original artifact link in a browser that sends Fetch Metadata. Browser sign-in is required. HTTP Basic and publisher tokens do not grant viewing access. Aloop redirects the browser to a temporary path and sets a Secure, HttpOnly cookie scoped to that path. The view lasts ten minutes and ends on sign-out, dashboard session expiry or server restart. Use the original link to reopen it.

Aloop applies a sandbox policy to every site. Scripts run with an opaque origin, without access to dashboard cookies or storage. The sandbox treats asset loads as cross-site, so the asset cookie uses `SameSite=None`. Treat the page as untrusted even though the address bar shows the Aloop host. Never enter credentials in an artifact.

- Use relative URLs for classic scripts, stylesheets and images without a `crossorigin` attribute. Root-relative URLs point to the dashboard root.
- Combine CSS into a single stylesheet or link each stylesheet directly from HTML. Firefox marks nested `@import` requests from a linked stylesheet as same-origin. Aloop rejects same-origin stylesheet and script requests to prevent the dashboard from loading untrusted content.
- Bundle modules as classic scripts. The viewer disallows credentialed CORS, module imports, network fetches from scripts, workers, frames and forms.

DELETE returns 204 and revokes future reads for either type. It cannot recall content already loaded. A missing or invalid publisher token returns 401. Invalid uploads and unknown origins return 400. Uploads exceeding ten seconds return 408, oversized uploads return 413 and creating an artifact in a full store returns 507. Up to eight transfers run at a time. Requests waiting longer than three seconds for a slot return 503.

## Merged PRs

Sign in to the web dashboard and open **Merged PRs** for all authors in the configured repositories. Choose a repository to narrow the list. **Daily** shows seven local dates through today. **Weekly** shows seven Monday-start weeks through today. Use the arrows for earlier or later periods, up to 14 weeks of history. Select a bar to jump to that period. The newest merges appear first, 30 per page.

To enable the tab, add these fields to `aloop.json` and run in continuous mode. Omit `merged_prs` to leave the tab, route and GitHub reads disabled.

```json
{
  "web_listen": "127.0.0.1:8080",
  "timezone": "Asia/Seoul",
  "merged_prs": ["kelos-dev/kelos", "kelos-dev/aloop", "kelos-dev/open-actions"]
}
```

Set `ALOOP_WEB_PASSWORD` and supply `ALOOP_MERGED_PRS_TOKEN` to the server as a separate [fine-grained GitHub personal access token](https://docs.github.com/en/graphql/guides/forming-calls-with-graphql#authenticating-with-a-personal-access-token). Use an existing token limited to the selected repositories with **Pull requests** read-only access. Keep secrets out of JSON. Do not use a classic token or grant write access. Anyone signed in to this dashboard can see the configured repositories and PR details. The public overview and MCP expose no merge activity.

The server reads up to five distinct repositories directly from GitHub.com. It pages through merged PRs in descending update order until it covers the requested dates. Only GitHub’s [`mergedAt`](https://docs.github.com/en/graphql/reference/pulls#pullrequest) determines the group and local time. The server caches pages in memory for three minutes and extends the cache on demand. Reads stop after 12 pages of 100 per repository or 10 seconds per view. Busy repositories, changing pages, access issues and GitHub rate limits can leave results incomplete. A warning identifies affected repositories, ≥ marks minimum counts and a dash means the count is unknown. Try a more recent period or refresh after the cache or rate limit expires.

## Browser notifications

On the private **Notifications** page, choose **Enable notifications** and allow the browser prompt. Each subscribed device receives new agent alerts and chat replies even when the dashboard tab is closed. The system notification shows a preview of up to 120 characters of the message. Depending on your device’s settings, this text can appear on the lock screen. Tap the notification to open the conversation in private chat. Choose **Disable notifications** to turn them off for that browser.

Dev has Web Push configured. For your own deployment, set `web_push_contact` to the operator’s HTTPS contact page or a `mailto:` address alongside `web_listen` and the dashboard password. Serve the dashboard over HTTPS or localhost. aloop generates the signing key once and stores it, device subscriptions, and each device’s delivery position in the inbox database. Registering a device starts with future messages. On iPhone or iPad, add aloop to the Home Screen and enable notifications from there. [WebKit’s Home Screen Web Push guide](https://webkit.org/blog/13878/web-push-for-web-apps-on-ios-and-ipados/)

## Chat

Open **Chat** in the private dashboard to ask aloop a question. Notifications appear alongside your messages. Type a follow-up directly in the chat composer. For example, after a deadline alert you can ask “What exactly did Maya say?” and aloop can fetch the original from Gmail or Maildir. The configured worker receives the conversation context and any source content it reads.

User messages go directly to the same worker that handles signals. Messages and pending replies survive restarts. Chat can search [Gmail](#gmail) and read linked Gmail or Maildir messages, including emails whose signals have already been handled. It cannot send mail.

Ask “What did we decide about the Indigo launch?” to have aloop search earlier messages, replies and notifications. Chat and scheduled summaries can look up the ten most recent matches. Searches skip pending questions, memory commands and their reports. Forgetting a fact or clearing memory leaves the messages in Chat, so search can still find them.

Chat opens at the **New messages** divider above the first unread reply or notification. When the end of a message comes into view in the active chat tab, aloop saves that read position for all your devices. Use **Later messages** to page through a backlog. The latest page updates automatically and offers **Jump to new messages** if a message arrives while you’re reading further up. Sending a question takes you to the conversation at that turn.

To set a standing preference, say “From now on, notify me immediately about Maya’s email.” Open **Agent preferences** in the sidebar to see the active rules. Ask “Forget the rule about Maya” to remove one. aloop stores each change with its chat acknowledgment in the inbox database. Chat receives the active rules on each turn. Inbox triage and the worker share the same rules for each batch, including after a restart.

A notification keeps the entry that triggered it, including its source reference. A digest can cite multiple email entries through the worker's `email_sources` field. Existing notifications are imported on first startup. An earlier email notification can recover its source from its effect receipt; an earlier timer-only digest has only its saved text.

### Chat steps

Set `"chat_steps": true` at the top level of `aloop.json` to inspect a Chat question. It defaults to off. [Dev enables it](deploy/dev/aloop.json). Sign in to the dashboard and choose **Steps** next to a reply or a waiting question. The calls open below that message. Choose **Steps** again to close them. You can also open the link in a separate tab.

Chat loads the calls only when you open them. While you wait, the list updates in place, moves under the reply when it arrives and keeps updating until any memory update finishes. If a request fails, choose **Retry**.

Expand a call to see the prompt and JSON input Aloop gave the model, its raw reply, tool arguments and results, or the web search question, answer and links. The memory update shows what the worker received, its reply and which facts Aloop saved. Times and errors are visible with the steps closed.

**Steps can contain mail, calendar and memory content.** Aloop keeps only the latest attempt and attempt count for the last 20 Chat questions in process memory. Each field is limited to 64 KiB and cut text ends in `[truncated]`. Restarting Aloop, forgetting a fact or clearing memory removes all recorded steps. The dashboard sends these pages with caching disabled.

### Web search

Set `"web_search": true` at the top level of `aloop.json` to let Chat and your scheduled summaries search the public web. It defaults to off. [Dev enables it](deploy/dev/aloop.json). Try “Which features became stable in Kubernetes 1.35?” or “Every Monday morning, summarize recent public announcements from NASA and link the sources.”

Search uses the Codex worker’s existing login and model. At startup, aloop rejects this setting with any other worker provider or if the Codex home contains `AGENTS.md` or `AGENTS.override.md`. Keep that directory free of global instructions. Codex reads them even when it ignores user configuration.

The worker can read private sources first, then request one web search per answer. It is asked to leave private details out of the question. **The question goes to OpenAI. This safeguard relies on the model following the request.** The separate search call receives only that question and the local date from aloop. It gets no standing prompt, chat history, memory, mail, Docs or calendar. It can search and open cached results, with no shell, file tools, apps or browser interaction. The ordinary worker has native web search disabled. Signal work, including the inbox digest, cannot call the lookup.

The search call has 45 seconds and can return up to 8 KiB. Cached results can be out of date. Chat reports a failed search or missing sources. For a supported answer, aloop includes up to three links that Codex cited and reported in its search results or opened pages.

After the search, aloop accepts only an answer. It blocks further tool calls and preference or schedule changes. Web text is untrusted and never serves as memory evidence or permission. These limits reduce the risk from misleading pages, but a page can still mislead the model. Check the sources before relying on an answer. Search questions and raw results are not logged by aloop. Finished scheduled messages follow the usual delivery path, including stdout.

### Scheduled notifications

Use **Chat** to manage the inbox digest, one-time reminders and recurring summaries. Try these requests.

- “Move my daily digest to 8 AM.”
- “Cancel my inbox digest.”
- “Start the inbox digest again on Mondays at 9 AM.”
- “Remind me tomorrow at 2 PM to call Maya.”
- “Every weekday at 6 PM, summarize today's email and tomorrow's meetings.”
- “What notifications have I scheduled?”
- “Move my weekday summary to 5 PM.”
- “Cancel the reminder to call Maya.”

Times follow the configured time zone. Chat schedules are stored in the inbox database and survive restarts. The agent checks them on each run, normally within one polling interval. After downtime, it sends one catch-up notification per overdue schedule and resumes the regular cadence. The optional `daily_at` value sets the initial digest time only for an inbox with no schedule history. You can omit it and ask in Chat to start a digest. Changes in Chat take precedence across restarts, including cancellation.

The inbox digest triggers triage with pending and deferred mail. Ask in Chat to save preferences about what the digest should include.

Other scheduled summaries can look up current Gmail, Google Docs and Calendar information with the connected account and use [web search](#web-search) when enabled. They can only notify you. They cannot send a message to someone else, edit a task or change a schedule. Results appear in Chat and Notifications and use the same [browser notifications](#browser-notifications) as other alerts.

## Memory

The personal agent enables memory by default. Tell aloop “I lead the Indigo project” and it can use that fact in later chats and inbox decisions, even after a restart. It can also infer ongoing projects, collaborators and recurring commitments from recent Google activity. Treat inferences as tentative. You can correct a fact by telling aloop about it in chat. To set a rule about what aloop should do, save a preference.

When you connect Google, aloop starts an initial review of [recent activity](#user-context) from the services you granted. The same message in **Chat** shows which sources aloop is reviewing and when it starts organizing facts. aloop reads the sources, then uses a separate worker call to organize any new evidence. If no activity is available, the review finishes without a model call. Waiting chat goes first. This initial review uses the same Google checks as the nightly review.

Chat shows the result for ten minutes. If a review fails or a source is unavailable, choose **Try again** in that message to retry with your existing permissions. **View memory** shows saved facts inline. The connection form, progress and inline facts stay out of chat history. **Memory** retains the review result, including how many facts were saved and which sources were unavailable.

aloop resumes interrupted reviews on startup. Reconnecting or starting the agent retries a partial or failed review. If chat is waiting, `-once` answers one message and leaves the review queued for the next run. Profiles with a completed review or memory turned off skip initial learning.

Open **Memory** in the dashboard sidebar to review the current profile. The read-only page shows saved facts with the most recently updated first. Each fact shows its source, last update and last confirmation in your configured time zone. Repeating a fact can confirm it without changing its update date. If a confirmation date is missing, aloop uses the update date. Choose **From chat** to open the latest supporting message. Facts without a recorded message have no link. You can still review retained facts when memory is off. **Last nightly review** lists keys added, updated, confirmed or removed in the most recent successful review with fresh evidence.

To manage memory, type these commands in private chat. aloop handles them locally without asking a model.

| Command | Effect on the current profile |
| --- | --- |
| `/memory` | List facts with their keys, sources and update dates. |
| `/memory forget project-indigo` | Remove this fact and block Google from restoring this key. Telling aloop about it again can restore it. |
| `/memory off` | Stop using and learning facts while keeping them on disk. |
| `/memory on` | Resume using and learning facts. |
| `/memory clear` | Erase facts and forget records, exclude chats through this command from learning and turn memory off. |

When memory is on, aloop privately records the profile that answered each ordinary message and keeps the supporting message IDs as a chat fact changes. Forgetting keeps only the key and message IDs and removes the key from the review summary. Nightly review skips all messages through that command, including unrelated messages that might contain missed facts. Other saved facts keep their links. A fresh disclosure can lift the block without reusing those messages. Only the Google review sees the forgotten keys, as topics to skip. aloop blocks exact keys, but a similar inference under another name can still slip through. Clearing memory empties the summary.

Profiles and their on/off settings are separate for each Google account and combination of permissions. Reconnecting with the same permissions restores that profile. With no connected account, aloop uses a local profile. Switching profiles or clearing memory leaves the inbox, chat history (including memory reports), notifications and preferences intact. aloop excludes command reports from future model inputs. Turning memory off leaves live user context enabled.

After each answer, the worker has 30 seconds to learn from your message and its local send time. It sees saved facts and their sources so it can match corrections to earlier inferences. It is asked to resolve relative dates such as “Friday” and skip unclear corrections. Chat and inbox decisions still get recent context. Google learning happens only during reviews.

### Nightly review

Once a day, the first run at or after 03:00 in the agent’s time zone with no chat waiting reviews the active profile. After downtime, aloop catches up on the next eligible run. The review can delay a new message by up to two minutes. Each step gets up to one minute and one worker call without tools.

1. The worker checks chat facts against your dated messages for this profile. It reads up to 32 new messages per night and includes supporting messages for saved facts, up to 64 in all. It continues the next night if needed. It skips messages sent with memory off, messages through the last successful forget or clear and sources of forgotten facts. It never reads aloop’s replies, notifications, Google content or inferences in this step. Each change must cite a supplied message. Adding or confirming a chat fact requires at least one new message. Earlier messages can support correcting or removing a fact or combining duplicates. A correction based only on earlier messages keeps the original confirmation date. A merge keeps the source links and leaves the originals intact if it fails. The worker can still misinterpret what you said.
2. The worker checks all facts against a fresh sample of Google activity. It can only change inferences. When chat review removes a fact, aloop blocks that exact key on later nights until you tell it about the fact again. Only an explicit forget command asks Google review to skip the whole topic. The sample is small, so missing evidence alone does not invalidate a fact.

The first step skips nights with no new eligible messages. The second uses available services if one is down and skips empty or unchanged samples. If a step fails, aloop keeps the saved facts and retries the next night.

Each profile stores up to 24 short facts and a fingerprint of the last processed sample. Chat, worker and triage models receive active facts and both dates as background. A review leaves unmentioned facts alone and skips additions when full. To make room after a chat answer, aloop removes the inference confirmed longest ago or, if every fact came from chat, the one with the oldest update.

## Configure triage and the worker

Triage defaults to `openai-decisions` when its configuration is omitted. It calls OpenAI’s `/v1/decisions` endpoint with `gpt-6-luna`. Each named choice question classifies one pending entry as `run`, `dismiss`, or `defer` using the standing prompt, time, and full snapshot as shared input. Snapshots larger than 400 entries use several requests with the same shared input. A refusal or incomplete set of answers leaves the snapshot pending for retry.

By default, aloop uses the returned choice. An optional numeric `triage.run_threshold` from 0 to 1 selects `run` when its probability reaches the threshold. Below the threshold the higher of `dismiss` and `defer` wins, with ties deferred. A lower threshold can trigger more worker runs. Decisions can defer until another signal. The worker and prompted triage providers can also set an explicit retry time.

For Decisions, set `key_env` to the name of an API key variable or set `codex_home` to use the credentials in its `auth.json`. Without either setting, aloop tries `OPENAI_API_KEY`, then `CODEX_HOME` or `~/.codex`. File credentials are reread for each request. When the Codex CLI is installed, aloop asks it to refresh a rejected file login and retries that Decisions request once.

Choose a worker provider from the table. Explicitly selecting one of these for triage uses a prompted JSON completion.

| Provider | Configuration and credentials |
| --- | --- |
| `claude-code` | Install a Claude Code CLI supporting `--safe-mode`. Generate a token with `claude setup-token` and supply it through `CLAUDE_CODE_OAUTH_TOKEN`. Set `"provider": "claude-code"` and optionally `model`. |
| `codex` | Install Codex CLI supporting `exec --ignore-user-config` and sign in using file credential storage. Set `codex_home` to the absolute directory containing `auth.json`, or use `CODEX_HOME` or the default `~/.codex`. The CLI manages the file. Optionally set `model`. |
| `openai-compatible` | Set `base_url` and `model` for an endpoint supporting Chat Completions. The client reads the key from `OPENAI_API_KEY` by default. Use `key_env` to select a different variable, or leave the key unset for a local endpoint. |

aloop checks tool names, arguments, and inbox IDs before dispatching calls. The CLIs run in temporary working directories. For Codex, aloop reads the CLI’s model catalog and applies tool settings to a temporary copy so the worker returns JSON with its native tools disabled. aloop executes the registered tools. Only the separate [web search](#web-search) call enables cached search.
