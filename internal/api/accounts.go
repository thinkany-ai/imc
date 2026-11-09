package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/thinkany-ai/imc/internal/event"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/pkg/ilink"
)

const (
	loginTTL = 5 * time.Minute
	// One status call waits at most this long on iLink (which holds the
	// request while nothing changes) so app pollers aren't stuck for 40s.
	loginPollWait = 15 * time.Second
)

func validOwner(o string) bool { return o != "" && utf8.RuneCountInString(o) <= 200 }

// POST /v1/accounts/wechat/login {"owner": "user:42"}
// → {"sessionId", "qrCode", "qrCodeImg", "expiresAt"}
func (s *Server) startWeChatLogin(w http.ResponseWriter, r *http.Request, a *store.App) {
	var req struct {
		Owner string `json:"owner"`
	}
	if !decode(w, r, 4<<10, &req) {
		return
	}
	req.Owner = strings.TrimSpace(req.Owner)
	if !validOwner(req.Owner) {
		writeErr(w, http.StatusBadRequest, "invalid_request", "owner is required (≤ 200 chars): your id for the person scanning, e.g. \"user:42\"")
		return
	}
	qr, err := ilink.FetchQRCode(r.Context(), s.cfg.ILinkBaseURL)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	l := &store.LoginSession{
		ID: secret.ID("login_"), AppID: a.ID, Owner: req.Owner, Channel: "wechat",
		QRCode: qr.QRCode, QRCodeImg: qr.QRCodeImg, Status: ilink.QRWait,
		ExpiresAt: store.Now() + loginTTL.Milliseconds(),
	}
	if err := s.st.PutLogin(r.Context(), l); err != nil {
		writeServerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessionId": l.ID, "qrCode": qr.QRCode, "qrCodeImg": qr.QRCodeImg,
		"expiresAt": time.UnixMilli(l.ExpiresAt).UTC().Format(time.RFC3339),
	})
}

// GET /v1/accounts/wechat/login/{session}
// → {"status": "wait"|"scaned"|"confirmed"|"expired", "account"?}
// Poll every ~2–3s. On "confirmed" the bot is stored and polled, and an
// account.connected event is queued.
func (s *Server) wechatLoginStatus(w http.ResponseWriter, r *http.Request, a *store.App) {
	l, err := s.st.GetLogin(r.Context(), a.ID, r.PathValue("session"))
	if err != nil {
		writeServerErr(w, err)
		return
	}
	if l.Status == ilink.QRConfirmed || l.Status == ilink.QRExpired {
		s.writeLogin(w, r, l)
		return
	}
	if store.Now() > l.ExpiresAt {
		_, _ = s.st.FinishLogin(r.Context(), l.ID, ilink.QRExpired, "")
		writeJSON(w, http.StatusOK, map[string]any{"status": ilink.QRExpired})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), loginPollWait)
	defer cancel()
	st, err := ilink.PollQRStatus(ctx, s.cfg.ILinkBaseURL, l.QRCode)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			writeJSON(w, http.StatusOK, map[string]any{"status": l.Status}) // nothing new yet
			return
		}
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	switch st.Status {
	case ilink.QRConfirmed:
		creds := st.Credentials()
		if creds.BotToken == "" || creds.BotID == "" {
			writeErr(w, http.StatusBadGateway, "upstream_error", "ilink confirmed without credentials")
			return
		}
		acc, err := s.connectWeChat(r.Context(), a, l, creds)
		if err != nil {
			writeServerErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": ilink.QRConfirmed, "account": acc})
	case ilink.QRExpired:
		_, _ = s.st.FinishLogin(r.Context(), l.ID, ilink.QRExpired, "")
		writeJSON(w, http.StatusOK, map[string]any{"status": ilink.QRExpired})
	case ilink.QRScanned:
		_ = s.st.SetLoginStatus(r.Context(), l.ID, ilink.QRScanned)
		writeJSON(w, http.StatusOK, map[string]any{"status": ilink.QRScanned})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"status": ilink.QRWait})
	}
}

// connectWeChat stores a confirmed bot and queues the events. Two polls of
// one confirmed QR (on two pods) store the same row; only the one that
// finishes the session queues events.
func (s *Server) connectWeChat(ctx context.Context, a *store.App, l *store.LoginSession, creds ilink.Credentials) (*store.Account, error) {
	raw, _ := json.Marshal(creds)
	acc := &store.Account{
		ID: secret.ID("acc_"), AppID: a.ID, Owner: l.Owner, Channel: "wechat",
		ExternalID: creds.BotID, Credentials: s.box.Seal(string(raw)),
	}
	prev, err := s.st.UpsertAccount(ctx, acc)
	if err != nil {
		return nil, err
	}
	won, err := s.st.FinishLogin(ctx, l.ID, ilink.QRConfirmed, acc.ID)
	if err != nil || !won {
		return acc, err
	}
	if prev != nil && (prev.AppID != acc.AppID || prev.Owner != acc.Owner) {
		if _, err := event.Queue(ctx, s.st, prev.AppID, prev.ID, "", event.Payload{
			Type: event.AccountDisconnected, Account: event.AccountOf(prev), Reason: event.ReasonRebound,
		}); err != nil {
			slog.Warn("queue account.disconnected failed", "account", prev.ID, "error", err)
		}
	}
	if _, err := event.Queue(ctx, s.st, acc.AppID, acc.ID, "", event.Payload{
		Type: event.AccountConnected, Account: event.AccountOf(acc),
	}); err != nil {
		slog.Warn("queue account.connected failed", "account", acc.ID, "error", err)
	}
	slog.Info("wechat bot connected", "app", a.ID, "account", acc.ID, "owner", acc.Owner, "rebound", prev != nil)
	return acc, nil
}

func (s *Server) writeLogin(w http.ResponseWriter, r *http.Request, l *store.LoginSession) {
	out := map[string]any{"status": l.Status}
	if l.AccountID != "" {
		if acc, err := s.st.GetAppAccount(r.Context(), l.AppID, l.AccountID); err == nil {
			out["account"] = acc
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /v1/accounts?owner=user:42
func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request, a *store.App) {
	list, err := s.st.ListAccounts(r.Context(), a.ID, strings.TrimSpace(r.URL.Query().Get("owner")))
	if err != nil {
		writeServerErr(w, err)
		return
	}
	if list == nil {
		list = []store.Account{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": list})
}

// GET /v1/accounts/{id}
func (s *Server) getAccount(w http.ResponseWriter, r *http.Request, a *store.App) {
	acc, err := s.st.GetAppAccount(r.Context(), a.ID, r.PathValue("id"))
	if err != nil {
		writeServerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": acc})
}

// DELETE /v1/accounts/{id} — disconnects the bot (its pod stops polling
// within one lease tick). Rescanning connects it again.
func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request, a *store.App) {
	if err := s.st.DeleteAccount(r.Context(), a.ID, r.PathValue("id")); err != nil {
		writeServerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
