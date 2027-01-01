package aloop

import (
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

// Publish progress without exposing uncommitted changes from the chat step.
func (i *Inbox) saveInitial(scope string, report *InitialLearning) error {
	return i.db.Update(func(tx *bolt.Tx) error {
		p, err := readMemory(tx, scope)
		if err != nil {
			return err
		}
		p.Initial = report
		return p.save(tx, scope)
	})
}

func (r *InitialLearning) finish(ok bool, changes []MemoryChange) {
	r.FinishedAt = time.Now().UTC()
	if !ok {
		r.Stage = "failed"
		return
	}
	r.Stage = "complete"
	if len(r.Unavailable) > 0 {
		r.Stage = "partial"
	}
	for _, c := range changes {
		if c.Action == "Added" || c.Action == "Updated" {
			r.Learned++
		}
	}
}
