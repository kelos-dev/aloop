package console

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/kelos-dev/aloop"
)

func testSubscription(t *testing.T, name string) (webpush.Subscription, *ecdh.PrivateKey) {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return webpush.Subscription{
		Endpoint: "https://fcm.googleapis.com/fcm/send/" + name,
		Keys:     webpush.Keys{Auth: base64.RawURLEncoding.EncodeToString(make([]byte, 16)), P256dh: base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())},
	}, key
}

func TestPrivateBrowserSubscriptions(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	push, err := NewBrowserPush(inbox, "mailto:operator@example.test", http.DefaultTransport)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	push.register(mux, dashboardAuth{inbox, "password"})
	sub, _ := testSubscription(t, "device")
	request := func(method, origin, password string, sub webpush.Subscription) int {
		body, err := json.Marshal(sub)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "https://aloop.test/notifications/subscription", bytes.NewReader(body))
		r.Header.Set("Origin", origin)
		r.SetBasicAuth("aloop", password)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	for _, method := range []string{"POST", "DELETE"} {
		if code := request(method, "https://aloop.test", "", sub); code != 401 {
			t.Fatalf("anonymous %s: %d", method, code)
		}
		if code := request(method, "https://other.test", "password", sub); code != 403 {
			t.Fatalf("cross-site %s: %d", method, code)
		}
	}
	for _, endpoint := range []string{"http://fcm.googleapis.com/token", "https://localhost/token", "https://fcm.googleapis.com.example.test/token", "https://user@fcm.googleapis.com/token"} {
		invalid := sub
		invalid.Endpoint = endpoint
		if code := request("POST", "https://aloop.test", "password", invalid); code != 400 {
			t.Fatalf("accepted endpoint %s", endpoint)
		}
	}
	invalid := sub
	invalid.Keys.P256dh = "broken"
	if code := request("POST", "https://aloop.test", "password", invalid); code != 400 {
		t.Fatal("accepted invalid subscription key")
	}
	for _, method := range []string{"POST", "DELETE"} {
		if code := request(method, "https://aloop.test", "password", sub); code != 204 {
			t.Fatalf("valid %s: %d", method, code)
		}
	}
	if err := inbox.ImportNotification("later", "Reminder", time.Now()); err != nil {
		t.Fatal(err)
	}
	if batch, err := inbox.PendingBrowserPushes(); err != nil || len(batch) != 0 {
		t.Fatalf("unsubscribed device has pending delivery: %v", err)
	}
}

type pushService func(*http.Request) (*http.Response, error)

func (f pushService) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func decryptPush(t *testing.T, key *ecdh.PrivateKey, record []byte) []byte {
	t.Helper()
	// The Web Push header holds a 16-byte salt, a 4-byte record size and a length-prefixed P-256 key.
	salt, sender := record[:16], record[21:86]
	public, err := ecdh.P256().NewPublicKey(sender)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := key.ECDH(public)
	if err != nil {
		t.Fatal(err)
	}
	derive := func(secret, salt []byte, info string, size int) []byte {
		t.Helper()
		b, err := hkdf.Key(sha256.New, secret, salt, info, size)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	info := "WebPush: info\x00" + string(key.PublicKey().Bytes()) + string(sender)
	ikm := derive(secret, make([]byte, 16), info, 32)
	block, err := aes.NewCipher(derive(ikm, salt, "Content-Encoding: aes128gcm\x00", 16))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := derive(ikm, salt, "Content-Encoding: nonce\x00", gcm.NonceSize())
	data, err := gcm.Open(nil, nonce, record[86:], nil)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSuffix(bytes.TrimRight(data, "\x00"), []byte{2})
}

func TestBrowserPushPayload(t *testing.T) {
	inbox, err := aloop.OpenInbox(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	sub, key := testSubscription(t, "device")
	if err := inbox.SubscribeBrowser(sub); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	relay := pushService(func(r *http.Request) (*http.Response, error) {
		record, err := io.ReadAll(r.Body)
		if err != nil || len(record) != 1024 {
			t.Fatalf("read %d bytes of Web Push data: %v", len(record), err)
		}
		payload = decryptPush(t, key, record)
		return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
	})
	push, err := NewBrowserPush(inbox, "mailto:operator@example.test", relay)
	if err != nil {
		t.Fatal(err)
	}
	deliver := func(id, body string) {
		t.Helper()
		payload = nil
		if err := push.deliver(t.Context(), map[string]time.Time{}); err != nil {
			t.Fatal(err)
		}
		if payload == nil {
			t.Fatal("no push reached the service")
		}
		var got map[string]string
		if err := json.Unmarshal(payload, &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got["tag"] != fmt.Sprintf("%x", sha256.Sum256([]byte(id))) || got["body"] != body {
			t.Fatal("expected only the message tag and preview")
		}
	}
	if err := inbox.PublishNotification("meeting", "  Garden\tclub\n\nmeets\u00a0  today.\n"); err != nil {
		t.Fatal(err)
	}
	deliver("note:meeting", "Garden club meets today.")

	if err := inbox.SendChat("time", "When?", ""); err != nil {
		t.Fatal(err)
	}
	worker := chatAnswer(`{"answer":"The meeting starts at 4 PM."}`)
	agent, err := aloop.New(inbox, "Answer questions", time.UTC, aloop.PromptTriage(worker), worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	deliver("answer:user:time", "The meeting starts at 4 PM.")

	prefix := strings.Repeat("界", 119)
	if err := inbox.PublishNotification("long", prefix+"🌱!"); err != nil {
		t.Fatal(err)
	}
	deliver("note:long", prefix+"…")

	escaped := strings.Repeat("&", 120)
	if err := inbox.PublishNotification(escaped, escaped); err != nil {
		t.Fatal(err)
	}
	deliver("note:"+escaped, escaped)
	if len(payload) != 804 {
		t.Fatalf("expected 120 six-byte escapes and a 64-byte tag in 804 bytes of JSON, got %d", len(payload))
	}
}

func TestBrowserDeliveryAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	open := func(transport http.RoundTripper) (*aloop.Inbox, *BrowserPush) {
		inbox, err := aloop.OpenInbox(path)
		if err != nil {
			t.Fatal(err)
		}
		push, err := NewBrowserPush(inbox, "https://aloop.test/contact", transport)
		if err != nil {
			t.Fatal(err)
		}
		return inbox, push
	}
	inbox, push := open(http.DefaultTransport)
	originalKey := push.options.VAPIDPublicKey
	if err := inbox.ImportNotification("old", "Prior alert", time.Now()); err != nil {
		t.Fatal(err)
	}
	a, _ := testSubscription(t, "a")
	b, _ := testSubscription(t, "b")
	for _, sub := range []webpush.Subscription{a, b} {
		if err := inbox.SubscribeBrowser(sub); err != nil {
			t.Fatal(err)
		}
	}
	if err := inbox.SendChat("first", "When?", ""); err != nil {
		t.Fatal(err)
	}
	if err := inbox.ImportNotification("due", "Private alert", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := inbox.SubscribeBrowser(a); err != nil {
		t.Fatal(err)
	}
	if err := inbox.Close(); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	relay := pushService(func(r *http.Request) (*http.Response, error) {
		endpoint := r.URL.String()
		calls[endpoint]++
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 1024 || bytes.Contains(body, []byte("Private alert")) || !strings.Contains(r.Header.Get("Authorization"), originalKey) || r.Header.Get("Content-Encoding") != "aes128gcm" {
			t.Fatal("expected encrypted, VAPID-authenticated Web Push")
		}
		status := 201
		if endpoint == a.Endpoint && calls[endpoint] == 1 {
			status = 429
		}
		if endpoint == b.Endpoint {
			status = 410
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": []string{"90"}}, Body: http.NoBody}, nil
	})
	inbox, push = open(relay)
	defer inbox.Close()
	if push.options.VAPIDPublicKey != originalKey {
		t.Fatal("VAPID identity changed on restart")
	}
	batch, err := inbox.PendingBrowserPushes()
	if err != nil || len(batch) != 2 || batch[0].ID != "note:due" || batch[1].ID != "note:due" {
		t.Fatalf("wrong first push: %d pending, error %v", len(batch), err)
	}
	retry := map[string]time.Time{}
	deliver := func() {
		if err := push.deliver(t.Context(), retry); err != nil {
			t.Fatal(err)
		}
	}
	deliver()
	deliver()
	if !retry[a.Endpoint].After(time.Now().Add(time.Minute)) || calls[a.Endpoint] != 1 || calls[b.Endpoint] != 1 {
		t.Fatal("did not honor push service backoff")
	}
	delete(retry, a.Endpoint)
	deliver()
	deliver()
	if calls[a.Endpoint] != 2 || calls[b.Endpoint] != 1 {
		t.Fatal("accepted or expired delivery was repeated")
	}
	worker := chatAnswer(`{"answer":"Confirmed."}`)
	agent, err := aloop.New(inbox, "Answer questions", time.UTC, aloop.PromptTriage(worker), worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	batch, err = inbox.PendingBrowserPushes()
	if err != nil || len(batch) != 1 || batch[0].Role != "assistant" || batch[0].ID != "answer:user:first" || batch[0].Subscription != a {
		t.Fatalf("missing chat reply: %d pending, error %v", len(batch), err)
	}
	if err := inbox.UnsubscribeBrowser(a.Endpoint); err != nil {
		t.Fatal(err)
	}
	if err := inbox.SubscribeBrowser(a); err != nil {
		t.Fatal(err)
	}
	if err := inbox.FinishBrowserPush(batch[0], true); err != nil {
		t.Fatal(err)
	}
	if err := inbox.ImportNotification("next", "Next alert", time.Now()); err != nil {
		t.Fatal(err)
	}
	batch, err = inbox.PendingBrowserPushes()
	if err != nil || len(batch) != 1 || batch[0].ID != "note:next" {
		t.Fatalf("stale response affected resubscription: %d pending, error %v", len(batch), err)
	}
}
