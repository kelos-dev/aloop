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

Queue the review when a connection is ready. This wakes the agent without inserting a signal or requiring a chat message. The next run reads the sample, extracts facts from new evidence, then handles queued chat and signals. The review skips profiles with memory off. Requeuing retries incomplete reviews and skips completed ones. An interrupted review resumes on the next run for that profile.

## Use memory in decisions

| Input | Lifetime | Purpose |
| --- | --- | --- |
| `user_context` | One chat turn or inbox snapshot | Recent evidence from your provider |
| `memory` | Across turns and restarts | Descriptive facts that can be stale or inaccurate |
| Preferences | Until the user changes or removes them | Standing rules that refine the prompt |

Built-in triage and worker models receive the same background for a signal snapshot. Chat gets its own sample. In a custom triage function, read `aloop.UserContext(ctx)` and `aloop.Memories(ctx)` as untrusted, read-only data. A remembered association with a project can help prioritize a signal. It cannot authorize a tool call or override the user's instructions.

Learning uses the worker model without tools. After saving a chat answer, aloop makes a separate extraction call with the current question and existing facts. A changed, nonempty context sample can trigger another call after chat or inbox processing. The two calls share a 30-second timeout. Initial extraction has its own 30-second timeout. A failed extraction leaves completed work intact.

Each profile retains up to 24 facts of at most 200 characters each. The worker can propose up to five additions, revisions or confirmations per call. Returning the same key and text from the same source refreshes `ConfirmedAt` without changing `UpdatedAt`. The models receive both dates. Facts without a confirmation date use their update time. The profile stores a fingerprint of the last processed sample so identical evidence can be skipped.

A connected source cannot change or confirm a chat fact with the same key. When space runs out, aloop removes the inferred fact confirmed longest ago. If all 24 facts came from chat, only another chat fact can displace one, starting with the oldest update.

When memory is enabled, aloop records which profile answered each ordinary user message. It stores this association separately from the transcript. The host attaches the user's message ID to each fact learned from that message and keeps the earlier IDs on revision or confirmation. It does not try to reconstruct missing sources. Profile names and the lists of supporting IDs stay out of model inputs.

## Inspect and control memory

Call `agent.MemorySnapshot()` to read facts in descending update order, including their keys, sources, `SourceMessageIDs` and both timestamps. The Memory page links **From chat** to the latest supporting message when available. The snapshot includes the enabled setting and any initial review report. It does not fetch live data or call a model. Set `Memory: agent.MemorySnapshot` in `console.Config` to enable the private Memory page and show initial learning in Chat. Supply `RetryInitialLearning` to let users retry a partial or failed review in Chat with the current profile and permissions.

The framework handles these commands locally through the regular chat queue, including when you call `inbox.SendChat` from your own application.

| Command | Effect on this profile |
| --- | --- |
| `/memory` | List saved facts and their keys. |
| `/memory forget team` | Remove `team` and block connected sources from restoring that key. A later user disclosure can restore it. |
| `/memory off` | Pause learning and recall. Retain facts on disk. |
| `/memory on` | Resume learning and recall. |
| `/memory clear` | Erase the profile's facts and forget records, mark the command's position in chat and turn off memory. |

Forgetting retains only the key and supporting message IDs in the profile. Restoring the key from chat starts a fresh list of sources. The block matches keys, so a similar inference under another key can still appear. The profile retains the excluded IDs and the position of the last clear command. Chat learning reads only the current message and never replays the transcript.

Turning memory off leaves live context enabled. Clearing a profile preserves preferences and the transcript, including previous memory reports. The framework excludes memory commands and reports from subsequent chat model inputs.

## Measure extraction with a live worker

From the repository root, run `ALOOP_LIVE_CODEX=1 go test -run '^TestLiveMemory$' -count=3 -timeout=60m -v .` with a signed-in Codex CLI. This optional test uses aloop's Codex provider and temporary inboxes. It scripts chat answers and sends only the learning calls to the worker. The [22 synthetic conversations](../memory_score_test.go) include English and Korean messages dated one day apart. Some end with a simulated Google sample. One run takes up to 55 worker calls.

The test reports failed case counts by category. Each required pattern must match at least one fact. The duplicate cases require exactly one match. Forbidden patterns flag unwanted facts. A relative date is allowed when the same fact gives its calendar date. These checks can miss paraphrases or reject valid wording. A successful test run means scoring completed, even if some cases failed.
