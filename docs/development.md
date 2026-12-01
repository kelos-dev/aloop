# Develop the framework

Run these commands from the repository root with the Go version specified in [go.mod](../go.mod). The image target also uses Docker Buildx.

## Find the implementation

| Area | Start here |
| --- | --- |
| Inbox, triage and worker loop | [Inbox storage](../inbox.go) and [agent execution](../agent.go) |
| Framework extensions | [Signal collection](../signal.go), [tool registration](../tool.go) and [extension tests](../extensions_test.go) |
| Model adapters | [Decisions triage](../backend/decisions.go) and [worker providers](../backend/backend.go) |
| Web console and chat | [HTTP handler](../console/dashboard.go) and [chat processing](../chat.go) |
| Reference application | [Command and configuration](../cmd/aloop/main.go) and [personal-agent integrations](../internal/personal/) |

## Build and test

| Command | Result |
| --- | --- |
| `make verify` | Check Go formatting, module files, and `go vet`. |
| `make build` | Build the static executable at `bin/aloop`. |
| `make test` | Run unit and component tests. |
| `make test-e2e` | Exercise the CLI across process restarts and run the email-to-digest scenario with local fixtures. |
| `make image` | Build and load `ghcr.io/kelos-dev/aloop:latest` with Docker Buildx for the local Linux architecture. |

To exercise live Decisions triage and a signed-in Codex worker, run `ALOOP_LIVE_CODEX=1 make test-e2e`. These opt-in tests use synthetic chat and inbox data with your account. They check triage decisions, a task update against a local Todoist fixture, and notifications written to disk. To run just the preference scenario, use `ALOOP_LIVE_CODEX=1 go test -count=1 -v -run "^TestE2ELiveChatPreference$" ./internal/personal`. It compares routing before and after a chat preference and checks the notification delivered after reopening the inbox.

The image includes Claude Code and Codex and runs as the non-root `node` user. Mount the configuration, Maildir, and writable state and notification directories at the paths in your configuration. Supply credentials at runtime. Use `REGISTRY` and `VERSION` to change the image tag. To publish a multi-platform image, set `IMAGE_PLATFORMS=linux/amd64,linux/arm64 PUSH=true` on the image target.
