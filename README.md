# aloop

aloop is a Go framework for building agents that respond to events. You supply a standing prompt, signal sources and tools. The loop collects signals in a durable inbox and uses the prompt to decide which events need action and which can wait.

## Architecture

![Agent loop. Read pending signals from the inbox, use the standing prompt to decide what needs work, and finish or defer entries. The next signal or poll brings the agent back to the inbox.](docs/aloop.drawio.svg)

## Usage

### Build an agent in Go

Add aloop to a Go 1.25+ module.

```sh
go get github.com/kelos-dev/aloop
```

For a deployment monitor, supply a source that collects deployment events and a tool that publishes alerts. Register the tool when constructing the agent and pass the source to the run loop.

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

Use `agent.RunOnce(ctx, deployments)` to collect and process a single snapshot. For source and tool implementations, see [Build an agent in Go](docs/build-an-agent.md).

### Run the example personal agent

The bundled command reads mail and publishes notifications. To try it with a local Maildir, install Go 1.25+, sign in to the Codex CLI with file credential storage, and save this as `aloop.json` in the repository root. Set `maildir` to the mailbox you want the agent to process, including its existing messages.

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

Notifications appear on stdout and in `./notifications/`. For Gmail setup, other model providers, or dashboard access, see the [personal agent guide](docs/personal-agent.md). The [developer documentation](docs/README.md) covers runtime behavior, testing and deployment.
