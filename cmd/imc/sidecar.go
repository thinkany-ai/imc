package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/thinkany-ai/imc/internal/api"
	"github.com/thinkany-ai/imc/internal/config"
	"github.com/thinkany-ai/imc/internal/runner"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

const sidecarAppID = "app_local"

// sidecarCmd runs imc as a single-node local sidecar managed by a host process
// such as CodeAny:
//   - opens a local SQLite database and auto-manages a 0600 encryption key file
//   - binds an ephemeral loopback port (127.0.0.1:0 by default)
//   - authorizes /v1/* with a per-process ephemeral bearer token
//   - runs channel pollers (WeChat, Telegram, …) without /admin or webhooks
//   - prints one JSON handshake line to stdout and logs exclusively to stderr
//   - exits cleanly on SIGINT/SIGTERM or when stdin reaches EOF (parent died)
func sidecarCmd(args []string) error {
	fs := flag.NewFlagSet("sidecar", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dbPath := fs.String("db", "", "SQLite database path (default IMC_DATABASE_URL or imc.db)")
	secretFile := fs.String("secret-file", "", "file storing the encryption key (auto-created 0600 if missing)")
	addr := fs.String("addr", "127.0.0.1:0", "loopback listen address")
	noStdinWatch := fs.Bool("no-stdin-watch", false, "do not exit when stdin reaches EOF")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))

	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	if strings.TrimSpace(*dbPath) != "" {
		cfg.DatabaseURL = strings.TrimSpace(*dbPath)
	}
	if !strings.HasPrefix(cfg.DatabaseURL, "postgres://") && !strings.HasPrefix(cfg.DatabaseURL, "postgresql://") && !strings.HasPrefix(cfg.DatabaseURL, "file:") {
		if dir := filepath.Dir(cfg.DatabaseURL); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return fmt.Errorf("create db directory: %w", err)
			}
		}
	}

	key := cfg.SecretKey
	if strings.TrimSpace(*secretFile) != "" {
		key, err = loadOrCreateSecretFile(strings.TrimSpace(*secretFile))
		if err != nil {
			return err
		}
	}
	box, err := secret.NewBox(key)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	if err := ensureSidecarApp(ctx, st); err != nil {
		return err
	}
	// Single-node sidecar: release any leases left over from an abrupt crash so
	// pollers start immediately.
	if err := st.ReleaseAllLeases(ctx); err != nil {
		slog.Warn("release stale leases failed", "error", err)
	}

	token := "imc_local_" + secret.RandomHex(24)

	rn := runner.New(st, box, runner.Config{
		Pod:             "sidecar",
		LeaseTTL:        15 * time.Second,
		Tick:            3 * time.Second,
		MaxPerPod:       cfg.MaxPerPod,
		MediaTTL:        cfg.MediaTTL,
		ILinkBaseURL:    cfg.ILinkBaseURL,
		CDNBaseURL:      cfg.CDNBaseURL,
		TelegramBaseURL: cfg.TelegramBaseURL,
	})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rn.Run(ctx)
	}()

	// Periodic pruning (in serve mode this runs in delivery.Deliverer).
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_ = st.PruneEvents(ctx, store.Now()-7*24*3600_000)
				_ = st.PruneMedia(ctx)
				_ = st.PruneLogins(ctx)
				_ = st.PruneLinks(ctx)
			}
		}
	}()

	apiH := api.New(st, box, api.Config{
		ILinkBaseURL:    cfg.ILinkBaseURL,
		CDNBaseURL:      cfg.CDNBaseURL,
		TelegramBaseURL: cfg.TelegramBaseURL,
		MediaTTLMs:      cfg.MediaTTL.Milliseconds(),
		Version:         version,
		Running:         rn.Running,
		StaticToken:     token,
		StaticAppID:     sidecarAppID,
	}).Handler()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		stop()
		wg.Wait()
		return fmt.Errorf("listen %s: %w", *addr, err)
	}
	tcpAddr, _ := ln.Addr().(*net.TCPAddr)
	port := 0
	if tcpAddr != nil {
		port = tcpAddr.Port
	}

	srv := &http.Server{Handler: apiH, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	if !*noStdinWatch {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			slog.Info("sidecar stdin closed, shutting down")
			stop()
		}()
	}

	handshake, _ := json.Marshal(map[string]any{
		"port":    port,
		"addr":    ln.Addr().String(),
		"token":   token,
		"version": version,
	})
	if _, err := fmt.Fprintln(os.Stdout, string(handshake)); err != nil {
		stop()
	}

	slog.Info("imc sidecar ready", "addr", ln.Addr().String(), "version", version)

	select {
	case <-ctx.Done():
	case err := <-errc:
		stop()
		wg.Wait()
		return err
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	wg.Wait()
	return nil
}

func ensureSidecarApp(ctx context.Context, st *store.Store) error {
	_, err := st.GetApp(ctx, sidecarAppID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return st.CreateApp(ctx, &store.App{
		ID:      sidecarAppID,
		OwnerID: "local",
		Name:    "local",
	})
}

func loadOrCreateSecretFile(path string) (string, error) {
	if raw, err := os.ReadFile(path); err == nil {
		key := strings.TrimSpace(string(raw))
		if key != "" {
			return key, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read secret file: %w", err)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", fmt.Errorf("create secret directory: %w", err)
		}
	}
	key := secret.RandomHex(32)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(key+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write secret file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("rename secret file: %w", err)
	}
	return key, nil
}
