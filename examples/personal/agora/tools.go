package agora

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	api "github.com/kelos-dev/agora"
	"github.com/kelos-dev/aloop"
)

// Tools scopes reads and replies to a delivered message. Only the signal worker
// can send messages. Chat can read the sources attached to notifications.
func (m *Mailbox) Tools() []aloop.Tool {
	return []aloop.Tool{
		aloop.ChatRead(aloop.ToolSpec{
			Name: "agora_read", Description: "Read the referenced Agora message and its participants",
		}.Bind(m.read)),
		aloop.ChatRead(aloop.ToolSpec{
			Name: "agora_history", Description: "Read up to 10 messages in this Agora conversation after a sequence number. Start at 0",
			Parameters: []string{"after"},
		}.Bind(m.history)),
		aloop.ToolSpec{
			Name: "agora_reply", Description: "Reply to every other participant in the referenced Agora conversation",
			Parameters: []string{"body"}, Effect: true,
		}.Bind(m.reply),
		aloop.ToolSpec{
			Name: "agora_send", Description: "Start an Agora conversation with comma-separated recipient handles",
			Parameters: []string{"recipients", "body"}, Effect: true,
		}.Bind(m.send),
	}
}

func toolError(err error) error {
	var failure *api.APIError
	if errors.As(err, &failure) {
		switch failure.Status {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict:
			return aloop.ToolError(failure.Error())
		}
	}
	return err
}

func (m *Mailbox) message(ctx context.Context, c aloop.Call) (api.Message, error) {
	if c.Entry.Source != "agora" || c.Entry.Ref == "" {
		return api.Message{}, aloop.ToolError("an Agora message entry is required")
	}
	msg, err := m.client.Read(ctx, c.Entry.Ref)
	return msg, toolError(err)
}

func (m *Mailbox) read(ctx context.Context, c aloop.Call) (string, error) {
	msg, err := m.message(ctx, c)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(msg)
	return string(data), err
}

func (m *Mailbox) history(ctx context.Context, c aloop.Call) (string, error) {
	after, err := strconv.ParseInt(c.Args["after"], 10, 64)
	if err != nil || after < 0 {
		return "", aloop.ToolError("after must be a nonnegative sequence number")
	}
	msg, err := m.message(ctx, c)
	if err != nil {
		return "", err
	}
	page, err := m.client.History(ctx, msg.ConversationID, after, 10)
	if err != nil {
		return "", toolError(err)
	}
	data, err := json.Marshal(page)
	return string(data), err
}

func (m *Mailbox) reply(ctx context.Context, c aloop.Call) (string, error) {
	if c.Entry.Source != "agora" || c.Entry.Ref == "" {
		return "", aloop.ToolError("an Agora message entry is required")
	}
	return m.post(ctx, c.Key, api.SendRequest{ReplyTo: c.Entry.Ref, Body: c.Args["body"]})
}

func (m *Mailbox) send(ctx context.Context, c aloop.Call) (string, error) {
	recipients := strings.Split(c.Args["recipients"], ",")
	for i := range recipients {
		recipients[i] = strings.TrimSpace(recipients[i])
	}
	return m.post(ctx, c.Key, api.SendRequest{Recipients: recipients, Body: c.Args["body"]})
}

func (m *Mailbox) post(ctx context.Context, key string, req api.SendRequest) (string, error) {
	msg, err := m.client.Send(ctx, key, req)
	if err != nil {
		return "", toolError(err)
	}
	return fmt.Sprintf("message %s in conversation %s", msg.ID, msg.ConversationID), nil
}
