package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/thinkany-ai/imc/internal/event"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/pkg/telegram"
)

// telegramPollTimeout is how long one getUpdates waits for news.
const telegramPollTimeout = 25 * time.Second

// pollTelegram long-polls one bot until ctx ends or the token is revoked.
// The cursor is the next update id: updates are queued before it moves, a
// crash replays them, and the dedupe key (bot + update id) drops repeats.
func (r *Runner) pollTelegram(ctx context.Context, acc *store.Account, creds telegram.Credentials) {
	cl := telegram.New(creds.BotToken, r.cfg.TelegramBaseURL)
	offset, _ := strconv.ParseInt(acc.SyncCursor, 10, 64)
	failures := 0
	sleep := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	timeout := telegramPollTimeout
	if r.cfg.TelegramPollTimeout > 0 {
		timeout = r.cfg.TelegramPollTimeout
	}

	for ctx.Err() == nil {
		updates, err := cl.GetUpdates(ctx, offset, timeout)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if telegram.IsUnauthorized(err) {
				r.expire(ctx, acc)
				return
			}
			failures++
			wait := r.backoff(failures)
			var te *telegram.Error
			if errors.As(err, &te) && te.RetryAfter > 0 {
				wait = time.Duration(te.RetryAfter) * time.Second
			}
			// 409: a webhook is set or another client polls this bot.
			slog.Warn("telegram getUpdates failed", "account", acc.ID, "failures", failures, "error", err)
			if !sleep(wait) {
				return
			}
			continue
		}
		failures = 0

		next := offset
		ok := true
		for _, u := range updates {
			if err := r.handleTelegram(ctx, cl, acc, u); err != nil {
				slog.Warn("queue telegram message failed — will retry the batch", "account", acc.ID, "error", err)
				ok = false
				break
			}
			if u.UpdateID >= next {
				next = u.UpdateID + 1
			}
		}
		if next != offset {
			offset = next
			if err := r.st.SetSyncCursor(ctx, acc.ID, strconv.FormatInt(offset, 10)); err != nil {
				slog.Warn("save telegram cursor failed", "account", acc.ID, "error", err)
			}
		}
		if !ok && !sleep(r.cfg.Backoff) {
			return
		}
	}
}

// handleTelegram turns one update into a message.received event.
func (r *Runner) handleTelegram(ctx context.Context, cl *telegram.Client, acc *store.Account, u telegram.Update) error {
	m := u.Message
	if m == nil || m.From == nil || m.From.IsBot {
		return nil
	}
	text := m.Text
	if text == "" {
		text = m.Caption
	}
	var media []event.MediaRef
	if n := len(m.Photo); n > 0 {
		// Sizes come smallest first; take the largest the API lets us fetch.
		for i := n - 1; i >= 0; i-- {
			if m.Photo[i].FileSize <= telegram.MaxDownload {
				if ref, ok := r.saveTelegramMedia(ctx, cl, acc, m.Photo[i].FileID, "image", ""); ok {
					media = append(media, ref)
				}
				break
			}
		}
	}
	for _, f := range []struct {
		file *telegram.File
		kind string
	}{{m.Document, "file"}, {m.Video, "video"}, {m.Voice, "audio"}, {m.Audio, "audio"}} {
		if f.file == nil || f.file.FileSize > telegram.MaxDownload {
			continue
		}
		k := f.kind
		if k == "file" && strings.HasPrefix(f.file.MimeType, "image/") {
			k = "image"
		}
		if ref, ok := r.saveTelegramMedia(ctx, cl, acc, f.file.FileID, k, f.file.FileName); ok {
			media = append(media, ref)
		}
	}
	if text == "" && len(media) == 0 {
		return nil
	}
	chatType := "dm"
	if m.Chat.Type != "private" {
		chatType = "group"
	}
	chatID := telegram.ChatID(m.Chat.ID)
	msgID := strconv.FormatInt(m.MessageID, 10)
	link, err := r.claimStartLink(ctx, acc, chatID, chatType, text)
	if err != nil {
		return err
	}
	queued, err := event.Queue(ctx, r.st, acc.AppID, acc.ID+":"+chatID,
		fmt.Sprintf("telegram:%s:%d", acc.ExternalID, u.UpdateID), event.Payload{
			Type:    event.MessageReceived,
			Account: event.AccountOf(acc),
			Message: &event.Message{
				ID:       msgID,
				ChatID:   chatID,
				ChatType: chatType,
				Sender: event.Sender{
					ID:       telegram.ChatID(m.From.ID),
					Name:     m.From.Name(),
					Username: m.From.Username,
				},
				Text:  text,
				Media: media,
				Link:  link,
			},
		})
	if err == nil && queued {
		_ = r.st.SetLastMessage(ctx, acc.ID)
		slog.Info("telegram message queued", "account", acc.ID, "message", msgID, "media", len(media))
	}
	return err
}

// claimStartLink resolves "/start lnk_…", a pasted "https://t.me/<bot>?start=lnk_…"
// URL, or a bare "lnk_…" token in a private chat. Nil for any other message.
func (r *Runner) claimStartLink(ctx context.Context, acc *store.Account, chatID, chatType, text string) (*event.Link, error) {
	if chatType != "dm" {
		return nil, nil
	}
	token := extractStartLinkToken(text)
	if token == "" {
		return nil, nil
	}
	data, err := r.st.ClaimLink(ctx, acc.AppID, acc.ID, token, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return &event.Link{Token: token}, nil
	}
	if err != nil {
		return nil, err
	}
	return &event.Link{Token: token, Valid: true, Data: data}, nil
}

func extractStartLinkToken(text string) string {
	t := strings.TrimSpace(text)
	var token string
	switch {
	case strings.HasPrefix(t, "/start "):
		token = strings.TrimSpace(strings.TrimPrefix(t, "/start "))
	case strings.HasPrefix(t, "lnk_"):
		token = t
	case strings.Contains(t, "start=lnk_"):
		if idx := strings.Index(t, "start=lnk_"); idx >= 0 {
			rest := t[idx+len("start="):]
			if cut := strings.IndexAny(rest, "& \t\r\n"); cut >= 0 {
				rest = rest[:cut]
			}
			token = strings.TrimSpace(rest)
		}
	default:
		return ""
	}
	if !strings.HasPrefix(token, "lnk_") || len(token) > 64 || strings.ContainsAny(token, " \t\r\n&?") {
		return ""
	}
	return token
}

func (r *Runner) saveTelegramMedia(ctx context.Context, cl *telegram.Client, acc *store.Account, fileID, kind, filename string) (event.MediaRef, bool) {
	dctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	data, name, err := cl.Download(dctx, fileID)
	if err != nil {
		slog.Warn("telegram attachment download failed", "account", acc.ID, "kind", kind, "error", err)
		return event.MediaRef{}, false
	}
	if filename == "" && kind != "image" {
		filename = name
	}
	ct := http.DetectContentType(data)
	m := &store.Media{
		ID: secret.ID("med_"), AppID: acc.AppID, AccountID: acc.ID,
		ContentType: ct, Filename: filename, Data: data,
		ExpiresAt: store.Now() + r.cfg.MediaTTL.Milliseconds(),
	}
	if err := r.st.PutMedia(ctx, m); err != nil {
		slog.Warn("store attachment failed", "account", acc.ID, "error", err)
		return event.MediaRef{}, false
	}
	return event.MediaRef{ID: m.ID, Kind: kind, ContentType: ct, Filename: filename, Size: m.Size}, true
}
