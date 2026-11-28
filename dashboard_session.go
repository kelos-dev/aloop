package aloop

import (
	"encoding/binary"
	"time"

	bolt "go.etcd.io/bbolt"
)

var dashboardSessions = []byte("dashboard-sessions")

// SaveDashboardSession records a token digest and prunes expired device sessions.
func (i *Inbox) SaveDashboardSession(digest []byte, now, expires time.Time) error {
	return i.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(dashboardSessions)
		c := b.Cursor()
		for k, v := c.First(); k != nil; {
			if int64(binary.BigEndian.Uint64(v)) <= now.Unix() {
				if err := c.Delete(); err != nil {
					return err
				}
				k, v = c.Seek(k)
			} else {
				k, v = c.Next()
			}
		}
		return b.Put(digest, binary.BigEndian.AppendUint64(nil, uint64(expires.Unix())))
	})
}

func (i *Inbox) DashboardSessionValid(digest []byte, now time.Time) (bool, error) {
	var valid bool
	err := i.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(dashboardSessions).Get(digest)
		valid = v != nil && now.Unix() < int64(binary.BigEndian.Uint64(v))
		return nil
	})
	return valid, err
}

func (i *Inbox) DeleteDashboardSession(digest []byte) error {
	return i.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(dashboardSessions).Delete(digest)
	})
}
