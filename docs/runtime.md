# Scheduling and recovery

## When the worker wakes

A signal source appends a short summary and a reference to the original record. Triage evaluates pending entries from active sources together against the standing prompt. It assigns each entry one of three dispositions.

| Disposition | Triage recommendation |
| --- | --- |
| Run | Wakes the worker for the whole snapshot. |
| Dismiss | Marks the entry handled. Delivering the same ID again does not wake the agent. |
| Defer | Keeps the entry pending until another signal arrives or a scheduled wake time is reached. |

If any entry receives **Run**, the worker gets the entire snapshot and the triage recommendations. For example, an email moving a deadline and a daily timer can arrive together. The worker can read the email, update the task and send a digest with the revised date. An email arriving during that work waits for the next snapshot.

One worker runs at a time. It can use tools across up to 32 model steps before marking entries in its snapshot done or deferred. Deferring an entry again without a new time preserves a wake time that was outstanding at the start of the run.

Use `agent = agent.WithPausedSources("source-name")` to exclude a source from snapshots without settling its entries. Paused entries retain their deadlines and cannot trigger a run. The pause applies to signal processing. Stop the corresponding collector separately to prevent new deliveries.

## Scheduled chat notifications

The personal agent enables [chat schedules](../examples/personal/README.md#scheduled-notifications). To enable them in your own agent, register a `notify` effect with a single `message` parameter, then call `agent, err = agent.WithChatSchedules()`. Use `inbox.ActiveSchedules()` to inspect upcoming notifications.

Chat receives the active `schedules` and the agent's `time_zone`. A model can include `schedule_changes` with its answer to an explicit request. For example, a weekly summary starting on Monday, January 4, 2027 could use this response.

```json
{
  "answer": "I’ll send a calendar summary every Monday at 9 AM Seoul time.",
  "schedule_changes": [
    {"op":"add","task":"Summarize today's calendar","at":"2027-01-04T09:00","repeat":"weekly"}
  ]
}
```

Use `once`, `daily`, `weekdays` or `weekly` for `repeat`. Set `at` to the first future occurrence in the agent’s local time zone, with minute precision. An update supplies `"op":"update"`, the schedule ID and all replacement fields. A cancellation supplies only `op` and `id`, for example `{"op":"remove","id":"1"}`. A single transaction saves all changes and the chat acknowledgment.

The reserved ID `digest` manages the inbox digest. Supply `id`, `at` and `repeat` when adding or updating it. For example, `{"op":"update","id":"digest","at":"2027-01-04T18:00","repeat":"weekdays"}` moves it to weekday evenings. Use preferences to specify digest content. To start an inbox with a daily digest, call `inbox.SeedDailyDigest(time.Now().In(location), "09:00")`. This only initializes an inbox with no schedule history.

Each `RunOnce` checks schedules after the queued chat turn and before inbox triage. A due digest appends a fixed schedule signal so the worker can process it alongside pending and deferred mail. Triage and the standing prompt govern that work.

Other due requests run independently of triage. The worker receives the saved task, current context, preferences and read-only `ChatLookup` tools. With [web search](build-an-agent.md#allow-reads-from-chat) enabled, the last lookup can search the public web. A search failure produces a message for the user and the schedule advances on successful delivery. If the agent shuts down during search or answer generation, the request stays pending. The host sends its answer through `notify` with a stable key per occurrence. If the worker exhausts its lookups or tries to change settings, the host sends a failure notice and advances the schedule. Model, storage and delivery errors leave the occurrence due for retry. If a restart interrupts processing after the receipt is saved, the agent advances the schedule without repeating the notification.

## What survives a restart

The bbolt inbox stores pending summaries and references, source cursors, received IDs and effect receipts. It also retains chat messages, the shared chat read position, notifications and saved preferences. Active schedules store the task text, next local time and recurrence until cancellation or completion. When a notification or chat answer includes a source entry, its ID, reference and summary remain in the transcript after the entry is handled. Original records stay in their source systems. Content quoted in a notification or chat answer persists in the transcript.

Agents using [persistent memory](memory.md) store up to 24 facts per profile with update and confirmation times and any supporting chat message IDs. Each profile also stores the learning setting, initial review status, the last nightly attempt date, review summary and message position, a context fingerprint, keys removed by chat review, forgotten keys and their message IDs, and the chat position of the last successful `/memory forget` or `/memory clear`.

For each ordinary message answered with memory on, the inbox stores the profile name separately from the transcript. The personal agent includes the connected Google account address in this name. Clearing memory leaves these associations and the transcript on disk. Keep the database private.

Learning is best effort. If the process stops after saving an answer, the nightly review can still check the user's message. An interrupted nightly review retries the following night from the last saved message position.

## Retrying a tool call

An effect is keyed by entry ID and tool name. Repeating the call with the same arguments returns its saved result. Conflicting arguments fail. Pass `Call.Key` to the destination as its idempotency key so it can recognize a retry if the process stops after the external write and before aloop saves the receipt.

Return an `aloop.ToolError` for a problem the worker can act on, such as an unsupported entry source. The worker sees the message and can try another call or defer that entry. Model, storage and other unhandled errors leave unfinished entries pending. Continuous mode retries on the next wake or poll. One-shot mode returns the error to its caller.
