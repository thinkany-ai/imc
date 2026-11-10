package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/thinkany-ai/imc/internal/event"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/pkg/telegram"
)

// botTokenRe is BotFather's token shape. The token goes into request
// paths, so nothing else gets through.
var botTokenRe = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{30,64}$`)

// POST /v1/accounts/telegram {"owner", "botToken"}
// → {"account", "bot": {"id", "username", "name"}}
//
// Connects a bot made with @BotFather. The token is checked with getMe and
// any webhook on the bot is removed (imc long-polls it). Connecting the same
// bot again updates its token and owner, like rescanning a WeChat bot.
func (s *Server) connectTelegram(w http.ResponseWriter, r *http.Request, a *store.App) {
	var req struct {
		Owner    string `json:"owner"`
		BotToken string `json:"botToken"`
	}
	if !decode(w, r, 4<<10, &req) {
		return
	}
	req.Owner = strings.TrimSpace(req.Owner)
	req.BotToken = strings.TrimSpace(req.BotToken)
	if !validOwner(req.Owner) {
		writeErr(w, http.StatusBadRequest, "invalid_request", "owner is required (≤ 200 chars)")
		return
	}
	if !botTokenRe.MatchString(req.BotToken) {
		writeErr(w, http.StatusBadRequest, "invalid_request", "botToken must be a token from @BotFather (123456:ABC…)")
		return
	}
	cl := telegram.New(req.BotToken, s.cfg.TelegramBaseURL)
	me, err := cl.GetMe(r.Context())
	if err != nil {
		if telegram.IsUnauthorized(err) {
			writeErr(w, http.StatusBadRequest, "invalid_request", "Telegram rejected the bot token")
			return
		}
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	if err := cl.DeleteWebhook(r.Context()); err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	raw, _ := json.Marshal(telegram.Credentials{BotToken: req.BotToken, Username: me.Username})
	acc := &store.Account{
		ID: secret.ID("acc_"), AppID: a.ID, Owner: req.Owner, Channel: "telegram",
		ExternalID: strconv.FormatInt(me.ID, 10), Credentials: s.box.Seal(string(raw)),
	}
	prev, err := s.st.UpsertAccount(r.Context(), acc)
	if err != nil {
		writeServerErr(w, err)
		return
	}
	if prev != nil && (prev.AppID != acc.AppID || prev.Owner != acc.Owner) {
		if _, err := event.Queue(r.Context(), s.st, prev.AppID, prev.ID, "", event.Payload{
			Type: event.AccountDisconnected, Account: event.AccountOf(prev), Reason: event.ReasonRebound,
		}); err != nil {
			slog.Warn("queue account.disconnected failed", "account", prev.ID, "error", err)
		}
	}
	if prev == nil || prev.AppID != acc.AppID || prev.Owner != acc.Owner || prev.Status != store.AccountActive {
		if _, err := event.Queue(r.Context(), s.st, acc.AppID, acc.ID, "", event.Payload{
			Type: event.AccountConnected, Account: event.AccountOf(acc),
		}); err != nil {
			slog.Warn("queue account.connected failed", "account", acc.ID, "error", err)
		}
	}
	slog.Info("telegram bot connected", "app", a.ID, "account", acc.ID, "bot", me.Username, "rebound", prev != nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"account": acc,
		"bot":     map[string]any{"id": strconv.FormatInt(me.ID, 10), "username": me.Username, "name": me.Name()},
	})
}
