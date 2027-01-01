package console

import (
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/kelos-dev/aloop"
)

type chatDraft struct {
	Request, Message, Reply string
}

func registerChat(mux *http.ServeMux, inbox *aloop.Inbox, auth dashboardAuth, cfg Config, renderSignIn http.HandlerFunc) {
	post := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		status := auth.status(w, r)
		needsSignIn := status == http.StatusUnauthorized && browserNavigation(r)
		if status != http.StatusOK && !needsSignIn {
			http.Error(w, http.StatusText(status), status)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid chat form.", http.StatusBadRequest)
			return
		}
		if needsSignIn {
			if !auth.passwordMatches(r.PostForm.Get("password")) {
				renderSignIn(w, r)
				return
			}
			if !auth.issueSession(w, r, r.PostForm.Get("remember") == "on") {
				return
			}
		}
		if cfg.Google != nil && strings.TrimSpace(r.PostForm.Get("message")) == "/connect" {
			http.Redirect(w, r, "/chat?connect=google", http.StatusSeeOther)
			return
		}
		request := r.PostForm.Get("request")
		err := inbox.SendChat(request, r.PostForm.Get("message"), r.PostForm.Get("reply"))
		if errors.Is(err, aloop.ErrChatMessage) {
			http.Error(w, "Enter a message of up to 4096 characters and select an existing reply target.", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "Unable to save the message.", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/chat?after="+url.QueryEscape("user:"+request)+"#compose", http.StatusSeeOther)
	})
	protection := http.NewCrossOriginProtection()
	mux.Handle("POST /chat", protection.Handler(post))
	mux.Handle("POST /chat/action", protection.Handler(cfg.chatAction(auth)))
	mux.Handle("POST /chat/read", protection.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if status := auth.status(w, r); status != http.StatusOK {
			http.Error(w, http.StatusText(status), status)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid read position.", http.StatusBadRequest)
			return
		}
		err := inbox.MarkChatRead(r.PostForm.Get("message"))
		if errors.Is(err, aloop.ErrChatMessage) {
			http.Error(w, "Invalid read position.", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "Unable to save read position.", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))
}

func (v *view) loadChat(inbox *aloop.Inbox, query url.Values) error {
	v.RequestID = rand.Text()
	var page aloop.ChatPage
	var err error
	if id := query.Get("source"); id != "" {
		page, err = inbox.ConversationPageAt(id, 50)
	} else {
		page, err = inbox.ConversationPage(query.Get("before"), query.Get("after"), 50)
	}
	if err != nil {
		return err
	}
	v.ChatPage = page
	v.Quotes = map[string]string{}
	for index, m := range v.Chat {
		if m.ReplyTo == "" || (m.Role == "assistant" && index > 0 && v.Chat[index-1].ID == m.ReplyTo) {
			continue
		}
		parent, err := inbox.ChatMessage(m.ReplyTo)
		if err != nil {
			return err
		}
		v.Quotes[m.ID] = parent.Text
	}
	if id := query.Get("reply"); id != "" {
		m, err := inbox.ChatMessage(id)
		if err != nil {
			return err
		}
		if m.Role != "notification" {
			v.Reply = &m
		}
	}
	return nil
}
