package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/pkg/ilink"
	"github.com/thinkany-ai/imc/pkg/imtext"
	"github.com/thinkany-ai/imc/pkg/telegram"
)

const (
	maxSendBody   = 40 << 20
	maxMediaBytes = 25 << 20
	maxTextRunes  = 20000

	mediaRetryDelay = 2 * time.Second
)

// attachment is a file to send: an uploaded mediaId, or inline base64 data.
type attachment struct {
	MediaID     string `json:"mediaId,omitempty"`
	Data        string `json:"data,omitempty"` // base64
	Filename    string `json:"filename,omitempty"`
	ContentType string `json:"contentType,omitempty"`
}

// POST /v1/messages
//
//	{"accountId", "chatId", "text"?, "format"?: "markdown"|"plain", "media"?: [attachment]}
//
// Markdown (the default) is flattened to plain text; the "<|split|>" marker
// splits the text into separate bubbles. Any pod can send: the chat's reply
// context lives in the database.
func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request, a *store.App) {
	var req struct {
		AccountID string       `json:"accountId"`
		ChatID    string       `json:"chatId"`
		Text      string       `json:"text"`
		Format    string       `json:"format"`
		Media     []attachment `json:"media"`
	}
	if !decode(w, r, maxSendBody, &req) {
		return
	}
	if req.ChatID == "" || (strings.TrimSpace(req.Text) == "" && len(req.Media) == 0) {
		writeErr(w, http.StatusBadRequest, "invalid_request", "chatId and text or media are required")
		return
	}
	if utf8.RuneCountInString(req.Text) > maxTextRunes {
		writeErr(w, http.StatusBadRequest, "invalid_request", "text is too long")
		return
	}
	if len(req.Media) > 10 {
		writeErr(w, http.StatusBadRequest, "invalid_request", "at most 10 attachments per message")
		return
	}
	// Resolve attachments before sending anything, so a bad one fails the
	// whole call instead of half-sending it.
	type file struct {
		data            []byte
		filename, ctype string
	}
	files := make([]file, 0, len(req.Media))
	for _, m := range req.Media {
		switch {
		case m.MediaID != "":
			med, err := s.st.GetMedia(r.Context(), a.ID, m.MediaID)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "invalid_request", "unknown or expired mediaId "+m.MediaID)
				return
			}
			fn, ct := m.Filename, m.ContentType
			if fn == "" {
				fn = med.Filename
			}
			if ct == "" {
				ct = med.ContentType
			}
			files = append(files, file{med.Data, fn, ct})
		case m.Data != "":
			data, err := base64.StdEncoding.DecodeString(m.Data)
			if err != nil || len(data) == 0 || len(data) > maxMediaBytes {
				writeErr(w, http.StatusBadRequest, "invalid_request", "media data must be base64, 1 byte – 25 MB")
				return
			}
			files = append(files, file{data, m.Filename, m.ContentType})
		default:
			writeErr(w, http.StatusBadRequest, "invalid_request", "each media item needs mediaId or data")
			return
		}
	}

	out, ok := s.sender(w, r, a, req.AccountID, req.ChatID)
	if !ok {
		return
	}
	sent := 0
	for _, part := range imtext.Split(req.Text) {
		if strings.TrimSpace(part) == "" {
			continue
		}
		n, err := out.text(r.Context(), part, req.Format)
		sent += n
		if err != nil {
			slog.Warn("send text failed", "app", a.ID, "account", req.AccountID, "sent", sent, "error", err)
			writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
			return
		}
	}
	for _, f := range files {
		started := time.Now()
		err := out.media(r.Context(), f.data, f.filename, f.ctype)
		if err != nil && out.retryMedia && r.Context().Err() == nil {
			// The CDN upload or the send fails now and then; once more
			// after a moment usually goes through.
			slog.Warn("send media failed, retrying", "app", a.ID, "account", req.AccountID,
				"filename", f.filename, "bytes", len(f.data), "error", err)
			select {
			case <-time.After(mediaRetryDelay):
				err = out.media(r.Context(), f.data, f.filename, f.ctype)
			case <-r.Context().Done():
			}
		}
		if err != nil {
			slog.Warn("send media failed", "app", a.ID, "account", req.AccountID,
				"filename", f.filename, "bytes", len(f.data), "sent", sent, "error", err)
			writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
			return
		}
		slog.Info("media sent", "app", a.ID, "account", req.AccountID,
			"filename", f.filename, "bytes", len(f.data), "took", time.Since(started).Round(time.Millisecond))
		sent++
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sent": sent})
}

// wechatText flattens markdown for WeChat, unless format is "plain".
func wechatText(part, format string) string {
	if format == "plain" {
		return part
	}
	return ilink.StripMarkdown(imtext.FlattenTables(part))
}

// chatSender sends into one chat of one bot, whatever the channel.
type chatSender struct {
	// text sends one bubble (it may take several messages); it returns how
	// many went out.
	text   func(ctx context.Context, part, format string) (int, error)
	media  func(ctx context.Context, data []byte, filename, contentType string) error
	typing func(ctx context.Context) error
	// retryMedia: try a failed media send once more after a moment. WeChat
	// retries its CDN upload itself (smaller each time).
	retryMedia bool
}

func wechatSender(cl *ilink.Client, chatID, token string) chatSender {
	return chatSender{
		text: func(ctx context.Context, part, format string) (int, error) {
			t := wechatText(part, format)
			if strings.TrimSpace(t) == "" {
				return 0, nil
			}
			if err := cl.SendText(ctx, chatID, token, t); err != nil {
				return 0, err
			}
			return 1, nil
		},
		media: func(ctx context.Context, data []byte, fn, ct string) error {
			return cl.SendMedia(ctx, chatID, token, data, fn, ct)
		},
		typing: func(ctx context.Context) error { return cl.SendTyping(ctx, chatID, token) },
	}
}

// telegramSender renders markdown as Telegram HTML (falling back to plain
// text when Telegram refuses the markup) and splits long text.
func telegramSender(cl *telegram.Client, chatID string) chatSender {
	return chatSender{
		text: func(ctx context.Context, part, format string) (int, error) {
			if format != "plain" {
				part = imtext.FlattenTables(part)
			}
			n := 0
			for _, chunk := range telegram.Chunks(part) {
				var err error
				if format == "plain" {
					err = cl.SendText(ctx, chatID, chunk, "")
				} else if err = cl.SendText(ctx, chatID, telegram.HTML(chunk), "HTML"); telegram.IsParseError(err) {
					err = cl.SendText(ctx, chatID, ilink.StripMarkdown(chunk), "")
				}
				if err != nil {
					return n, err
				}
				n++
			}
			return n, nil
		},
		media: func(ctx context.Context, data []byte, fn, ct string) error {
			return cl.SendMedia(ctx, chatID, data, fn, ct)
		},
		typing:     func(ctx context.Context) error { return cl.SendTyping(ctx, chatID) },
		retryMedia: true,
	}
}

// POST /v1/typing {"accountId", "chatId"} — shows "typing…" for a few
// seconds; repeat every ~5s while the reply is being produced.
func (s *Server) sendTyping(w http.ResponseWriter, r *http.Request, a *store.App) {
	var req struct {
		AccountID string `json:"accountId"`
		ChatID    string `json:"chatId"`
	}
	if !decode(w, r, 4<<10, &req) {
		return
	}
	if req.ChatID == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "chatId is required")
		return
	}
	out, ok := s.sender(w, r, a, req.AccountID, req.ChatID)
	if !ok {
		return
	}
	if err := out.typing(r.Context()); err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// sender loads the app's active account and a sender into chatID on it.
func (s *Server) sender(w http.ResponseWriter, r *http.Request, a *store.App, accountID, chatID string) (chatSender, bool) {
	if accountID == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "accountId is required")
		return chatSender{}, false
	}
	acc, err := s.st.GetAppAccount(r.Context(), a.ID, accountID)
	if err != nil {
		writeServerErr(w, err)
		return chatSender{}, false
	}
	if acc.Status != store.AccountActive {
		writeErr(w, http.StatusConflict, "account_inactive", "account is "+acc.Status+"; the owner must connect it again")
		return chatSender{}, false
	}
	raw, err := s.box.Open(acc.Credentials)
	if err != nil {
		writeServerErr(w, err)
		return chatSender{}, false
	}
	switch acc.Channel {
	case "wechat":
		var creds ilink.Credentials
		if err := json.Unmarshal([]byte(raw), &creds); err != nil {
			writeServerErr(w, err)
			return chatSender{}, false
		}
		if s.cfg.ILinkBaseURL != "" {
			creds.BaseURL = s.cfg.ILinkBaseURL
		}
		cl := ilink.New(creds)
		if s.cfg.CDNBaseURL != "" {
			cl.CDNBaseURL = s.cfg.CDNBaseURL
		}
		token, err := s.st.ChatToken(r.Context(), acc.ID, chatID)
		if err != nil {
			writeServerErr(w, err)
			return chatSender{}, false
		}
		return wechatSender(cl, chatID, token), true
	case "telegram":
		var creds telegram.Credentials
		if err := json.Unmarshal([]byte(raw), &creds); err != nil || creds.BotToken == "" {
			writeServerErr(w, errors.New("bad telegram credentials"))
			return chatSender{}, false
		}
		return telegramSender(telegram.New(creds.BotToken, s.cfg.TelegramBaseURL), chatID), true
	}
	writeErr(w, http.StatusBadRequest, "invalid_request", "unsupported channel "+acc.Channel)
	return chatSender{}, false
}

// POST /v1/media?filename=report.pdf (raw body, Content-Type set) → {"media": {...}}
// Kept 24h; reference it as {"mediaId"} in POST /v1/messages.
func (s *Server) uploadMedia(w http.ResponseWriter, r *http.Request, a *store.App) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMediaBytes))
	if err != nil || len(data) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request", "body must be the file, 1 byte – 25 MB")
		return
	}
	ct := r.Header.Get("Content-Type")
	if ct == "" || ct == "application/octet-stream" {
		ct = http.DetectContentType(data)
	}
	m := &store.Media{
		ID: secret.ID("med_"), AppID: a.ID, ContentType: ct,
		Filename: r.URL.Query().Get("filename"), Data: data,
		ExpiresAt: store.Now() + s.cfg.MediaTTLMs,
	}
	if err := s.st.PutMedia(r.Context(), m); err != nil {
		writeServerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"media": m})
}

// GET /v1/media/{id} → the bytes (inbound attachments and uploads).
func (s *Server) getMedia(w http.ResponseWriter, r *http.Request, a *store.App) {
	m, err := s.st.GetMedia(r.Context(), a.ID, r.PathValue("id"))
	if err != nil {
		writeServerErr(w, err)
		return
	}
	w.Header().Set("Content-Type", m.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if m.Filename != "" {
		w.Header().Set("Content-Disposition", `attachment; filename*=UTF-8''`+url.PathEscape(m.Filename))
	}
	_, _ = w.Write(m.Data)
}
