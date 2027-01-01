package aloop

import (
	"encoding/binary"
	"encoding/json"

	webpush "github.com/SherClockHolmes/webpush-go"
	bolt "go.etcd.io/bbolt"
)

var pushKeys = []byte("web-push-keys")
var pushDevices = []byte("web-push-devices")

// BrowserPushKeys returns the persistent VAPID identity for this dashboard.
func (i *Inbox) BrowserPushKeys() (private, public string, err error) {
	err = i.db.Update(func(tx *bolt.Tx) error {
		keys := tx.Bucket(pushKeys)
		private, public = string(keys.Get([]byte("private"))), string(keys.Get([]byte("public")))
		if private != "" {
			return nil
		}
		var err error
		private, public, err = webpush.GenerateVAPIDKeys()
		if err != nil {
			return err
		}
		if err := keys.Put([]byte("private"), []byte(private)); err != nil {
			return err
		}
		return keys.Put([]byte("public"), []byte(public))
	})
	return
}

type browserDevice struct {
	Subscription webpush.Subscription
	Cursor       uint64
}

func (i *Inbox) SubscribeBrowser(sub webpush.Subscription) error {
	return i.db.Update(func(tx *bolt.Tx) error {
		devices := tx.Bucket(pushDevices)
		device := browserDevice{Subscription: sub, Cursor: tx.Bucket(chatLog).Sequence()}
		if prior := devices.Get([]byte(sub.Endpoint)); prior != nil {
			var existing browserDevice
			if err := json.Unmarshal(prior, &existing); err != nil {
				return err
			}
			if existing.Subscription == sub {
				return nil
			}
		}
		value, err := json.Marshal(device)
		if err != nil {
			return err
		}
		return devices.Put([]byte(sub.Endpoint), value)
	})
}

func (i *Inbox) UnsubscribeBrowser(endpoint string) error {
	return i.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(pushDevices).Delete([]byte(endpoint))
	})
}

type BrowserPush struct {
	ID, Role, Text string
	Subscription   webpush.Subscription
	sequence       uint64
}

// PendingBrowserPushes returns the first unread alert or answer for each device.
func (i *Inbox) PendingBrowserPushes() ([]BrowserPush, error) {
	var pushes []BrowserPush
	err := i.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(pushDevices).ForEach(func(_, value []byte) error {
			var device browserDevice
			if err := json.Unmarshal(value, &device); err != nil {
				return err
			}
			c := tx.Bucket(chatLog).Cursor()
			for k, v := c.Seek(binary.BigEndian.AppendUint64(nil, device.Cursor+1)); k != nil; k, v = c.Next() {
				var m struct{ ID, Role, Text string }
				if err := json.Unmarshal(v, &m); err != nil {
					return err
				}
				if m.Role == "notification" || m.Role == "assistant" {
					pushes = append(pushes, BrowserPush{m.ID, m.Role, m.Text, device.Subscription, binary.BigEndian.Uint64(k)})
					break
				}
			}
			return nil
		})
	})
	return pushes, err
}

// FinishBrowserPush advances a delivered message or forgets an expired subscription.
func (i *Inbox) FinishBrowserPush(p BrowserPush, expired bool) error {
	return i.db.Update(func(tx *bolt.Tx) error {
		devices := tx.Bucket(pushDevices)
		endpoint := []byte(p.Subscription.Endpoint)
		value := devices.Get(endpoint)
		if value == nil {
			return nil
		}
		var device browserDevice
		if err := json.Unmarshal(value, &device); err != nil {
			return err
		}
		// An in-flight response may arrive after the browser subscribes again.
		if device.Subscription != p.Subscription || device.Cursor >= p.sequence {
			return nil
		}
		if expired {
			return devices.Delete(endpoint)
		}
		device.Cursor = p.sequence
		data, err := json.Marshal(device)
		if err != nil {
			return err
		}
		return devices.Put(endpoint, data)
	})
}
