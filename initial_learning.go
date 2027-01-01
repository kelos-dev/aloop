package aloop

import (
	"context"
	"errors"
	"time"

	bolt "go.etcd.io/bbolt"
)

// InitialLearning reports the first review of a connected profile. Source
// names are display labels. No source contents are saved in the report.
type InitialLearning struct {
	Stage       string
	Sources     []string
	Unavailable []string
	Learned     int
	FinishedAt  time.Time
}

// QueueInitialLearning schedules a review without creating an inbox entry.
// Reconnecting retries incomplete reviews and leaves completed profiles intact.
func (i *Inbox) QueueInitialLearning(scope string, sources []string) error {
	if scope == "" || len(sources) == 0 {
		return errors.New("initial learning requires a profile and sources")
	}
	queued := false
	err := i.db.Update(func(tx *bolt.Tx) error {
		p, err := readMemory(tx, scope)
		if err != nil || p.Disabled {
			return err
		}
		if s := p.Initial; s != nil && s.Stage != "failed" && s.Stage != "partial" {
			return nil
		}
		queued = true
		p.Initial = &InitialLearning{Stage: "queued", Sources: sources}
		return p.save(tx, scope)
	})
	if err == nil && queued {
		i.wakeAgent()
	}
	return err
}

// Run under the inbox worker lock so controls and later learning cannot
// overwrite the initial review. An interrupted stage resumes on the next run.
func (a *Agent) runInitialLearning(ctx context.Context) error {
	if a.memoryScope == nil || a.userContext == nil || ctx.Err() != nil {
		return nil
	}
	scope := a.memoryScope()
	if scope == "" {
		return nil
	}
	p, err := a.inbox.memory(scope)
	if err != nil || p.Disabled || p.Initial == nil || !p.Initial.FinishedAt.IsZero() {
		return err
	}
	b := background{scope: scope, profile: p}
	review := b.profile.Initial
	review.Stage = "reading"
	review.Unavailable = nil
	if err := a.inbox.saveMemory(scope, b.profile); err != nil {
		return err
	}
	sample := a.userContext(ctx)
	if a.memoryScope() != scope || ctx.Err() != nil {
		return nil
	}
	review.Unavailable = sample.Unavailable
	var digest string
	if sample.Data != nil {
		digest = contextDigest(sample.Data)
	}
	success := true
	if digest != "" && digest != p.Digest {
		review.Stage = "organizing"
		if err := a.inbox.saveMemory(scope, b.profile); err != nil {
			return err
		}
		limited, cancel := context.WithTimeout(ctx, 30*time.Second)
		review.Learned, _, success = a.extractFacts(limited, &b, "user_context", sample.Data, "")
		cancel()
		if ctx.Err() != nil || a.memoryScope() != scope {
			return nil
		}
		if success {
			b.profile.Digest = digest
		}
	}
	switch {
	case !success || (sample.Data == nil && len(review.Unavailable) == len(review.Sources)):
		review.Stage = "failed"
	case len(review.Unavailable) > 0:
		review.Stage = "partial"
	default:
		review.Stage = "complete"
	}
	review.FinishedAt = time.Now().UTC()
	return a.inbox.saveMemory(scope, b.profile)
}
