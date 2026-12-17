# aloop

aloop is a Go framework for running one agent with a durable inbox and optional persistent memory. You supply a standing prompt, the sources the agent listens to, and the tools it can call.

For example, an email can move a deadline just as a daily digest comes due. The agent can consider both signals together, read the email, and include the revised date in the digest.

## Try the sample app

From a checkout with Go 1.27.4 or later, run a local mail demo.

```sh
make demo
```

A scripted worker reads a synthetic email about a rescheduled meeting. It sends one notification, then polls again to show how the inbox recognizes the same message. The demo uses temporary storage and needs no account credentials.

The [personal agent](examples/personal/) is a runnable sample with its own Go module. It combines a web dashboard and chat with email, Google Docs, Google Calendar, tasks and optional Agora messaging. Start with the [demo code](examples/personal/demo/main.go), then see [how the app registers its sources and tools](examples/personal/main.go). The framework and sample share this repository and have separate dependency lists.

## Architecture

![The agent loop. A SignalSource publishes through a SignalSink. Triage applies the standing prompt to pending entries. When work is needed, a Model can call a Tool before entries are finished or deferred. The next signal or poll brings the loop back to the inbox.](docs/aloop.drawio.svg)

If any entry needs work, the worker receives the **whole snapshot**, including entries that triage would otherwise dismiss or defer. If none needs work, aloop applies the triage decisions directly. An event that arrives while the worker is busy waits in the inbox for the next iteration.

## Memory

An agent can learn that the user works on Payments and recall that fact when a deployment alert arrives days later. The framework stores facts in the inbox database and supplies them to chat, triage and the worker. Your application chooses the profile and the sources of evidence.

- **User context** supplies current evidence, such as a team roster or an on-call schedule.
- **Memory** carries learned facts across turns and restarts. A user can review, correct or forget them.
- **Preferences** are standing instructions the user gives the agent, such as “Alert me immediately about failed Payments deployments.”

[Use memory in your agent](docs/memory.md) · [Run the example without credentials](memory_example_test.go)

## Interactive chat messages

[Offer choices, actions and live updates in Chat](docs/build-an-agent.md#interactive-chat-messages). The personal agent uses Chat to connect Google, show learning progress and review saved facts. Your application controls which actions are available.

## Usage

### Build an agent in Go

Install aloop with Go 1.25 or later.

```sh
go get github.com/kelos-dev/aloop
```

Import `github.com/kelos-dev/aloop`. This deployment monitor registers an alert tool at startup and polls its deployment source every 30 seconds.

```go
func monitor(ctx context.Context, triage aloop.Triage, worker aloop.Model,
	deployments aloop.SignalSource, alert aloop.Tool) error {
	inbox, err := aloop.OpenInbox("deployments.db")
	if err != nil {
		return err
	}
	defer inbox.Close()

	agent, err := aloop.New(inbox, "Alert me when a deployment fails.",
		time.UTC, triage, worker, alert)
	if err != nil {
		return err
	}
	return agent.Run(ctx, 30*time.Second, deployments)
}
```

Use `agent.RunOnce(ctx, deployments)` for a single pass. The framework guide shows how to implement a source and tool, and the runtime guide explains deferrals and retries. [Build an agent](docs/build-an-agent.md) · [Scheduling and recovery](docs/runtime.md)

See the [developer guide](docs/development.md) for build and test commands.
