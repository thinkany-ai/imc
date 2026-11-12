// Package event defines the webhook payloads imc sends to apps and queues
// them in the outbox.
package event

import (
	"context"
	"encoding/json"
	"time"

	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

// Event types.
const (
	MessageReceived     = "message.received"
	AccountConnected    = "account.connected"
	AccountDisconnected = "account.disconnected"
)

// Disconnect reasons.
const (
	ReasonExpired = "expired" // the channel revoked the bot; the owner must rescan
	ReasonRebound = "rebound" // the bot was scanned into another app / owner
)

// Payload is the webhook body.
type Payload struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	CreatedAt string   `json:"createdAt"` // RFC3339
	Account   Account  `json:"account"`
	Message   *Message `json:"message,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

// Account identifies the bot the event is about.
type Account struct {
	ID         string `json:"id"`
	Channel    string `json:"channel"`
	ExternalID string `json:"externalId"`
	Owner      string `json:"owner"`
}

// Message is an inbound chat message.
type Message struct {
	ID       string     `json:"id"`
	ChatID   string     `json:"chatId"`   // reply target for POST /v1/messages
	ChatType string     `json:"chatType"` // "dm" | "group" (WeChat iLink bots are 1:1)
	Sender   Sender     `json:"sender"`
	Text     string     `json:"text"`
	Media    []MediaRef `json:"media,omitempty"`
	// Link is set on a "/start <token>" message that opened a link from
	// POST /v1/accounts/{id}/links. Valid: this chat claimed it and Data is
	// what the app stored; otherwise it was unknown, expired or used.
	Link *Link `json:"link,omitempty"`
}

// Link reports a start link a message opened.
type Link struct {
	Token string `json:"token"`
	Valid bool   `json:"valid"`
	Data  string `json:"data,omitempty"`
}

// Sender is who wrote the message.
type Sender struct {
	ID string `json:"id"`
	// IsOwner is true when the sender is the person who scanned the bot in
	// (known for WeChat), so apps can serve only them.
	IsOwner bool `json:"isOwner"`
	// Name and Username are the sender's display name and @handle where
	// the channel has them (Telegram).
	Name     string `json:"name,omitempty"`
	Username string `json:"username,omitempty"`
}

// MediaRef points at an attachment the app downloads with GET /v1/media/{id}.
type MediaRef struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"` // image | file | video | audio
	ContentType string `json:"contentType"`
	Filename    string `json:"filename,omitempty"`
	Size        int64  `json:"size"`
}

// AccountOf builds the Account block.
func AccountOf(a *store.Account) Account {
	return Account{ID: a.ID, Channel: a.Channel, ExternalID: a.ExternalID, Owner: a.Owner}
}

// Queue writes an event for appID to the outbox. seqKey orders events (one
// chat, or one account for account events); dedupeKey drops repeats ("" =
// none). False when the dedupe key was already queued.
func Queue(ctx context.Context, st *store.Store, appID, seqKey, dedupeKey string, p Payload) (bool, error) {
	if p.ID == "" {
		p.ID = secret.ID("evt_")
	}
	if p.CreatedAt == "" {
		p.CreatedAt = time.UnixMilli(store.Now()).UTC().Format(time.RFC3339Nano)
	}
	body, err := json.Marshal(p)
	if err != nil {
		return false, err
	}
	return st.AddEvent(ctx, &store.Event{
		ID: p.ID, AppID: appID, Type: p.Type, SeqKey: seqKey, DedupeKey: dedupeKey, Payload: string(body),
	})
}
