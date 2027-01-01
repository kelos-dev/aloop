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

Each profile retains up to 24 facts, each at most 200 characters long. The model can propose up to five new or revised facts per call. A chat fact takes precedence over an inference with the same key. When the profile is full, the oldest inferred fact is evicted first. The profile stores a fingerprint of the last processed sample so identical evidence need not be processed again.

## Inspect and control memory

Call `agent.MemorySnapshot()` to read saved facts, including their keys, sources and update times, newest first. The snapshot includes the enabled setting and any initial review report. It does not fetch live data or call a model. Set `Memory: agent.MemorySnapshot` in `console.Config` to enable the private Memory page and show initial learning in Chat. Supply `RetryInitialLearning` to let users retry a partial or failed review in Chat with the current profile and permissions.

The framework handles these commands locally through the regular chat queue, including when you call `inbox.SendChat` from your own application.

| Command | Effect on this profile |
| --- | --- |
| `/memory` | List saved facts and their keys. |
| `/memory forget team` | Remove the fact keyed `team`. New evidence can teach it again. |
| `/memory off` | Pause learning and recall. Retain facts on disk. |
| `/memory on` | Resume learning and recall. |
| `/memory clear` | Erase the profile's facts and turn off memory. |

Turning memory off leaves live context enabled. Clearing a profile preserves preferences and the transcript, including previous memory reports. The framework excludes memory commands and reports from subsequent chat model inputs.
