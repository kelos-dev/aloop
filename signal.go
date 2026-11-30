package aloop

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// SignalSource publishes available occurrences in one poll. Use stable entry
// IDs so that a poll can safely be retried after an error or restart.
// Collect should return promptly when its context is canceled.
type SignalSource interface {
	Collect(context.Context, SignalSink) error
}

// SignalSink provides durable delivery and checkpointing for a source.
type SignalSink interface {
	// Append commits a batch, ignoring previously received IDs.
	Append(...Entry) error
	// Received includes entries that have already been handled.
	Received(id string) (bool, error)
	// Cursor returns an empty string when the source has no checkpoint.
	Cursor(source string) (string, error)
	// AppendWithCursor commits a batch and its checkpoint atomically.
	AppendWithCursor(source, cursor string, entries ...Entry) error
}

// SignalSourceFunc adapts a collection function to SignalSource.
type SignalSourceFunc func(context.Context, SignalSink) error

func (f SignalSourceFunc) Collect(ctx context.Context, sink SignalSink) error {
	return f(ctx, sink)
}

func collect(ctx context.Context, sink SignalSink, sources []SignalSource) error {
	var errs []error
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if source == nil {
			errs = append(errs, errors.New("nil signal source"))
			continue
		}
		if err := source.Collect(ctx, sink); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (a *Agent) pollSources(ctx context.Context, sources []SignalSource) {
	if err := collect(ctx, a.inbox, sources); err != nil && ctx.Err() == nil {
		slog.Error("Signal collection failed", "error", err)
	}
}

// startPolling completes the initial poll before the first worker snapshot.
// Later polls can deliver entries while the worker processes an earlier batch.
func (a *Agent) startPolling(ctx context.Context, interval time.Duration, sources []SignalSource) func() {
	ctx, cancel := context.WithCancel(ctx)
	a.pollSources(ctx, sources)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.pollSources(ctx, sources)
			}
		}
	}()
	return func() {
		cancel()
		<-stopped
	}
}
