package api

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/pkg/telegram"
)

const (
	defaultLinkTTL = 15 * 60       // seconds
	maxLinkTTL     = 7 * 24 * 3600 // seconds
	maxLinkData    = 2048          // bytes
)

// POST /v1/accounts/{id}/links {"data", "ttlSeconds"?}
// → {"link": {"token", "url", "expiresAt"}}
//
// A one-time start link on a shared bot (Telegram): the first chat that
// opens it claims it, and that chat's message.received carries
// "link": {"token", "data"} — so the app learns which of its users the chat
// belongs to without keeping link tokens itself.
func (s *Server) createLink(w http.ResponseWriter, r *http.Request, a *store.App) {
	var req struct {
		Data       string `json:"data"`
		TTLSeconds int64  `json:"ttlSeconds"`
	}
	if !decode(w, r, 8<<10, &req) {
		return
	}
	if len(req.Data) > maxLinkData {
		writeErr(w, http.StatusBadRequest, "invalid_request", "data is limited to 2048 bytes")
		return
	}
	if req.TTLSeconds == 0 {
		req.TTLSeconds = defaultLinkTTL
	}
	if req.TTLSeconds < 60 || req.TTLSeconds > maxLinkTTL {
		writeErr(w, http.StatusBadRequest, "invalid_request", "ttlSeconds must be between 60 and 604800")
		return
	}
	acc, err := s.st.GetAppAccount(r.Context(), a.ID, r.PathValue("id"))
	if err != nil {
		writeServerErr(w, err)
		return
	}
	if acc.Channel != "telegram" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "links are for shared bots (telegram)")
		return
	}
	if acc.Status != store.AccountActive {
		writeErr(w, http.StatusConflict, "account_inactive", "account is "+acc.Status+"; the owner must connect it again")
		return
	}
	raw, err := s.box.Open(acc.Credentials)
	if err != nil {
		writeServerErr(w, err)
		return
	}
	var creds telegram.Credentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil || creds.Username == "" {
		writeErr(w, http.StatusConflict, "account_inactive", "connect the bot again to create links")
		return
	}
	l := &store.Link{
		// Telegram start payloads: ≤ 64 chars of [A-Za-z0-9_-].
		Token: secret.ID("lnk_"), AppID: a.ID, AccountID: acc.ID, Data: req.Data,
		ExpiresAt: store.Now() + req.TTLSeconds*1000,
	}
	if err := s.st.PutLink(r.Context(), l); err != nil {
		writeServerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"link": map[string]any{
		"token":     l.Token,
		"url":       "https://t.me/" + url.PathEscape(creds.Username) + "?start=" + l.Token,
		"expiresAt": l.ExpiresAt,
	}})
}
