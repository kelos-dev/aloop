# aloop

aloop is a Go framework for running one agent over a durable inbox. You supply a standing prompt, the sources the agent listens to, and the tools it can call.

For example, an email can move a deadline just as a daily digest comes due. The agent can consider both signals together, read the email, and include the revised date in the digest.

## Architecture

![The agent loop. A SignalSource publishes through a SignalSink. Triage applies the standing prompt to pending entries. When work is needed, a Model can call a Tool before entries are finished or deferred. The next signal or poll brings the loop back to the inbox.](docs/aloop.drawio.svg)

If any entry needs work, the worker receives the **whole snapshot**, including entries that triage would otherwise dismiss or defer. If none needs work, aloop applies the triage decisions directly. An event that arrives while the worker is busy waits in the inbox for the next iteration.

## Usage

### Build an agent in Go

From a Go 1.25+ module, install aloop.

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

### Run the example personal agent

To try the bundled agent, sign in to the Codex CLI using file credential storage. Save this as `aloop.json` in the repository root and point `maildir` at a local mailbox. The first run includes messages already in that Maildir.

```json
{
  "prompt": "Notify me about urgent email. Save routine updates for the daily digest.",
  "maildir": "/path/to/Maildir",
  "inbox": "./inbox.db",
  "notifications": "./notifications",
  "timezone": "UTC",
  "daily_at": "09:00",
  "worker": {"provider": "codex"}
}
```

Process one snapshot with `-once`, or omit the flag to keep polling.

```sh
go run ./cmd/aloop -once
go run ./cmd/aloop
```

Notifications appear on stdout and in `./notifications/`. For Gmail, Google Docs, Google Calendar, the dashboard, or other model providers, see the [personal agent guide](docs/personal-agent.md). For testing and deployment, see the [developer documentation](docs/README.md).
