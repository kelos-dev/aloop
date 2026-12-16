# Run the personal agent

The supplied command reads Gmail, a local Maildir, or both, and prints notifications to stdout. Each notification also has a durable text file in the configured directory. Set `TODOIST_API_TOKEN` if you want the agent to list, create, and update Todoist tasks. The first Maildir collection includes existing mail in both `new` and `cur`. Choose a Maildir containing the messages you want the agent to handle.

Install Go 1.25 or later and sign in to the Codex CLI with file credential storage. Save this configuration as `aloop.json`, using your own Maildir path, time zone, and Codex home.

```json
{
  "prompt": "Notify me about urgent email. Ignore newsletters. Save routine updates and deadlines for one daily digest.",
  "maildir": "/home/me/Mail/INBOX",
  "inbox": "./inbox.db",
  "notifications": "./notifications",
  "timezone": "America/New_York",
  "daily_at": "09:00",
  "triage": {
    "provider": "openai-decisions",
    "codex_home": "/home/me/.codex"
  },
  "worker": {
    "provider": "codex",
    "codex_home": "/home/me/.codex"
  }
}
```

```sh
go run ./cmd/aloop -config aloop.json -once
go run ./cmd/aloop -config aloop.json
```

The first command collects available signals and runs one snapshot, including any selected tool actions. The second keeps running. The poll interval defaults to 30 seconds. On the first poll at or after the configured local time, the scheduler emits that day's digest signal. Its stable date key prevents duplicates across restarts. Both models receive the current time in the configured time zone.

## Connect Gmail, Google Docs, and Google Calendar

Open the private **Signal inbox**. Gmail read access is required. Select Google Docs, Google Calendar, or both if you want aloop to read them and monitor changes. Choose **Connect with Google** and approve the permissions. The inbox shows the connected account and granted access when you return. To change access, adjust the checkboxes and choose **Reconnect with Google**. [Dev signal inbox](https://dev-aloop.kelos.dev/inbox)

The operator configures a Google OAuth application once.

1. In Google Cloud, enable the **Gmail API**. Enable the **Google Drive API** for Docs and the **Google Calendar API** for Calendar as needed. Configure the consent screen and add your account as a test user if the app is in Testing.
2. Create a **Web application** OAuth client. Add `https://dev-aloop.kelos.dev/oauth/google/callback` as an authorized redirect URI, save, and download the client JSON. [Google Cloud credentials](https://console.cloud.google.com/apis/credentials)
3. In the repository settings, open **Environments → dev → Environment secrets**. Save the downloaded Web application JSON as `GOOGLE_OAUTH_CLIENT_JSON`. Deploy the PR on merge, or rerun **Deploy to Dev** on main after changing the setting.

For local use, set `google_redirect_url` to a registered callback such as `http://localhost:8080/oauth/google/callback`, set `web_listen`, supply the client JSON through `GOOGLE_OAUTH_CLIENT_JSON`, and set the dashboard password. You can omit `maildir` when Google is configured.

aloop stores the offline grant in a mode-0600 file beside the inbox database on its persistent volume. Access tokens refresh automatically. If Google expires or revokes the grant, use **Reconnect with Google**. External apps in Testing typically receive seven-day refresh tokens. [Google web authorization](https://developers.google.com/identity/protocols/oauth2/web-server) · [Google token expiration](https://developers.google.com/identity/protocols/oauth2#expiration)

Your configured model providers receive signal summaries and any content fetched during a run. Inbox cursors survive restarts. The first grant records the current Gmail mailbox position. Subsequent mail provides short signals to triage. The worker can fetch a body with `read_email`. If Gmail expires a cursor, aloop checks inbox messages received since the saved position.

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

## Browser notifications

On the private **Notifications** page, choose **Enable notifications** and allow the browser prompt. Each subscribed device receives new agent alerts and chat replies even when the dashboard tab is closed. The system notification shows a generic message. Tap it to open the conversation in private chat. Choose **Disable notifications** to turn them off for that browser.

Dev has Web Push configured. For your own deployment, set `web_push_contact` to the operator’s HTTPS contact page or a `mailto:` address alongside `web_listen` and the dashboard password. Serve the dashboard over HTTPS or localhost. aloop generates the signing key once and stores it, device subscriptions, and each device’s delivery position in the inbox database. Registering a device starts with future messages. On iPhone or iPad, add aloop to the Home Screen and enable notifications from there. [WebKit’s Home Screen Web Push guide](https://webkit.org/blog/13878/web-push-for-web-apps-on-ios-and-ipados/)

## Chat

Open **Chat** in the private dashboard to ask aloop a question. Notifications appear alongside your messages. Type a follow-up directly in the chat composer. For example, after a deadline alert you can ask “What exactly did Maya say?” and aloop can fetch the original from Gmail or Maildir. The configured worker receives the conversation context and any source content it reads.

User messages go directly to the same worker that handles signals. Messages and pending replies survive restarts. Chat can answer from the conversation and read linked emails, including emails whose signals have already been handled. Mailbox-wide search and sending mail are outside its tool set.

Chat opens at the **New messages** divider above the first unread reply or notification. When the end of a message comes into view in the active chat tab, aloop saves that read position for all your devices. Use **Later messages** to page through a backlog. The latest page updates automatically and offers **Jump to new messages** if a message arrives while you’re reading further up. Sending a question takes you to the conversation at that turn.

To set a standing preference, say “From now on, notify me immediately about Maya’s email.” Open **Agent preferences** in the sidebar to see the active rules. Ask “Forget the rule about Maya” to remove one. aloop stores each change with its chat acknowledgment in the inbox database. Chat receives the active rules on each turn. Inbox triage and the worker share the same rules for each batch, including after a restart.

A notification keeps the entry that triggered it, including its source reference. A digest can cite multiple email entries through the worker's `email_sources` field. Existing notifications are imported on first startup. An earlier email notification can recover its source from its effect receipt; an earlier timer-only digest has only its saved text.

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

aloop checks tool names, arguments, and inbox IDs before dispatching calls. The CLIs run in temporary working directories. For Codex, aloop reads the CLI’s model catalog and applies tool settings to a temporary copy so the model returns JSON with its native tools disabled. aloop executes the registered tools.
