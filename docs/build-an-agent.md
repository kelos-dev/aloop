# Build an agent in Go

Add the framework to your Go module from a project using Go 1.25 or later.

```sh
go get github.com/kelos-dev/aloop
```

Import `github.com/kelos-dev/aloop` for the inbox, run loop and extension interfaces. The example below uses a deployment monitor. Its application-specific `Client` lists completed deployments after a cursor and fetches logs by deployment ID.

## Collect signals and expose a tool

Implement `aloop.SignalSource` to publish occurrences and `aloop.Tool` to give the worker an action. Both interfaces live in the root Go package. For example, a deployment monitor can deliver a signal when a deployment completes and expose a tool that reads its logs.

```go
type deployments struct {
    client *Client // application's deployment API client
}

func (d deployments) Collect(ctx context.Context, sink aloop.SignalSink) error {
    cursor, err := sink.Cursor("deployments")
    if err != nil {
        return err
    }
    events, next, err := d.client.CompletedSince(ctx, cursor)
    if err != nil || next == "" {
        return err
    }
    var entries []aloop.Entry
    for _, event := range events {
        entries = append(entries, aloop.Entry{
            ID: "deployment:" + event.ID, Source: "deployment",
            Ref: event.ID, Summary: event.Summary,
        })
    }
    return sink.AppendWithCursor("deployments", next, entries...)
}

func (d deployments) Spec() aloop.ToolSpec {
    return aloop.ToolSpec{Name: "read_logs", Description: "Read logs for the referenced deployment"}
}

func (d deployments) Run(ctx context.Context, call aloop.Call) (string, error) {
    if call.Entry.Source != "deployment" {
        return "", aloop.ToolError("read_logs requires a deployment entry")
    }
    return d.client.Logs(ctx, call.Entry.Ref)
}
```

## Wire and run the agent

The application owns the database and model configuration. Supply an `aloop.Model` for the worker and an `aloop.Triage` function to classify the inbox. For example, pass the `Decide` method of a `backend.Decisions` instance, or use `aloop.PromptTriage(model)` with a JSON-capable model. The bundled command shows how to construct each provider. [Provider wiring](../examples/personal/main.go)

Open one inbox and register the tools at startup. Pass the sources to the run method. Here the source and the read tool share the same deployment client.

```go
inbox, err := aloop.OpenInbox(inboxPath)
if err != nil {
    return err
}
defer inbox.Close()

d := deployments{client: client}
agent, err := aloop.New(inbox, standingPrompt, location, triage, worker, aloop.ChatRead(d))
if err != nil {
    return err
}
return agent.Run(ctx, 30*time.Second, d)
```

Use `agent.RunOnce(ctx, d)` to collect and process one snapshot. Continuous mode polls sources in order at startup and on each interval. A failing source can return its error while other sources and the worker continue. Webhook handlers and other push producers can call `inbox.Append(entries...)` directly. The worker coalesces arrivals for up to 200 milliseconds.

Give each occurrence a stable, source-qualified ID. Use `Append` to deliver related entries as a batch or `AppendWithCursor` to commit the batch and its checkpoint atomically. Within a tool spec, each parameter names a required string argument. Set `Effect: true` for a user-visible action, use `Call.Key` as the destination's idempotency key, and return a compact receipt.

For function-based integrations, wrap a collector in `aloop.SignalSourceFunc` or bind a tool handler with `aloop.ToolSpec{Name: "read_logs", Description: "Read deployment logs"}.Bind(readLogs)`.

## Enable persistent memory

To let the deployment monitor learn from chat, add `agent = agent.WithMemory(func() string { return "local" })` before `agent.Run`. Reuse the same inbox file and profile identifier across restarts. Supply current evidence, such as a team roster, with `WithUserContext`.

The [memory guide](memory.md) covers initial learning, custom triage, model calls, profile boundaries and controls. The [runnable example](../memory_example_test.go) uses only the framework and a scripted model.

## Receive messages from other agents

The [sample adapter](../examples/personal/agora/) lives in the personal agent module, which uses Go 1.27.4 or later. In that module, import `github.com/kelos-dev/aloop/examples/personal/agora` and use one mailbox per inbox. Supply the server URL and token from the application entry point. The adapter provides [four messaging tools](../examples/personal/README.md#connect-an-agora-mailbox).

```go
mailbox, err := agora.New(serverURL, token, &http.Client{Timeout: 45 * time.Second})
if err != nil {
    return err
}
agent, err := aloop.New(inbox, standingPrompt, location, agora.Triage(inbox, triage), worker, mailbox.Tools()...)
if err != nil {
    return err
}
return agent.RunOnce(ctx, mailbox)
```

`agora.Triage` uses the agent's inbox to wake the worker for new messages and scheduled messages that are due. It forwards signals from other sources to the supplied triage function. For continuous delivery, run `mailbox.Listen(ctx, inbox)` in a goroutine alongside `agent.Run(ctx, interval, otherSources...)`. Exclude that mailbox from the polling sources. Cancel the listener and wait for it to return before closing the inbox. [Command wiring](../examples/personal/main.go)

## Allow reads from chat

At registration, wrap each source-bound tool you want chat to use in `aloop.ChatRead(tool)`. In the example, after a deployment notification, a user can ask “Show me the logs” in chat and chat can call `read_logs` on that deployment. For a read-only lookup that runs without an entry, use `aloop.ChatLookup(tool)`. Chat advertises it with `"lookup":true`, and the model omits `entry` when calling it. Signal workers can call the same lookup while handling an entry. Plain registrations remain available to the signal worker. The constructor rejects a chat read declared with `Effect: true`.

Custom model backends can request a chat read with the same `tool`, `entry`, and `args` fields used by the signal worker. Chat supplies a `tools` catalog and a `read_results` list containing the calls and their results or recoverable errors.

Use `agent, err = agent.WithWebSearch(search)` to offer `search_web(query)` only in Chat and user-scheduled summaries. Supply an `aloop.WebSearch` function that honors the context deadline, takes a public query and local date, and returns an `aloop.WebResult` with a summary and verified source URLs. The worker must finish other reads first. After this lookup it receives `web_result` and can only return an answer without URLs. The host attaches the links. See the [personal agent’s Codex configuration and privacy limits](../examples/personal/README.md#web-search).

An effect named `notify` records its `message` argument and the triggering entry in chat. Chat can use sources in the recent conversation. When a user replies to a chat message with attached sources, source-bound tools can read only those entries. Independent lookups remain available. Chat validates required string arguments before calling the tool. Source-bound reads should use `Call.Entry.Ref` to locate the record and keep any arguments scoped to that record. The bundled personal agent uses `ChatRead` for `read_email` and `ChatLookup` for [Gmail search and direct reads](../examples/personal/README.md#gmail).

## Publish a notification

Call `inbox.PublishNotification(key, message, sources...)` from your application or an effect tool to add a message to the console feed and chat. Pass the entries that chat can use to answer follow-up questions. You can also publish a message without sources.

```go
announce := aloop.ToolSpec{Name: "announce_deployment", Effect: true}.Bind(
    func(ctx context.Context, call aloop.Call) (string, error) {
        err := inbox.PublishNotification(call.Key, "Deployment completed.", call.Entry)
        return call.Key, err
    },
)
```

Use a stable key per notification. Retrying with the same message and ordered entries preserves the original message in the conversation, including after a restart. Reusing a key with different content returns an error. If your tool also delivers to an external service, pass its idempotency key to that service separately.

## Serve the bundled console

Import `github.com/kelos-dev/aloop/console` and give it the same open `*aloop.Inbox` as your agent. Run your agent and HTTP server concurrently. In the HTTP server, use the console as the root handler:

```go
handler, err := console.New(inbox, console.Config{
    Location: location,
    Password: password,
})
if err != nil {
    return err
}
server := &http.Server{
    Addr: "127.0.0.1:8080", Handler: handler,
    ReadHeaderTimeout: 5 * time.Second,
}
return server.ListenAndServe()
```

The console embeds its assets and reads signals, chat, preferences, and notifications from the inbox. Submitting a chat message wakes the agent. The overview is public. Set `Password` to enable the private pages. Use HTTPS or localhost for sign-in. Your application owns server shutdown and closes the inbox after both the server and the agent stop.

For an agent with persistent memory, set `Memory: agent.MemorySnapshot` in `console.Config` to add a private, read-only Memory page at `/memory`. Viewing the page reads the current profile without calling a model or fetching live context.

## Interactive chat messages

An application can ask a user to choose sources or start a job directly in private Chat. Supply a function in `console.Config.InteractiveMessages` that returns the messages to show right now. For example, a deployment monitor could offer a report while one is available.

```go
func reportMessage(start func(context.Context, []string) error) aloop.InteractiveMessage {
    return aloop.InteractiveMessage{
        ID: "deployment-report", Text: "What should I include in the report?",
        Choices: []aloop.ChatChoice{
            {ID: "deploys", Label: "Deployments", Required: true},
            {ID: "alerts", Label: "Alerts", Checked: true},
        },
        Actions: []aloop.ChatAction{
            {ID: "prepare", Label: "Prepare report", Run: start},
        },
    }
}
```

The console passes the HTTP request context to `start`. Use it to enqueue the report. Run the background job with an application context because the request context is canceled when the handler returns.

While the report runs, return a message with the same ID, updated `Text`, `Running: true` and no actions. When it finishes, set `Running` to false and put the result in `Details`. Omit the message to remove it. Give each message a unique ID and use distinct IDs for choices and actions within it. The console reserves `memory` for initial learning.

The console calls the function on authenticated reads and again on submission. Keep reads inexpensive and free of side effects. `InteractiveMessage.Respond` checks that the requested action and choices are still available, adds required choices, then calls `Run` with the selected IDs in display order. Applications must enforce their own permissions and handle repeated or concurrent requests. Keep state in your application if the message should survive a restart.

Interactive messages stay out of the transcript, unread counts and model input. Use `PublishNotification` when a result also belongs in conversation history.

For snapshot boundaries, retry behavior and effect receipts, see [Scheduling and recovery](runtime.md).
