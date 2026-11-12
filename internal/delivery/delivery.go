// Package delivery sends queued events to each app's webhook. Any number of
// pods may run it: claims are row-level, so each event goes out from one
// pod at a time. Delivery is at-least-once (apps dedupe on the event id),
// in order per chat, with retries on a fixed schedule before an event is
// marked failed.
package delivery

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/thinkany-ai/imc/internal/safehttp"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

// Schedule is the delay before each retry; after the last one the event
// is failed (~16h in total).
var Schedule = []time.Duration{
	5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute,
	5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour,
}

// Config tunes a deliverer.
type Config struct {
	Worker    string        // unique per pod
	Interval  time.Duration // poll interval when idle, default 500ms
	Batch     int           // events claimed per round, default 64
	Timeout   time.Duration // per webhook call, default 10s
	UserAgent string
	// AllowPrivate lets webhooks reach loopback / private addresses
	// (local development). Off: only public addresses (see safehttp).
	AllowPrivate bool
}

// Deliverer runs the outbox.
type Deliverer struct {
	st   *store.Store
	box  *secret.Box
	cfg  Config
	http *http.Client
}

// New returns a deliverer.
func New(st *store.Store, box *secret.Box, cfg Config) *Deliverer {
	if cfg.Interval == 0 {
		cfg.Interval = 500 * time.Millisecond
	}
	if cfg.Batch == 0 {
		cfg.Batch = 64
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "imc"
	}
	return &Deliverer{st: st, box: box, cfg: cfg, http: safehttp.Client(cfg.Timeout, cfg.AllowPrivate)}
}

// Run delivers until ctx ends; also prunes old events, media and logins.
func (d *Deliverer) Run(ctx context.Context) {
	prune := time.NewTicker(10 * time.Minute)
	defer prune.Stop()
	for {
		n := d.Round(ctx)
		if n == 0 {
			select {
			case <-ctx.Done():
				return
			case <-prune.C:
				d.prune(ctx)
			case <-time.After(d.cfg.Interval):
			}
		} else if ctx.Err() != nil {
			return
		}
	}
}

func (d *Deliverer) prune(ctx context.Context) {
	_ = d.st.PruneEvents(ctx, store.Now()-7*24*3600_000)
	_ = d.st.PruneMedia(ctx)
	_ = d.st.PruneLogins(ctx)
	_ = d.st.PruneLinks(ctx)
}

// Round claims and delivers one batch; returns how many it tried. Each
// claimed event is the next one of its chat, so a batch runs in parallel.
func (d *Deliverer) Round(ctx context.Context) int {
	// The claim outlives every attempt in the round (timeout + slack), so
	// another pod never picks up an event still in flight here.
	until := store.Now() + (d.cfg.Timeout + 30*time.Second).Milliseconds()
	events, err := d.st.ClaimEvents(ctx, d.cfg.Worker, until, d.cfg.Batch)
	if err != nil {
		slog.Warn("claim events failed", "error", err)
		return 0
	}
	apps := map[string]*store.App{}
	for _, e := range events {
		if _, ok := apps[e.AppID]; !ok {
			a, err := d.st.GetApp(ctx, e.AppID)
			if err != nil {
				a = nil
			}
			apps[e.AppID] = a
		}
	}
	var wg sync.WaitGroup
	for _, e := range events {
		wg.Add(1)
		go func(e store.Event) {
			defer wg.Done()
			d.deliver(ctx, apps[e.AppID], e)
		}(e)
	}
	wg.Wait()
	return len(events)
}

func (d *Deliverer) deliver(ctx context.Context, app *store.App, e store.Event) {
	err := d.post(ctx, app, e)
	if err == nil {
		if err := d.st.MarkDelivered(ctx, e.Seq); err != nil {
			slog.Warn("mark delivered failed", "event", e.ID, "error", err)
		}
		return
	}
	var next int64 // 0 = give up
	if e.Attempts < len(Schedule) {
		next = store.Now() + Schedule[e.Attempts].Milliseconds()
	}
	if next == 0 {
		slog.Warn("webhook delivery failed for good", "app", e.AppID, "event", e.ID, "attempts", e.Attempts+1, "error", err)
	} else {
		slog.Info("webhook delivery failed, will retry", "app", e.AppID, "event", e.ID, "attempt", e.Attempts+1, "error", err)
	}
	if err := d.st.MarkRetry(ctx, e.Seq, next, err.Error()); err != nil {
		slog.Warn("mark retry failed", "event", e.ID, "error", err)
	}
}

func (d *Deliverer) post(ctx context.Context, app *store.App, e store.Event) error {
	if app == nil {
		return fmt.Errorf("app %s not found", e.AppID)
	}
	if app.Disabled {
		return fmt.Errorf("app disabled")
	}
	if app.WebhookURL == "" {
		return fmt.Errorf("app has no webhook URL")
	}
	whsec, err := d.box.Open(app.WebhookSecret)
	if err != nil {
		return err
	}
	body := []byte(e.Payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, app.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", d.cfg.UserAgent)
	req.Header.Set("X-Imc-Event-Id", e.ID)
	req.Header.Set("X-Imc-Event-Type", e.Type)
	req.Header.Set("X-Imc-Signature", secret.Sign(whsec, time.Now().Unix(), body))
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(snippet))
	}
	return nil
}
