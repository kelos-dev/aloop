package dashboard

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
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

func testSubscription(t *testing.T, name string) webpush.Subscription {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return webpush.Subscription{
		Endpoint: "https://fcm.googleapis.com/fcm/send/" + name,
		Keys:     webpush.Keys{Auth: base64.RawURLEncoding.EncodeToString(make([]byte, 16)), P256dh: base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())},
	}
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
	sub := testSubscription(t, "device")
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
	a, b := testSubscription(t, "a"), testSubscription(t, "b")
	for _, sub := range []webpush.Subscription{a, b} {
		if err := inbox.SubscribeBrowser(sub); err != nil {
			t.Fatal(err)
		}
	}
	if err := inbox.SendChat("first", "When?", "note:old"); err != nil {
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
		if err != nil || len(body) != 1024 || bytes.Contains(body, []byte("note:due")) || !strings.Contains(r.Header.Get("Authorization"), originalKey) || r.Header.Get("Content-Encoding") != "aes128gcm" {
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
		t.Fatalf("wrong first push: %v %v", batch, err)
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
		t.Fatalf("missing chat reply: %v %v", batch, err)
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
		t.Fatalf("stale response affected resubscription: %v %v", batch, err)
	}
}
