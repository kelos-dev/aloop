# Memory and user context

An aloop agent can learn facts from chat and application data, keep them in its inbox database, and recall them in later decisions. Memory is optional. The core package handles learning, storage and recall. You can use it without a web console or a Google account.

Run the [example](../memory_example_test.go) from the repository root with `go test -v -run '^ExampleAgent_WithMemory$' .`. It uses a scripted model to learn from a team directory and prints what custom triage recalls on a later deployment signal.

## Choose a profile

After calling `aloop.New`, enable memory before starting the agent. For a single local user, a constant profile name is enough.

```go
scope := func() string { return "local" }
agent = agent.WithMemory(scope)
```

This enables learning from chat. Reopen the same inbox file with the same profile name to resume. An empty scope skips memory. If the account or its permissions can change, return an identifier that reflects both. For example, the [personal agent](../examples/personal/internal/personal/user_context.go) separates each account and combination of granted services.

A profile isolates memory only. Chat history, preferences, notifications and signals belong to the whole inbox. Give different users separate inboxes. Keep the database private and supply only information that your configured models may process.

## Search past conversations

Call `agent, err = agent.WithChatSearch()` and check the error to enable `search_chat` in chat and scheduled chat turns. It works independently of memory. The signal worker cannot call it.

Search scans the inbox transcript for messages containing every whitespace-separated term, ignoring case and matching parts of words. It returns up to ten excerpts, newest first, with the date and time in the agent’s time zone and the author of each message. It skips pending questions, memory commands and their reports. Search results cannot authorize changes or supply saved facts or preferences.

Forgetting a fact or clearing memory does not delete chat messages. Search can still find them, even with memory off or a different profile active.

## Supply evidence and start an initial review

Use `WithUserContext` to provide a small, JSON-serializable sample of current evidence. You can use this independently of memory. The provider receives a context for cancellation. Leave `Data` nil when nothing is available. If a source fails, return the usable evidence and name the unavailable sources in `Unavailable`.

```go
agent = agent.WithUserContext(func(ctx context.Context) aloop.ContextSample {
    return aloop.ContextSample{Data: []string{
        "Payments team roster", "Payments on-call rotation",
    }}
})
if err := inbox.QueueInitialLearning(scope(), []string{"Team directory"}); err != nil {
    return err
}
```

Queue the review when a connection is ready. This wakes the agent without inserting a signal or requiring a chat message. The next run without queued chat checks the sample using the same connected-source step as the nightly review. An initial review can use a partial sample and reports unavailable sources. The review skips profiles with memory off. Requeuing retries incomplete reviews and skips completed ones. An interrupted review resumes on the next run for that profile.

## Use memory in decisions

| Input | Lifetime | Purpose |
| --- | --- | --- |
| `user_context` | One chat turn or inbox snapshot | Recent evidence from your provider |
| `memory` | Across turns and restarts | Descriptive facts that can be stale or inaccurate |
| Preferences | Until the user changes or removes them | Standing rules that refine the prompt |

Built-in triage and worker models receive the same background for a signal snapshot. Chat gets its own sample. In a custom triage function, read `aloop.UserContext(ctx)` and `aloop.Memories(ctx)` as untrusted, read-only data. A remembered association with a project can help prioritize a signal. It cannot authorize a tool call or override the user's instructions.

## How learning works

After saving a chat answer, aloop gives the worker the user's message, its local send time and the profile's saved facts with their sources. This lets the worker match a correction to the key of an inference. The worker has 30 seconds to propose up to five facts or corrections. The host attaches the message ID and keeps earlier IDs when a fact changes. The worker is asked to turn relative dates into calendar dates and skip unclear corrections. Chat and inbox processing can still read live context, but neither triggers a separate learning call for that sample.

### Nightly review

The first `RunOnce` at or after 03:00 in the agent's time zone with no chat waiting attempts a review for the active profile. After downtime it does one catch-up review. There is no separate timer. The review holds the run lock for up to two minutes. Each step gets one minute, including any reads, and makes at most one worker call. All learning calls run without tools.

1. **Chat.** The worker checks chat facts against dated messages from the user. The inbox records the answering profile separately from the transcript only when memory is on. The review excludes messages without that association, messages from other profiles, messages through the last successful forget or clear and messages tied to forgotten facts. It excludes commands, replies from aloop, notifications, connected content and inferred facts. It reads up to 32 new user messages, continuing the next night. Supporting messages fill the remaining space up to 64 messages total, prioritizing recent evidence for each fact. The step skips nights with no new eligible messages. Each change must cite one or more supplied IDs. The host marks new messages and requires one to add or confirm a chat fact or to replace an inference. Earlier messages alone can correct the text of an existing chat fact without changing its confirmation time. They can also support a removal or a merge. The host checks the IDs, but cannot verify the worker's interpretation. A new message can replace an inference with a chat fact under the same key.
2. **Connected sources.** The worker sees the resulting facts, forgotten keys and a fresh sample from `WithUserContext`. If a source is unavailable, the worker uses the remaining evidence. The host skips an empty or unchanged sample without discarding the chat review. It accepts changes only to inferences. When chat review removes a fact, its exact key stays blocked on later nights. A removal may combine duplicates, so aloop asks the worker to avoid a whole topic only when the user explicitly forgets it. Learning after an answer or a later chat review can lift a block with a new user message. The worker must treat the sample as untrusted and incomplete. Absence from the sample is insufficient reason to remove a fact.

The worker returns additions, revisions, confirmations and removals. Unmentioned facts stay put. To merge duplicates, the worker keeps one chat key and names the other chat keys in `replaces`. The host combines their source links and removes the duplicates only if the merged fact can be saved. A merge supported only by earlier messages keeps the confirmation time of the retained fact. A separate removal means a fact ended or was wrong with nothing taking its place. The host skips malformed facts, repeated keys, missing removals and additions based only on older messages.

Invalid message citations or attempts by connected sources to change chat facts fail the review. The host records the attempted day before calling the worker. If either step fails, it discards the proposed changes and leaves the message position and sample fingerprint in place for the next night. An interrupted nightly attempt also waits until the next night.

Each profile retains up to 24 facts of at most 200 characters each. A review skips additions that would displace a retained fact. When immediate chat learning needs space, aloop drops the inferred fact confirmed longest ago, or the oldest update if every fact came from chat. Returning the same key and text from the same source refreshes `ConfirmedAt` without changing `UpdatedAt`. Both dates go to the models. Facts without a confirmation date use their update time.

Profile names stay out of model inputs. Only the chat review sees the supporting IDs. Facts without sources remain available, but aloop cannot look up their original evidence.

## Inspect and control memory

Call `agent.MemorySnapshot()` to read facts in descending update order, including their keys, sources, `SourceMessageIDs` and both timestamps. The Memory page links **From chat** to the latest supporting message when available. The snapshot includes the enabled setting, any initial review report and `LastReview` for the latest successful nightly review with new evidence. The page lists actions and keys without keeping a copy of removed text. It does not fetch live data or call a model. Set `Memory: agent.MemorySnapshot` in `console.Config` to enable the private Memory page and show initial learning in Chat. Supply `RetryInitialLearning` to let users retry a partial or failed review in Chat with the current profile and permissions.

The framework handles these commands locally through the regular chat queue, including when you call `inbox.SendChat` from your own application.

| Command | Effect on this profile |
| --- | --- |
| `/memory` | List saved facts and their keys. |
| `/memory forget team` | Remove `team` and block connected sources from restoring that key. A later user disclosure can restore it. |
| `/memory off` | Pause learning and recall. Retain facts on disk. |
| `/memory on` | Resume learning and recall. |
| `/memory clear` | Erase the profile's facts and forget records, mark the command's position in chat and turn off memory. |

Forgetting keeps only the key and supporting message IDs and removes the key from the last review report. To keep unlinked mentions from restoring the fact, nightly review skips all messages through that command, so unrelated facts missed after those answers lose their second chance. Other saved facts keep their source links. If a profile has a forget record but no recorded forget position, review starts at the end of the existing transcript. Only the connected-source review receives forgotten keys, as topics to skip. The host blocks exact keys. A vague key or a different name for the same topic can still lead to a similar inference. A later chat disclosure can restore a key with fresh sources. Earlier excluded IDs remain excluded. Clearing memory also erases the review report.

Turning memory off leaves live context enabled. Clearing a profile preserves preferences and the transcript, including previous memory reports. The framework excludes memory commands and reports from subsequent chat model inputs.

## Measure extraction with a live worker

From the repository root, run `ALOOP_LIVE_CODEX=1 go test -run '^TestLiveMemory$' -count=3 -timeout=60m -v .` with a signed-in Codex CLI. This optional test uses aloop's Codex provider and temporary inboxes. It scripts chat answers and sends only the learning calls to the worker. The [22 synthetic conversations](../memory_score_test.go) include English and Korean messages dated one day apart. Some end with a simulated Google sample. The test simulates 03:00 after each day, including the last. One run takes up to 107 worker calls.

The test reports failed case counts by category. Each required pattern must match at least one fact. The duplicate cases require exactly one match. Forbidden patterns flag unwanted facts. For outdated facts, contradictions and corrections, the check recognizes common English and Korean phrases that say the old value no longer applies. A correction in a separate fact cannot excuse a stale claim. A relative date is allowed when the same fact gives its calendar date. These checks can miss paraphrases or reject valid wording. A successful test run means scoring completed, even if some cases failed.
