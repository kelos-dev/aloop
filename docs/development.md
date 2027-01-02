# Develop the framework

The [framework](../go.mod) uses Go 1.25 or later. The [personal agent sample](../examples/personal/go.mod) uses Go 1.27.4 or later. Run the Makefile targets from the repository root with the sample’s Go version. Use `go test ./...` at the root to test only the framework. The image target also uses Docker Buildx.

## Find the implementation

| Area | Start here |
| --- | --- |
| Inbox, triage and worker loop | [Inbox storage](../inbox.go) and [agent execution](../agent.go) |
| Persistent memory | [Learning and storage](../memory.go), [initial review](../initial_learning.go), [nightly review](../memory_review.go) and [context and recall](../user_context.go) |
| Framework extensions | [Signal collection](../signal.go), [tool registration](../tool.go) and [extension tests](../extensions_test.go) |
| Model adapters | [Decisions triage](../backend/decisions.go) and [worker providers](../backend/backend.go) |
| Web console and chat | [HTTP handler](../console/dashboard.go) and [chat processing](../chat.go) |
| Reference application | [Command and configuration](../examples/personal/main.go) and [personal-agent integrations](../examples/personal/internal/personal/) |

## Build and test

| Command | Result |
| --- | --- |
| `make demo` | Run the sample with synthetic mail and a scripted worker. |
| `make verify` | Check Go formatting, module files, and `go vet`. |
| `make build` | Build the personal agent executable at `bin/aloop`. |
| `make test` | Run Go unit and component tests. |
| `node --test console/chat.test.cjs` | Test chat keyboard shortcuts and touch input with Node.js. |
| `make test-e2e` | Exercise the CLI across process restarts and run the email-to-digest scenario with local fixtures. |
| `make image` | Build and load `ghcr.io/kelos-dev/aloop:latest` with Docker Buildx for the local Linux architecture. |
| `make image AGORA_REF=main` | Build the dev image with the Agora CLI and server from `main`. |

To exercise live Decisions triage and a signed-in Codex worker, run `ALOOP_LIVE_CODEX=1 make test-e2e`. These opt-in tests use synthetic chat and inbox data with your account. They check triage decisions, a task update against a local Todoist fixture, and notifications written to disk. To run just the preference scenario, use `ALOOP_LIVE_CODEX=1 go -C examples/personal test -count=1 -v -run "^TestE2ELiveChatPreference$" ./internal/personal`. It compares routing before and after a chat preference and checks the notification delivered after reopening the inbox.

Run `ALOOP_LIVE_CODEX=1 go -C examples/personal test -count=1 -v -run '^TestE2ELiveWebSearch$' ./internal/personal` for the optional [web search](../examples/personal/README.md#web-search) scenarios. These use a signed-in Codex CLI with synthetic questions about a software release, today's astronomy picture and a Mars landing date asked in Korean. A fourth scenario supplies a made-up page that tries to trigger a mail read and a second search. The tests check calls and source delivery. Assess factual accuracy separately.

The image includes Claude Code and Codex and runs as the non-root `node` user. Mount the configuration, Maildir, and writable state and notification directories at the paths in your configuration. Supply credentials at runtime. Use `REGISTRY` and `VERSION` to change the image tag. To publish a multi-platform image, set `IMAGE_PLATFORMS=linux/amd64,linux/arm64 PUSH=true` on the image target.

By default, `make image` and `make build-agora` build the Agora CLI and server from the version pinned in [the sample module](../examples/personal/go.mod). Setting `AGORA_REF` on `make image` selects one revision for both binaries across all platforms. The personal agent's Go client always uses the pinned version.
