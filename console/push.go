package console

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/kelos-dev/aloop"
)

type BrowserPush struct {
	inbox   *aloop.Inbox
	options webpush.Options
}

func NewBrowserPush(inbox *aloop.Inbox, contact string, transport http.RoundTripper) (*BrowserPush, error) {
	u, err := url.Parse(contact)
	if err != nil || inbox == nil || transport == nil {
		return nil, errors.New("web push requires an inbox, contact URI and HTTP transport")
	}
	switch {
	case u.Scheme == "https" && u.Hostname() != "" && u.User == nil:
	case u.Scheme == "mailto":
		addr, err := mail.ParseAddress(u.Opaque)
		if err != nil || addr.Address != u.Opaque {
			return nil, errors.New("invalid web push contact email")
		}
		contact = addr.Address // webpush-go adds the mailto scheme.
	default:
		return nil, errors.New("web_push_contact must be an HTTPS URL or mailto address")
	}
	private, public, err := inbox.BrowserPushKeys()
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &BrowserPush{inbox, webpush.Options{HTTPClient: client, Subscriber: contact, VAPIDPublicKey: public, VAPIDPrivateKey: private, TTL: 86400, RecordSize: 1024}}, nil
}

func validSubscription(sub webpush.Subscription) bool {
	u, err := url.Parse(sub.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" || u.Path == "" || len(sub.Endpoint) > 2048 {
		return false
	}
	// Only browser-operated push services may receive requests from the dashboard.
	host := u.Hostname()
	if host != "fcm.googleapis.com" && host != "updates.push.services.mozilla.com" &&
		!strings.HasSuffix(host, ".push.apple.com") && !strings.HasSuffix(host, ".notify.windows.com") {
		return false
	}
	auth, err := base64.RawURLEncoding.DecodeString(sub.Keys.Auth)
	if err != nil || len(auth) != 16 {
		return false
	}
	key, err := base64.RawURLEncoding.DecodeString(sub.Keys.P256dh)
	if err != nil {
		return false
	}
	_, err = ecdh.P256().NewPublicKey(key)
	return err == nil
}

func (p *BrowserPush) register(mux *http.ServeMux, auth dashboardAuth) {
	mux.HandleFunc("GET /push-worker.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, files, "assets/push-worker.js")
	})
	update := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if status := auth.status(w, r); status != http.StatusOK {
			http.Error(w, http.StatusText(status), status)
			return
		}
		var sub webpush.Subscription
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&sub)
		if err != nil || !validSubscription(sub) {
			http.Error(w, "Invalid browser subscription.", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodDelete {
			err = p.inbox.UnsubscribeBrowser(sub.Endpoint)
		} else {
			err = p.inbox.SubscribeBrowser(sub)
		}
		if err != nil {
			http.Error(w, "Unable to save browser notification settings.", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	handler := http.NewCrossOriginProtection().Handler(update)
	mux.Handle("POST /notifications/subscription", handler)
	mux.Handle("DELETE /notifications/subscription", handler)
}

func (p *BrowserPush) Run(ctx context.Context) {
	retry := map[string]time.Time{}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := p.deliver(ctx, retry); err != nil && ctx.Err() == nil {
			slog.Error("Browser notification delivery failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func notificationBody(text string) string {
	const limit = 120
	body := []rune(strings.Join(strings.Fields(text), " "))
	if len(body) > limit {
		return string(body[:limit-1]) + "…"
	}
	return string(body)
}

func (p *BrowserPush) deliver(ctx context.Context, retry map[string]time.Time) error {
	batch, err := p.inbox.PendingBrowserPushes()
	if err != nil {
		return err
	}
	now := time.Now()
	for endpoint, next := range retry {
		if !now.Before(next) {
			delete(retry, endpoint)
		}
	}
	for _, item := range batch {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, waiting := retry[item.Subscription.Endpoint]; waiting {
			continue
		}
		// A fixed-size tag leaves room for the preview even if every character needs a JSON escape.
		tag := fmt.Sprintf("%x", sha256.Sum256([]byte(item.ID)))
		payload, err := json.Marshal(map[string]string{"tag": tag, "body": notificationBody(item.Text)})
		if err != nil {
			return err
		}
		response, err := webpush.SendNotificationWithContext(ctx, payload, &item.Subscription, &p.options)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Transport errors can include the subscription's secret endpoint URL.
			slog.Warn("Browser push service unavailable")
			retry[item.Subscription.Endpoint] = now.Add(time.Minute)
			continue
		}
		response.Body.Close()
		status := response.StatusCode
		expired := status == http.StatusGone || status == http.StatusNotFound
		if !expired && (status < 200 || status >= 300) {
			retry[item.Subscription.Endpoint] = nextPushAttempt(now, response.Header.Get("Retry-After"))
			slog.Warn("Browser push service rejected delivery", "status", status)
			continue
		}
		if err := p.inbox.FinishBrowserPush(item, expired); err != nil {
			return fmt.Errorf("record browser delivery: %w", err)
		}
	}
	return nil
}

func nextPushAttempt(now time.Time, after string) time.Time {
	if seconds, err := strconv.ParseInt(after, 10, 32); err == nil && seconds > 0 {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if when, err := http.ParseTime(after); err == nil && when.After(now) {
		return when
	}
	return now.Add(time.Minute)
}
