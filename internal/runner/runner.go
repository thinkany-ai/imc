// Package runner keeps every active account's upstream connection running
// on exactly one pod. Each pod heartbeats, takes a fair share of the
// accounts through database leases (ceil(active / live pods)), renews them,
// hands extras back when new pods join, and stops a poller the moment its
// lease, account or credentials change.
package runner

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/pkg/ilink"
	"github.com/thinkany-ai/imc/pkg/telegram"
)

// Config tunes a runner.
type Config struct {
	Pod          string
	LeaseTTL     time.Duration // default 30s
	Tick         time.Duration // default 10s (renew at a third of the TTL)
	MaxPerPod    int           // hard cap per pod, default 1000
	MediaTTL     time.Duration // inbound attachments kept for download, default 24h
	CDNBaseURL   string        // override iLink's CDN (tests)
	ILinkBaseURL string        // override the bot's base URL (tests)
	// ExpiredAfter consecutive SessionExpired replies to an empty cursor
	// mean the bot token is dead (default 20, ~15–20 min with backoff).
	ExpiredAfter int
	Backoff      time.Duration // first retry delay, doubling to 60s (default 3s)
	// TelegramBaseURL overrides the Bot API (tests, local Bot API servers).
	TelegramBaseURL string
	// TelegramPollTimeout is one getUpdates wait (default 25s; tests).
	TelegramPollTimeout time.Duration
}

// Runner supervises this pod's pollers.
type Runner struct {
	st  *store.Store
	box *secret.Box
	cfg Config

	mu      sync.Mutex
	running map[string]*poller // account id → poller
}

type poller struct {
	creds   string // credentials as stored, to notice a rescan
	started time.Time
	cancel  context.CancelFunc
	done    chan struct{}
}

// New returns a runner.
func New(st *store.Store, box *secret.Box, cfg Config) *Runner {
	if cfg.LeaseTTL == 0 {
		cfg.LeaseTTL = 30 * time.Second
	}
	if cfg.Tick == 0 {
		cfg.Tick = cfg.LeaseTTL / 3
	}
	if cfg.MaxPerPod == 0 {
		cfg.MaxPerPod = 1000
	}
	if cfg.MediaTTL == 0 {
		cfg.MediaTTL = 24 * time.Hour
	}
	if cfg.ExpiredAfter == 0 {
		cfg.ExpiredAfter = 20
	}
	if cfg.Backoff == 0 {
		cfg.Backoff = 3 * time.Second
	}
	return &Runner{st: st, box: box, cfg: cfg, running: map[string]*poller{}}
}

// Run supervises until ctx ends, then stops every poller and hands its
// leases back so another pod picks them up at once.
func (r *Runner) Run(ctx context.Context) {
	slog.Info("runner started", "pod", r.cfg.Pod)
	r.tick(ctx)
	t := time.NewTicker(r.cfg.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			r.shutdown()
			return
		case <-t.C:
			r.tick(ctx)
		}
	}
}

// Running lists the accounts this pod polls (for /healthz and tests).
func (r *Runner) Running() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.running))
	for id := range r.running {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (r *Runner) ttlMs() int64 { return r.cfg.LeaseTTL.Milliseconds() }

func (r *Runner) tick(ctx context.Context) {
	if err := r.st.Heartbeat(ctx, r.cfg.Pod); err != nil {
		slog.Warn("heartbeat failed", "error", err)
		return
	}
	// 1. Renew what we hold; stop pollers whose account went away, changed
	//    credentials, or whose lease another pod took.
	for _, id := range r.Running() {
		acc, err := r.st.GetAccount(ctx, id)
		if err != nil || acc.Status != store.AccountActive {
			r.stop(id, true)
			continue
		}
		ok, err := r.st.AcquireLease(ctx, id, r.cfg.Pod, r.ttlMs())
		if err != nil {
			slog.Warn("lease renew failed", "account", id, "error", err)
			continue // keep polling; the lease is good until it expires
		}
		if !ok {
			slog.Warn("lease lost", "account", id)
			r.stop(id, false)
			continue
		}
		r.mu.Lock()
		p := r.running[id]
		r.mu.Unlock()
		if p != nil && p.creds != acc.Credentials {
			slog.Info("credentials changed, restarting poller", "account", id)
			r.stop(id, false)
			r.start(ctx, acc)
		}
	}

	// 2. Fair share: ceil(active accounts / live pods), capped.
	active, err := r.st.ActiveAccountIDs(ctx)
	if err != nil {
		slog.Warn("list accounts failed", "error", err)
		return
	}
	pods, err := r.st.LivePods(ctx, 3*r.cfg.Tick.Milliseconds())
	if err != nil || pods < 1 {
		pods = 1
	}
	target := int(math.Ceil(float64(len(active)) / float64(pods)))
	if target > r.cfg.MaxPerPod {
		target = r.cfg.MaxPerPod
	}
	held := r.Running()

	// 3. Over share (a pod joined): hand back the newest extras. One spare
	//    is kept so shares don't flap on rounding.
	if extra := len(held) - (target + 1); extra > 0 {
		started := map[string]time.Time{}
		r.mu.Lock()
		for id, p := range r.running {
			started[id] = p.started
		}
		r.mu.Unlock()
		sort.Slice(held, func(i, j int) bool { return started[held[i]].After(started[held[j]]) })
		for _, id := range held[:extra] {
			slog.Info("handing account to another pod", "account", id)
			r.stop(id, true)
		}
		return
	}

	// 4. Under share: take free accounts.
	if want := target - len(held); want > 0 {
		free, err := r.st.FreeAccounts(ctx, want)
		if err != nil {
			slog.Warn("list free accounts failed", "error", err)
			return
		}
		for _, id := range free {
			ok, err := r.st.AcquireLease(ctx, id, r.cfg.Pod, r.ttlMs())
			if err != nil || !ok {
				continue
			}
			acc, err := r.st.GetAccount(ctx, id)
			if err != nil || acc.Status != store.AccountActive {
				_ = r.st.ReleaseLease(ctx, id, r.cfg.Pod)
				continue
			}
			r.start(ctx, acc)
		}
	}
}

func (r *Runner) start(parent context.Context, acc *store.Account) {
	raw, err := r.box.Open(acc.Credentials)
	if err != nil {
		slog.Error("cannot read account credentials", "account", acc.ID, "error", err)
		_ = r.st.ReleaseLease(parent, acc.ID, r.cfg.Pod)
		return
	}
	ctx, cancel := context.WithCancel(parent)
	p := &poller{creds: acc.Credentials, started: time.Now(), cancel: cancel, done: make(chan struct{})}
	r.mu.Lock()
	if _, dup := r.running[acc.ID]; dup {
		r.mu.Unlock()
		cancel()
		return
	}
	r.running[acc.ID] = p
	r.mu.Unlock()

	go func() {
		defer close(p.done)
		defer func() {
			r.mu.Lock()
			if r.running[acc.ID] == p {
				delete(r.running, acc.ID)
			}
			r.mu.Unlock()
		}()
		switch acc.Channel {
		case "wechat":
			var creds ilink.Credentials
			if err := json.Unmarshal([]byte(raw), &creds); err != nil {
				slog.Error("bad wechat credentials", "account", acc.ID, "error", err)
				return
			}
			if r.cfg.ILinkBaseURL != "" {
				creds.BaseURL = r.cfg.ILinkBaseURL
			}
			r.pollWeChat(ctx, acc, creds)
		case "telegram":
			var creds telegram.Credentials
			if err := json.Unmarshal([]byte(raw), &creds); err != nil || creds.BotToken == "" {
				slog.Error("bad telegram credentials", "account", acc.ID, "error", err)
				return
			}
			r.pollTelegram(ctx, acc, creds)
		default:
			slog.Error("unsupported channel", "account", acc.ID, "channel", acc.Channel)
		}
	}()
	slog.Info("polling account", "account", acc.ID, "channel", acc.Channel, "pod", r.cfg.Pod)
}

// stop cancels a poller and waits for it; release hands the lease back.
func (r *Runner) stop(id string, release bool) {
	r.mu.Lock()
	p := r.running[id]
	delete(r.running, id)
	r.mu.Unlock()
	if p != nil {
		p.cancel()
		<-p.done
	}
	if release {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = r.st.ReleaseLease(ctx, id, r.cfg.Pod)
	}
}

func (r *Runner) shutdown() {
	for _, id := range r.Running() {
		r.stop(id, true)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = r.st.RemovePod(ctx, r.cfg.Pod)
	slog.Info("runner stopped", "pod", r.cfg.Pod)
}
