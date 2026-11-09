// Package apps holds app operations shared by the console and the CLI:
// creating apps, issuing API keys, and the webhook secret and test ping.
package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

// ErrTooManyKeys: the app already has store.MaxActiveKeys active keys.
var ErrTooManyKeys = fmt.Errorf("an app can have at most %d active API keys; revoke one first", store.MaxActiveKeys)

// ValidName checks an app or key name.
func ValidName(name string, required bool) (string, error) {
	name = strings.TrimSpace(name)
	if required && name == "" {
		return "", errors.New("name is required")
	}
	if utf8.RuneCountInString(name) > 100 {
		return "", errors.New("name is too long (max 100 characters)")
	}
	return name, nil
}

// ValidWebhookURL accepts http(s) URLs ("" = none yet).
func ValidWebhookURL(u string) (string, error) {
	u = strings.TrimSpace(u)
	if u == "" {
		return "", nil
	}
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" || p.User != nil || len(u) > 2000 {
		return "", errors.New("webhook URL must be an http(s) URL")
	}
	return u, nil
}

// Create makes an app owned by ownerID with its first API key, returned
// once in plain text.
func Create(ctx context.Context, st *store.Store, box *secret.Box, ownerID, name, webhookURL string) (*store.App, string, error) {
	name, err := ValidName(name, true)
	if err != nil {
		return nil, "", err
	}
	if webhookURL, err = ValidWebhookURL(webhookURL); err != nil {
		return nil, "", err
	}
	a := &store.App{
		ID: secret.ID("app_"), OwnerID: ownerID, Name: name, WebhookURL: webhookURL,
		WebhookSecret: box.Seal(secret.NewWebhookSecret()),
	}
	if err := st.CreateApp(ctx, a); err != nil {
		return nil, "", err
	}
	key, _, err := IssueKey(ctx, st, a.ID, "default")
	if err != nil {
		return nil, "", err
	}
	return a, key, nil
}

// IssueKey creates an API key for appID (at most store.MaxActiveKeys
// active) and returns it once.
func IssueKey(ctx context.Context, st *store.Store, appID, name string) (string, *store.APIKey, error) {
	name, err := ValidName(name, false)
	if err != nil {
		return "", nil, err
	}
	n, err := st.CountActiveKeys(ctx, appID)
	if err != nil {
		return "", nil, err
	}
	if n >= store.MaxActiveKeys {
		return "", nil, ErrTooManyKeys
	}
	key := secret.NewAPIKey()
	k := &store.APIKey{ID: secret.ID("key_"), AppID: appID, Name: name, Prefix: key[:12]}
	if err := st.CreateAPIKey(ctx, k, secret.HashKey(key)); err != nil {
		return "", nil, err
	}
	return key, k, nil
}

// WebhookSecret returns the app's signing secret in plain text.
func WebhookSecret(box *secret.Box, a *store.App) (string, error) { return box.Open(a.WebhookSecret) }

// RotateWebhookSecret sets a new signing secret and returns it.
func RotateWebhookSecret(ctx context.Context, st *store.Store, box *secret.Box, a *store.App) (string, error) {
	whsec := secret.NewWebhookSecret()
	a.WebhookSecret = box.Seal(whsec)
	return whsec, st.UpdateApp(ctx, a)
}

// PingResult is the outcome of a test delivery.
type PingResult struct {
	OK       bool   `json:"ok"`
	Status   int    `json:"status"`
	Error    string `json:"error,omitempty"`
	Duration int64  `json:"durationMs"`
}

// Ping sends a signed {"type":"ping"} event to the app's webhook right away
// (not through the outbox) and reports what came back.
func Ping(ctx context.Context, client *http.Client, box *secret.Box, a *store.App, userAgent string) PingResult {
	if a.WebhookURL == "" {
		return PingResult{Error: "no webhook URL configured"}
	}
	whsec, err := box.Open(a.WebhookSecret)
	if err != nil {
		return PingResult{Error: err.Error()}
	}
	id := secret.ID("evt_")
	body, _ := json.Marshal(map[string]any{
		"id": id, "type": "ping", "createdAt": time.Now().UTC().Format(time.RFC3339Nano),
		"app": map[string]string{"id": a.ID, "name": a.Name},
	})
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return PingResult{Error: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-Imc-Event-Id", id)
	req.Header.Set("X-Imc-Event-Type", "ping")
	req.Header.Set("X-Imc-Signature", secret.Sign(whsec, time.Now().Unix(), body))
	start := time.Now()
	resp, err := client.Do(req)
	dur := time.Since(start).Milliseconds()
	if err != nil {
		return PingResult{Error: err.Error(), Duration: dur}
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	r := PingResult{OK: resp.StatusCode >= 200 && resp.StatusCode < 300, Status: resp.StatusCode, Duration: dur}
	if !r.OK {
		r.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		// A plain-text / JSON body helps; an HTML error page doesn't.
		if body := strings.TrimSpace(string(snippet)); body != "" && !strings.HasPrefix(body, "<") {
			if len(body) > 120 {
				body = body[:120] + "…"
			}
			r.Error += ": " + body
		}
	}
	return r
}
