package aloop

import (
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestDashboardSessionExpiry(t *testing.T) {
	inbox, err := OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	expires := start.Add(time.Hour)
	for _, name := range []string{"a", "b", "c"} {
		if err := inbox.SaveDashboardSession([]byte(name), start, expires); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		at    time.Time
		valid bool
	}{{expires.Add(-time.Second), true}, {expires, false}} {
		if valid, err := inbox.DashboardSessionValid([]byte("b"), tc.at); err != nil || valid != tc.valid {
			t.Fatalf("valid at %s: %v, %v", tc.at, valid, err)
		}
	}
	if err := inbox.SaveDashboardSession([]byte("d"), expires, expires.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := inbox.db.View(func(tx *bolt.Tx) error {
		if size := tx.Bucket(dashboardSessions).Stats().KeyN; size != 1 {
			t.Errorf("stored %d sessions after expiration", size)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
