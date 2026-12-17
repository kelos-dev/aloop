# Scheduling and recovery

## When the worker wakes

A signal source appends a short summary and a reference to the original record. Triage evaluates all pending entries together against the standing prompt. It assigns each entry one of three dispositions.

| Disposition | Triage recommendation |
| --- | --- |
| Run | Wakes the worker for the whole snapshot. |
| Dismiss | Marks the entry handled. Delivering the same ID again does not wake the agent. |
| Defer | Keeps the entry pending until another signal arrives or a scheduled wake time is reached. |

If any entry receives **Run**, the worker gets the entire snapshot and the triage recommendations. For example, an email moving a deadline and a daily timer can arrive together. The worker can read the email, update the task and send a digest with the revised date. An email arriving during that work waits for the next snapshot.

One worker runs at a time. It can use tools across up to 32 model steps before marking entries in its snapshot done or deferred. Deferring an entry again without a new time preserves a wake time that was outstanding at the start of the run.

## What survives a restart

The bbolt inbox stores pending summaries and references, source cursors, received IDs and effect receipts. It also retains chat messages, the shared chat read position, notifications and saved preferences. When a notification or chat answer includes a source entry, its ID, reference and summary remain in the transcript after the entry is handled. Original records stay in their source systems. Content quoted in a notification or chat answer persists in the transcript.

Agents using [persistent memory](memory.md) also store a bounded set of learned facts, the learning setting, initial review status and a context fingerprint for each profile. Learning is best effort. If the process stops after saving an answer or settling a batch, aloop does not replay the turn to recover missed facts.

## Retrying a tool call

An effect is keyed by entry ID and tool name. Repeating the call with the same arguments returns its saved result. Conflicting arguments fail. Pass `Call.Key` to the destination as its idempotency key so it can recognize a retry if the process stops after the external write and before aloop saves the receipt.

Return an `aloop.ToolError` for a problem the worker can act on, such as an unsupported entry source. The worker sees the message and can try another call or defer that entry. Model, storage and other unhandled errors leave unfinished entries pending. Continuous mode retries on the next wake or poll. One-shot mode returns the error to its caller.
