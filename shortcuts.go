package aloop

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"

	bolt "go.etcd.io/bbolt"
)

var shortcutsKeys = []byte("shortcuts")
var shortcutsDigest = []byte("token-digest")

var ErrShortcutsConnected = errors.New("a Shortcuts token is already active")

// ConnectShortcuts returns the submission token once. Only its digest is persisted.
func (i *Inbox) ConnectShortcuts() (string, error) {
	token := rand.Text()
	digest := sha256.Sum256([]byte(token))
	err := i.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(shortcutsKeys)
		if b.Get(shortcutsDigest) != nil {
			return ErrShortcutsConnected
		}
		return b.Put(shortcutsDigest, digest[:])
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

func (i *Inbox) DisconnectShortcuts() error {
	return i.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(shortcutsKeys).Delete(shortcutsDigest)
	})
}

func (i *Inbox) ShortcutsConnected() (bool, error) {
	var connected bool
	err := i.db.View(func(tx *bolt.Tx) error {
		connected = tx.Bucket(shortcutsKeys).Get(shortcutsDigest) != nil
		return nil
	})
	return connected, err
}

func (i *Inbox) ShortcutsTokenValid(token string) (bool, error) {
	digest := sha256.Sum256([]byte(token))
	var valid bool
	err := i.db.View(func(tx *bolt.Tx) error {
		valid = subtle.ConstantTimeCompare(tx.Bucket(shortcutsKeys).Get(shortcutsDigest), digest[:]) == 1
		return nil
	})
	return valid, err
}
