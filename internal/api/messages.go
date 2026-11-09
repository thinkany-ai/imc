package api

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/pkg/ilink"
	"github.com/thinkany-ai/imc/pkg/imtext"
)

const (
	maxSendBody   = 40 << 20
	maxMediaBytes = 25 << 20
	maxTextRunes  = 20000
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

	cl, acc, ok := s.wechatClient(w, r, a, req.AccountID)
	if !ok {
		return
	}
	token, err := s.st.ChatToken(r.Context(), acc.ID, req.ChatID)
	if err != nil {
		writeServerErr(w, err)
		return
	}
	sent := 0
	for _, bubble := range bubbles(req.Text, req.Format) {
		if err := cl.SendText(r.Context(), req.ChatID, token, bubble); err != nil {
			writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
			return
		}
		sent++
	}
	for _, f := range files {
		if err := cl.SendMedia(r.Context(), req.ChatID, token, f.data, f.filename, f.ctype); err != nil {
			writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
			return
		}
		sent++
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sent": sent})
}

// bubbles splits text on the split marker and, unless format is "plain",
// flattens markdown for WeChat.
func bubbles(text, format string) []string {
	var out []string
	for _, part := range imtext.Split(text) {
		if format != "plain" {
			part = ilink.StripMarkdown(imtext.FlattenTables(part))
		}
		if strings.TrimSpace(part) != "" {
			out = append(out, part)
		}
	}
	return out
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
	cl, acc, ok := s.wechatClient(w, r, a, req.AccountID)
	if !ok {
		return
	}
	token, err := s.st.ChatToken(r.Context(), acc.ID, req.ChatID)
	if err != nil {
		writeServerErr(w, err)
		return
	}
	if err := cl.SendTyping(r.Context(), req.ChatID, token); err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// wechatClient loads the app's active wechat account and an iLink client
// for it.
func (s *Server) wechatClient(w http.ResponseWriter, r *http.Request, a *store.App, accountID string) (*ilink.Client, *store.Account, bool) {
	if accountID == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "accountId is required")
		return nil, nil, false
	}
	acc, err := s.st.GetAppAccount(r.Context(), a.ID, accountID)
	if err != nil {
		writeServerErr(w, err)
		return nil, nil, false
	}
	if acc.Status != store.AccountActive {
		writeErr(w, http.StatusConflict, "account_inactive", "account is "+acc.Status+"; the owner must scan again")
		return nil, nil, false
	}
	if acc.Channel != "wechat" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "unsupported channel "+acc.Channel)
		return nil, nil, false
	}
	raw, err := s.box.Open(acc.Credentials)
	if err != nil {
		writeServerErr(w, err)
		return nil, nil, false
	}
	var creds ilink.Credentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		writeServerErr(w, err)
		return nil, nil, false
	}
	if s.cfg.ILinkBaseURL != "" {
		creds.BaseURL = s.cfg.ILinkBaseURL
	}
	cl := ilink.New(creds)
	if s.cfg.CDNBaseURL != "" {
		cl.CDNBaseURL = s.cfg.CDNBaseURL
	}
	return cl, acc, true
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
