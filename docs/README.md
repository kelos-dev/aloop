# aloop developer documentation

aloop is a Go framework for building an agent around a standing prompt, a durable inbox, optional persistent memory and a set of tools. The personal agent in this repository is a reference application.

## Build with aloop

- [Build an agent in Go](build-an-agent.md) walks through a deployment monitor that collects signals, reads logs, publishes notifications and serves the console.
- [Memory and user context](memory.md) explains how agents learn facts, recall them across restarts and keep them separate from user instructions.
- [Scheduling and recovery](runtime.md) explains when the worker wakes, how it handles a snapshot and what happens when a tool call is retried.

## Work on this repository

- [Develop the framework](development.md) maps the packages to their responsibilities and lists build and test commands.
- [Run the personal agent](../examples/personal/README.md) covers local setup, model providers, connected accounts and dashboard usage.
- [Deploy the personal agent to dev](../examples/personal/deploy/README.md) covers cluster setup, rollout and credential refresh.
