package console

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type kelosMessage struct {
	Sender, Body, Handle string
	Time                 time.Time
	Truncated, Queued    bool
}

type kelosHistory struct {
	Messages []kelosMessage
	Started  time.Time
	Limited  bool
}

type kelosEvent struct {
	Type, Text, Status, RequestID, HistoryCursor string
	HistoryPage, HistoryLimited                  bool
	Timestamp                                    time.Time
	HistoryState                                 struct {
		ActiveTurnStarted time.Time
		PendingTurn       *struct{ Text string }
	}
}

func (k *Kelos) history(ctx context.Context, s kelosSession) (kelosHistory, error) {
	var h kelosHistory
	select {
	case k.bridges <- struct{}{}:
		defer func() { <-k.bridges }()
	default:
		return h, kelosFailure(ctx, "history", nil, "busy")
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, k.endpoint(s, "connect"), &websocket.DialOptions{
		HTTPClient: &k.client,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + k.token}},
	})
	if err != nil {
		return h, kelosFailure(ctx, "history", resp, proxyFailure(err))
	}
	defer conn.CloseNow()
	conn.SetReadLimit(256 << 10)
	var requestID string
	request := map[string]any{"type": "subscribe", "historyBounds": true, "historyItems": 30, "historyBytes": 128 << 10}
	budget := 1 << 20
	for page := range 3 {
		if err := wsjson.Write(ctx, conn, request); err != nil {
			return h, kelosFailure(ctx, "history", resp, proxyFailure(err))
		}
		var start *kelosEvent
		var messages []kelosMessage
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return h, kelosFailure(ctx, "history", resp, proxyFailure(err))
			}
			budget -= len(data)
			var event kelosEvent
			if budget < 0 || json.Unmarshal(data, &event) != nil {
				return h, kelosFailure(ctx, "history", resp, "invalid_data")
			}
			// Live events can arrive between the subscription and older pages.
			if start == nil {
				if event.Type == "error" {
					return h, kelosFailure(ctx, "history", resp, "unavailable")
				}
				if event.Type == "history.start" && event.HistoryPage == (page > 0) && event.RequestID == requestID {
					start = &event
				}
				continue
			}
			if event.Type == "history.end" {
				if event.RequestID != start.RequestID || event.HistoryPage != start.HistoryPage {
					return h, kelosFailure(ctx, "history", resp, "page_mismatch")
				}
				if page == 0 {
					h.Started = event.HistoryState.ActiveTurnStarted
					if pending := event.HistoryState.PendingTurn; pending != nil {
						messages = append(messages, kelosUserMessages(pending.Text, time.Time{}, true)...)
					}
				}
				break
			}
			switch event.Type {
			case "user.message", "user.message.steered":
				messages = append(messages, kelosUserMessages(event.Text, event.Timestamp, false)...)
			case "assistant.message", "assistant.delta":
				messages = append(messages, kelosMessage{Sender: "Assistant", Body: event.Text, Time: event.Timestamp})
			case "turn.completed":
				if !event.Timestamp.IsZero() {
					messages = append(messages, kelosMessage{Sender: "Turn " + event.Status, Time: event.Timestamp})
				}
			}
		}
		slices.Reverse(messages)
		h.Messages = append(h.Messages, messages...)
		if len(h.Messages) > 60 {
			h.Messages = h.Messages[:60]
			h.Limited = true
			break
		}
		h.Limited = start.HistoryLimited || start.HistoryCursor != ""
		if start.HistoryCursor == "" || len(h.Messages) >= 30 {
			break
		}
		requestID = strconv.Itoa(page + 1)
		request = map[string]any{"type": "history", "requestId": requestID, "historyCursor": start.HistoryCursor}
	}
	return h, nil
}

// Agora escapes line breaks in XML. A runtime history cut can insert a
// literal gap in an envelope, even in the middle of an XML escape.
var agoraLine = regexp.MustCompile("(?m)^<agora-message [^\\n]*(?:\\n… history item truncated …\\n[^\\n]*)?$")

var consoleSender = regexp.MustCompile(`(?:^|\n\n)\[Message from ([^\]\n]+)\]\n`)

func kelosUserMessages(text string, at time.Time, queued bool) []kelosMessage {
	var messages []kelosMessage
	addText := func(body string) {
		body = strings.Trim(body, "\n")
		if body == "" {
			return
		}
		sender := "User"
		offset := 0
		for _, match := range consoleSender.FindAllStringSubmatchIndex(body, -1) {
			if match[0] > offset {
				messages = append(messages, kelosMessage{Sender: sender, Body: body[offset:match[0]], Time: at, Queued: queued})
			}
			sender = body[match[2]:match[3]] + " · unverified"
			offset = match[1]
		}
		if offset < len(body) {
			messages = append(messages, kelosMessage{Sender: sender, Body: body[offset:], Time: at, Queued: queued})
		}
	}
	offset := 0
	for _, span := range agoraLine.FindAllStringIndex(text, -1) {
		addText(text[offset:span[0]])
		messages = append(messages, kelosDelivery(text[span[0]:span[1]], at, queued))
		offset = span[1]
	}
	addText(text[offset:])
	return messages
}

func kelosDelivery(part string, at time.Time, queued bool) kelosMessage {
	var delivery struct {
		XMLName      xml.Name `xml:"agora-message"`
		Handle       string   `xml:"from,attr"`
		ID           string   `xml:"id,attr"`
		Conversation string   `xml:"conversation,attr"`
		Name         string   `xml:"from-name,attr"`
		Created      string   `xml:"created-at,attr"`
		Truncated    bool     `xml:"truncated,attr"`
		Body         string   `xml:",chardata"`
	}
	if xml.Unmarshal([]byte(part), &delivery) != nil || delivery.Handle == "" ||
		delivery.ID == "" || delivery.Conversation == "" || !strings.HasSuffix(part, "</agora-message>") ||
		strings.Contains(part, "\n… history item truncated …\n") {
		return kelosMessage{Sender: "Agora · unverified", Body: "Incomplete delivery. Message unavailable.", Queued: queued}
	}
	name := strings.TrimSpace(delivery.Name)
	if name == "" {
		name = delivery.Handle
	}
	created, err := time.Parse(time.RFC3339Nano, delivery.Created)
	if err != nil {
		created = at
	}
	return kelosMessage{
		Sender: name, Handle: delivery.Handle, Body: delivery.Body, Time: created,
		Truncated: delivery.Truncated, Queued: queued,
	}
}
