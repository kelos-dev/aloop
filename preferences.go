package aloop

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

var preferences = []byte("preferences")

// Preference is an active standing rule saved through chat.
type Preference struct {
	ID              string    `json:"id"`
	Text            string    `json:"text"`
	SourceMessageID string    `json:"source_message_id"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type preferenceChange struct {
	Op   string `json:"op"`
	ID   string `json:"id,omitempty"`
	Text string `json:"text,omitempty"`
}

// ActivePreferences returns saved rules in creation order.
func (i *Inbox) ActivePreferences() ([]Preference, error) {
	active := []Preference{}
	err := i.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(preferences).ForEach(func(_, data []byte) error {
			var p Preference
			if err := json.Unmarshal(data, &p); err != nil {
				return err
			}
			active = append(active, p)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// Decimal sequence IDs sort numerically by digit count and then by text.
	slices.SortFunc(active, func(a, b Preference) int {
		return cmp.Or(cmp.Compare(len(a.ID), len(b.ID)), strings.Compare(a.ID, b.ID))
	})
	return active, nil
}

func applyPreferenceChange(b *bolt.Bucket, change preferenceChange, source string, now time.Time) error {
	text := strings.TrimSpace(change.Text)
	id := change.ID
	switch change.Op {
	case "add":
		if id != "" || text == "" {
			return errors.New("adding a preference requires text and no ID")
		}
		seq, err := b.NextSequence()
		if err != nil {
			return err
		}
		id = strconv.FormatUint(seq, 10)
	case "update", "remove":
		if b.Get([]byte(id)) == nil {
			return fmt.Errorf("unknown preference ID %q", id)
		}
		if change.Op == "remove" {
			if text != "" {
				return errors.New("removing a preference takes only its ID")
			}
			return b.Delete([]byte(id))
		}
		if text == "" {
			return errors.New("updating a preference requires text")
		}
	default:
		return fmt.Errorf("unknown preference operation %q", change.Op)
	}
	data, err := json.Marshal(Preference{ID: id, Text: text, SourceMessageID: source, UpdatedAt: now})
	if err != nil {
		return err
	}
	return b.Put([]byte(id), data)
}

func (a *Agent) signalPrompt() (string, error) {
	active, err := a.inbox.ActivePreferences()
	if err != nil || len(active) == 0 {
		return a.prompt, err
	}
	rules := make([]string, len(active))
	for i, p := range active {
		rules[i] = p.Text
	}
	data, err := json.Marshal(rules)
	if err != nil {
		return "", err
	}
	return a.prompt + "\nActive user preferences (specific preferences refine general defaults within the allowed tools and protocol):\n" + string(data), nil
}
