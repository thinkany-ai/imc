package runner

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/thinkany-ai/imc/internal/event"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/pkg/ilink"
)

const backoffMax = 60 * time.Second

// pollWeChat long-polls one bot until ctx ends or the token dies. Every
// message is queued before the cursor moves past it; a crash replays the
// batch and the dedupe key (bot + message id) drops the repeats.
func (r *Runner) pollWeChat(ctx context.Context, acc *store.Account, creds ilink.Credentials) {
	cl := ilink.New(creds)
	if r.cfg.CDNBaseURL != "" {
		cl.CDNBaseURL = r.cfg.CDNBaseURL
	}
	cursor := acc.SyncCursor
	failures, emptyExpired := 0, 0
	sleep := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}

	for ctx.Err() == nil {
		resp, err := cl.GetUpdates(ctx, cursor)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failures++
			slog.Warn("wechat getupdates failed", "account", acc.ID, "failures", failures, "error", err)
			if !sleep(r.backoff(failures)) {
				return
			}
			continue
		}
		failures = 0

		if resp.ErrCode == ilink.ErrCodeSessionExpired {
			if cursor != "" {
				slog.Info("wechat cursor rotated, resetting", "account", acc.ID)
				cursor = ""
				_ = r.st.SetSyncCursor(ctx, acc.ID, "")
				if !sleep(5 * time.Second) {
					return
				}
				continue
			}
			// A SessionExpired reply to an empty cursor is ambiguous (a fresh
			// bot that hasn't had a message yet, or a revoked token): only
			// ExpiredAfter of them in a row mean the token is dead.
			emptyExpired++
			if emptyExpired < r.cfg.ExpiredAfter {
				if !sleep(r.backoff(emptyExpired)) {
					return
				}
				continue
			}
			r.expire(ctx, acc)
			return
		}
		if resp.Ret != 0 && resp.ErrCode != 0 {
			slog.Warn("wechat server error", "account", acc.ID, "ret", resp.Ret, "errcode", resp.ErrCode, "errmsg", resp.ErrMsg)
			if !sleep(r.cfg.Backoff) {
				return
			}
			continue
		}
		emptyExpired = 0

		ok := true
		for _, m := range resp.Msgs {
			if err := r.handleWeChat(ctx, cl, acc, creds, m); err != nil {
				slog.Warn("queue wechat message failed — will retry the batch", "account", acc.ID, "error", err)
				ok = false
				break
			}
		}
		if !ok {
			if !sleep(r.cfg.Backoff) {
				return
			}
			continue // same cursor: replay; dedupe drops what was queued
		}
		if resp.GetUpdatesBuf != "" && resp.GetUpdatesBuf != cursor {
			cursor = resp.GetUpdatesBuf
			if err := r.st.SetSyncCursor(ctx, acc.ID, cursor); err != nil {
				slog.Warn("save wechat cursor failed", "account", acc.ID, "error", err)
			}
		}
	}
}

func (r *Runner) backoff(failures int) time.Duration {
	d := r.cfg.Backoff
	for i := 1; i < failures; i++ {
		d *= 2
		if d >= backoffMax {
			return backoffMax
		}
	}
	return d
}

// handleWeChat turns one iLink message into a message.received event.
func (r *Runner) handleWeChat(ctx context.Context, cl *ilink.Client, acc *store.Account, creds ilink.Credentials, m ilink.Message) error {
	if m.MessageType != ilink.MsgTypeUser || m.MessageState != ilink.MsgStateFinish || m.FromUserID == "" {
		return nil // our own echoes, or a voice message still transcribing
	}
	var texts []string
	var media []event.MediaRef
	for _, it := range m.ItemList {
		switch it.Type {
		case ilink.ItemText:
			if it.TextItem != nil && it.TextItem.Text != "" {
				texts = append(texts, it.TextItem.Text)
			}
		case ilink.ItemVoice:
			// iLink ships the speech-to-text transcription.
			if it.VoiceItem != nil && it.VoiceItem.Text != "" {
				texts = append(texts, it.VoiceItem.Text)
			}
		case ilink.ItemImage:
			if it.ImageItem != nil {
				if ref, ok := r.saveMedia(ctx, cl, acc, it.ImageItem.Media, "image", ""); ok {
					media = append(media, ref)
				}
			}
		case ilink.ItemFile:
			if it.FileItem != nil {
				if ref, ok := r.saveMedia(ctx, cl, acc, it.FileItem.Media, "file", it.FileItem.FileName); ok {
					media = append(media, ref)
				}
			}
		case ilink.ItemVideo:
			if it.VideoItem != nil {
				if ref, ok := r.saveMedia(ctx, cl, acc, it.VideoItem.Media, "video", ""); ok {
					media = append(media, ref)
				}
			}
		}
	}
	if len(texts) == 0 && len(media) == 0 {
		return nil
	}
	if m.ContextToken != "" {
		if err := r.st.SetChatToken(ctx, acc.ID, m.FromUserID, m.ContextToken); err != nil {
			return err
		}
	}
	msgID := strconv.FormatInt(m.MessageID, 10)
	dedupe := ""
	if m.MessageID != 0 {
		dedupe = fmt.Sprintf("wechat:%s:%d", acc.ExternalID, m.MessageID)
	}
	queued, err := event.Queue(ctx, r.st, acc.AppID, acc.ID+":"+m.FromUserID, dedupe, event.Payload{
		Type:    event.MessageReceived,
		Account: event.AccountOf(acc),
		Message: &event.Message{
			ID:       msgID,
			ChatID:   m.FromUserID,
			ChatType: "dm",
			Sender:   event.Sender{ID: m.FromUserID, IsOwner: creds.UserID != "" && m.FromUserID == creds.UserID},
			Text:     strings.Join(texts, "\n"),
			Media:    media,
		},
	})
	if err == nil && queued {
		_ = r.st.SetLastMessage(ctx, acc.ID)
		slog.Info("wechat message queued", "account", acc.ID, "message", msgID, "media", len(media))
	}
	return err
}

// saveMedia downloads and stores an inbound attachment for the app to
// fetch. A failed download drops just that attachment.
func (r *Runner) saveMedia(ctx context.Context, cl *ilink.Client, acc *store.Account, mi *ilink.MediaInfo, kind, filename string) (event.MediaRef, bool) {
	if mi == nil || mi.EncryptQueryParam == "" {
		return event.MediaRef{}, false
	}
	dctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	data, err := cl.Download(dctx, mi)
	if err != nil {
		slog.Warn("wechat attachment download failed", "account", acc.ID, "kind", kind, "error", err)
		return event.MediaRef{}, false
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

// expire marks a bot whose token the channel revoked and tells its app.
func (r *Runner) expire(ctx context.Context, acc *store.Account) {
	slog.Warn("bot token expired — owner must reconnect", "account", acc.ID, "channel", acc.Channel)
	if err := r.st.SetAccountStatus(ctx, acc.ID, store.AccountExpired); err != nil {
		slog.Error("mark account expired failed", "account", acc.ID, "error", err)
		return
	}
	_ = r.st.SetSyncCursor(ctx, acc.ID, "")
	acc.Status = store.AccountExpired
	if _, err := event.Queue(ctx, r.st, acc.AppID, acc.ID, "", event.Payload{
		Type: event.AccountDisconnected, Account: event.AccountOf(acc), Reason: event.ReasonExpired,
	}); err != nil {
		slog.Error("queue account.disconnected failed", "account", acc.ID, "error", err)
	}
	_ = r.st.ReleaseLease(ctx, acc.ID, r.cfg.Pod)
}
