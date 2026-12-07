// Package api is imc's app API: products call /v1/* with an app API key
// (Authorization: Bearer imc_…). Every pod serves it: state lives in the
// database. The console (/admin) is package console.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

// Config tunes the API.
type Config struct {
	ILinkBaseURL string // QR login endpoint override (tests)
	CDNBaseURL   string // iLink CDN override (tests)
	// TelegramBaseURL overrides the Bot API (tests, local Bot API servers).
	TelegramBaseURL string
	MediaTTLMs      int64 // uploaded media lifetime, default 24h
	Version         string
	// Running reports the accounts this pod polls (for /healthz).
	Running func() []string
	// StaticToken and StaticAppID authorize a single local app with an
	// ephemeral in-memory bearer token (used by `imc sidecar`).
	StaticToken string
	StaticAppID string
	// EventClaimTTL and EventPollInterval tune GET /v1/events/stream (optional).
	EventClaimTTL     time.Duration
	EventPollInterval time.Duration
}

// Server serves the API.
type Server struct {
	st  *store.Store
	box *secret.Box
	cfg Config
}

// New returns a server.
func New(st *store.Store, box *secret.Box, cfg Config) *Server {
	if cfg.MediaTTLMs == 0 {
		cfg.MediaTTLMs = 24 * 3600_000
	}
	return &Server{st: st, box: box, cfg: cfg}
}

// Handler returns the routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)

	app := func(h func(http.ResponseWriter, *http.Request, *store.App)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			a, ok := s.authApp(w, r)
			if ok {
				h(w, r, a)
			}
		}
	}
	mux.HandleFunc("GET /v1/app", app(s.getApp))
	mux.HandleFunc("POST /v1/accounts/wechat/login", app(s.startWeChatLogin))
	mux.HandleFunc("GET /v1/accounts/wechat/login/{session}", app(s.wechatLoginStatus))
	mux.HandleFunc("POST /v1/accounts/telegram", app(s.connectTelegram))
	mux.HandleFunc("GET /v1/accounts", app(s.listAccounts))
	mux.HandleFunc("GET /v1/accounts/{id}", app(s.getAccount))
	mux.HandleFunc("DELETE /v1/accounts/{id}", app(s.deleteAccount))
	mux.HandleFunc("POST /v1/accounts/{id}/links", app(s.createLink))
	mux.HandleFunc("POST /v1/messages", app(s.sendMessage))
	mux.HandleFunc("POST /v1/typing", app(s.sendTyping))
	mux.HandleFunc("POST /v1/media", app(s.uploadMedia))
	mux.HandleFunc("GET /v1/media/{id}", app(s.getMedia))
	mux.HandleFunc("GET /v1/events/stream", app(s.streamEvents))
	mux.HandleFunc("POST /v1/events/{id}/ack", app(s.ackEvent))
	mux.HandleFunc("POST /v1/events/{id}/nack", app(s.nackEvent))

	return mux
}

func (s *Server) authApp(w http.ResponseWriter, r *http.Request) (*store.App, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(tok, "imc_") {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "Authorization: Bearer <imc app key> required")
		return nil, false
	}
	if s.cfg.StaticToken != "" && s.cfg.StaticAppID != "" &&
		subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.StaticToken)) == 1 {
		a, err := s.st.GetApp(r.Context(), s.cfg.StaticAppID)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "invalid API key")
			return nil, false
		}
		if a.Disabled {
			writeErr(w, http.StatusForbidden, "forbidden", "app disabled")
			return nil, false
		}
		return a, true
	}
	a, keyID, lastUsed, err := s.st.AppByKeyHash(r.Context(), secret.HashKey(tok))
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "invalid API key")
		return nil, false
	}
	if store.Now()-lastUsed > 60_000 { // "last used" to the minute, not a write per call
		_ = s.st.TouchAPIKey(r.Context(), keyID)
	}
	if a.Disabled {
		writeErr(w, http.StatusForbidden, "forbidden", "app disabled")
		return nil, false
	}
	return a, true
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	running := []string{}
	if s.cfg.Running != nil {
		running = s.cfg.Running()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": s.cfg.Version, "polling": len(running)})
}

func (s *Server) getApp(w http.ResponseWriter, r *http.Request, a *store.App) {
	stats, err := s.st.EventStats(r.Context(), a.ID)
	if err != nil {
		writeServerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"app": a, "events": stats})
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr writes {"error": {"code", "message"}}.
func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func writeServerErr(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	slog.Error("api error", "error", err)
	writeErr(w, http.StatusInternalServerError, "internal", "internal error")
}

func decode(w http.ResponseWriter, r *http.Request, max int64, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, max)).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}
