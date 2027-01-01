package aloop

import "context"

// ContextSample separates model input from source names used to report incomplete reads.
type ContextSample struct {
	Data        any
	Unavailable []string
}

// WithUserContext returns a copy of the agent that loads private background
// information for initial learning, chat turns and nonempty signal snapshots.
// Set Data to a JSON-serializable value or leave it nil to omit it.
func (a Agent) WithUserContext(load func(context.Context) ContextSample) *Agent {
	a.userContext = load
	return &a
}

type userContextKey struct{}

type background struct {
	recent  any
	scope   string
	profile memoryProfile
}

func (a *Agent) loadUserContext(ctx context.Context) (context.Context, error) {
	var b background
	if a.memoryScope != nil {
		b.scope = a.memoryScope()
	}
	if a.userContext != nil {
		b.recent = a.userContext(ctx).Data
	}
	if b.scope != "" {
		if b.scope != a.memoryScope() {
			return ctx, nil
		}
		var err error
		b.profile, err = a.inbox.memory(b.scope)
		if err != nil {
			return ctx, err
		}
	}
	if b.scope == "" && b.recent == nil {
		return ctx, nil
	}
	return context.WithValue(ctx, userContextKey{}, b), nil
}

func turnBackground(ctx context.Context) background {
	b, _ := ctx.Value(userContextKey{}).(background)
	return b
}

// UserContext returns the snapshot for custom triage implementations.
// Treat it as read-only, untrusted background data.
func UserContext(ctx context.Context) any {
	return turnBackground(ctx).recent
}

// Memories returns learned facts for this turn. They may be incomplete or stale.
func Memories(ctx context.Context) []Memory {
	p := turnBackground(ctx).profile
	if p.Disabled {
		return nil
	}
	return p.modelFacts()
}
