package console

import (
	"context"
	"encoding/xml"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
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

type kelosSnapshot struct {
	Events []struct {
		Type, Text, Status string
		Timestamp          time.Time
	}
	Limited      *bool
	HistoryState *struct {
		ActiveTurnStarted time.Time
		PendingTurn       *struct{ Text string }
	}
}

func (k *Kelos) history(ctx context.Context, s kelosSession) (kelosHistory, error) {
	var h kelosHistory
	select {
	case k.histories <- struct{}{}:
		defer func() { <-k.histories }()
	default:
		return h, kelosFailure(ctx, "history", nil, "busy")
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	// The interactive bridge can acknowledge a pending resume on history completion.
	req, err := http.NewRequestWithContext(ctx, "GET", k.origin+"/api/sessions/"+k.namespace+"/"+s.Name+"/history", nil)
	if err != nil {
		return h, err
	}
	var snapshot kelosSnapshot
	if err := k.readJSON(req, "history", k.token, 1<<20, &snapshot); err != nil {
		return h, err
	}
	if snapshot.Events == nil || snapshot.Limited == nil || snapshot.HistoryState == nil {
		return h, kelosFailure(ctx, "history", nil, "invalid_snapshot")
	}
	h.Started = snapshot.HistoryState.ActiveTurnStarted
	h.Limited = *snapshot.Limited
	for _, event := range snapshot.Events {
		switch event.Type {
		case "user.message", "user.message.steered":
			h.Messages = append(h.Messages, kelosUserMessages(event.Text, event.Timestamp, false)...)
		case "assistant.message", "assistant.delta":
			h.Messages = append(h.Messages, kelosMessage{Sender: "Assistant", Body: event.Text, Time: event.Timestamp})
		case "turn.completed":
			if !event.Timestamp.IsZero() {
				h.Messages = append(h.Messages, kelosMessage{Sender: "Turn " + event.Status, Time: event.Timestamp})
			}
		}
	}
	if pending := snapshot.HistoryState.PendingTurn; pending != nil {
		h.Messages = append(h.Messages, kelosUserMessages(pending.Text, time.Time{}, true)...)
	}
	slices.Reverse(h.Messages)
	if len(h.Messages) > 60 {
		h.Messages = h.Messages[:60]
		h.Limited = true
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
