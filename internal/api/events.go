package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

const (
	defaultEventClaimTTL     = 2 * time.Minute
	defaultEventPollInterval = 250 * time.Millisecond
	sseKeepaliveInterval     = 15 * time.Second
	eventStreamBatch         = 32
)

// GET /v1/events/stream — Server-Sent Events stream of pending events for the
// authenticated app. Preserves per-chat (seq_key) ordering: an event is claimed
// until the client calls POST /v1/events/{id}/ack (or the claim TTL expires, or
// this stream closes).
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, a *store.App) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming_unsupported", "response writer does not support streaming")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if _, err := fmt.Fprint(w, ": ready\n\n"); err != nil {
		return
	}
	flusher.Flush()

	worker := secret.ID("sse_")
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.st.ReleaseClaimedEvents(ctx, worker)
	}()

	claimTTL := s.cfg.EventClaimTTL
	if claimTTL <= 0 {
		claimTTL = defaultEventClaimTTL
	}
	pollInterval := s.cfg.EventPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultEventPollInterval
	}

	poll := time.NewTicker(pollInterval)
	defer poll.Stop()
	ping := time.NewTicker(sseKeepaliveInterval)
	defer ping.Stop()

	flushPending := func() bool {
		until := store.Now() + claimTTL.Milliseconds()
		events, err := s.st.ClaimAppEvents(r.Context(), a.ID, worker, until, eventStreamBatch)
		if err != nil {
			if r.Context().Err() == nil {
				slog.Warn("claim app events failed", "app", a.ID, "error", err)
			}
			return r.Context().Err() == nil
		}
		for _, e := range events {
			if _, err := fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", e.ID, e.Type, e.Payload); err != nil {
				return false
			}
			flusher.Flush()
		}
		return true
	}

	if !flushPending() {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-poll.C:
			if !flushPending() {
				return
			}
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// POST /v1/events/{id}/ack → {"ok": true}
func (s *Server) ackEvent(w http.ResponseWriter, r *http.Request, a *store.App) {
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "event id is required")
		return
	}
	ok, err := s.st.AckAppEvent(r.Context(), a.ID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "event not found")
			return
		}
		writeServerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok})
}

// POST /v1/events/{id}/nack {"delayMs"?: 5000, "error"?: "..."} → {"ok": true}
func (s *Server) nackEvent(w http.ResponseWriter, r *http.Request, a *store.App) {
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "event id is required")
		return
	}
	var req struct {
		DelayMs int64  `json:"delayMs"`
		Error   string `json:"error"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decode(w, r, 4<<10, &req) {
			return
		}
	}
	ok, err := s.st.NackAppEvent(r.Context(), a.ID, id, req.DelayMs, req.Error)
	if err != nil {
		writeServerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok})
}
