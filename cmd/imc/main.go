// imc — IM connector: connects IM bots (WeChat iLink first) to agent
// products. Multi-tenant (apps with API keys and webhooks, owned by console
// users), multi-pod.
//
//	imc serve                                     API (/v1), console (/admin), pollers, delivery
//	imc admin create EMAIL [--password-stdin]     create an administrator (or reset one's password)
//	imc app create --owner EMAIL --name NAME [--webhook URL]
//	imc app list
//	imc version
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/thinkany-ai/imc/docs"
	"github.com/thinkany-ai/imc/internal/api"
	"github.com/thinkany-ai/imc/internal/apps"
	"github.com/thinkany-ai/imc/internal/config"
	"github.com/thinkany-ai/imc/internal/console"
	"github.com/thinkany-ai/imc/internal/delivery"
	"github.com/thinkany-ai/imc/internal/runner"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

// version is set at build time: -ldflags "-X main.version=0.1.0".
var version = "0.1.0-dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve()
	case "sidecar":
		err = sidecarCmd(os.Args[2:])
	case "admin":
		err = adminCmd(os.Args[2:])
	case "app":
		err = appCmd(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println("imc", version)
	case "help", "--help", "-h":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "imc:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `imc — IM connector

Usage:
  imc serve
  imc sidecar [--db PATH] [--secret-file PATH] [--addr 127.0.0.1:0]
  imc admin create EMAIL [--password-stdin]
  imc app create --owner EMAIL --name NAME [--webhook URL]
  imc app list
  imc version

Environment: IMC_ADDR, IMC_DATABASE_URL, IMC_SECRET_KEY, IMC_PUBLIC_URL,
IMC_WEBHOOK_ALLOW_PRIVATE, IMC_POD_ID, IMC_MAX_ACCOUNTS_PER_POD,
IMC_RUN_POLLERS, IMC_RUN_DELIVERY, IMC_MEDIA_TTL. See README.md.
`)
}

func open(ctx context.Context) (config.Config, *store.Store, *secret.Box, error) {
	cfg, err := config.FromEnv()
	if err != nil {
		return cfg, nil, nil, err
	}
	box, err := secret.NewBox(cfg.SecretKey)
	if err != nil {
		return cfg, nil, nil, err
	}
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return cfg, nil, nil, err
	}
	return cfg, st, box, nil
}

func serve() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))

	cfg, st, box, err := open(ctx)
	if err != nil {
		return err
	}
	defer st.Close()
	if !box.Encrypted() {
		slog.Warn("IMC_SECRET_KEY is not set: bot credentials and webhook secrets are stored in plaintext")
	}
	if st.Dialect() == "sqlite" {
		slog.Info("using SQLite — run a single pod; set IMC_DATABASE_URL=postgres://… for several")
	}
	if cfg.PublicURL == "" {
		slog.Warn("IMC_PUBLIC_URL is not set: the console trusts the request's own host for its origin check (fine locally, set it in production)")
	}
	if n, err := st.CountAdmins(ctx); err == nil && n == 0 {
		slog.Warn("no console administrator yet — create one with: imc admin create you@example.com")
	}

	var wg sync.WaitGroup
	var running func() []string
	if cfg.RunPollers {
		rn := runner.New(st, box, runner.Config{
			Pod: cfg.PodID, MaxPerPod: cfg.MaxPerPod, MediaTTL: cfg.MediaTTL,
			ILinkBaseURL: cfg.ILinkBaseURL, CDNBaseURL: cfg.CDNBaseURL,
			TelegramBaseURL: cfg.TelegramBaseURL,
		})
		running = rn.Running
		wg.Add(1)
		go func() { defer wg.Done(); rn.Run(ctx) }()
	}
	if cfg.RunDelivery {
		dl := delivery.New(st, box, delivery.Config{Worker: cfg.PodID, UserAgent: "imc/" + version, AllowPrivate: cfg.WebhookAllowPrivate})
		wg.Add(1)
		go func() { defer wg.Done(); dl.Run(ctx) }()
	}

	mux := http.NewServeMux()
	apiH := api.New(st, box, api.Config{
		ILinkBaseURL: cfg.ILinkBaseURL, CDNBaseURL: cfg.CDNBaseURL,
		TelegramBaseURL: cfg.TelegramBaseURL,
		MediaTTLMs:      cfg.MediaTTL.Milliseconds(), Version: version, Running: running,
	}).Handler()
	mux.Handle("/v1/", apiH)
	mux.Handle("GET /healthz", apiH)
	con, err := console.New(st, box, console.Config{
		PublicURL: cfg.PublicURL, Version: version, AllowPrivateWebhooks: cfg.WebhookAllowPrivate, Docs: docs.API,
	})
	if err != nil {
		return err
	}
	con.Register(mux)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/admin", http.StatusFound) })

	srv := &http.Server{Addr: cfg.Addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() {
		slog.Info("imc listening", "addr", cfg.Addr, "pod", cfg.PodID, "version", version,
			"pollers", cfg.RunPollers, "delivery", cfg.RunDelivery)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	select {
	case <-ctx.Done():
	case err := <-errc:
		stop()
		wg.Wait()
		return err
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	wg.Wait()
	return nil
}

// adminCmd: imc admin create EMAIL [--password-stdin]
func adminCmd(args []string) error {
	if len(args) < 2 || args[0] != "create" {
		return errors.New("usage: imc admin create EMAIL [--password-stdin]")
	}
	email := args[1]
	fs := flag.NewFlagSet("admin create", flag.ContinueOnError)
	fromStdin := fs.Bool("password-stdin", false, "read the password from stdin (automation)")
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}
	password, err := readPassword(*fromStdin)
	if err != nil {
		return err
	}
	ctx := context.Background()
	_, st, _, err := open(ctx)
	if err != nil {
		return err
	}
	defer st.Close()
	u, created, err := console.EnsureAdmin(ctx, st, email, password)
	if err != nil {
		return err
	}
	if created {
		fmt.Printf("administrator %s created — sign in at /admin\n", u.Email)
	} else {
		fmt.Printf("administrator %s: password reset, sessions signed out\n", u.Email)
	}
	return nil
}

func readPassword(fromStdin bool) (string, error) {
	if fromStdin {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New("no terminal: pass --password-stdin and pipe the password")
	}
	fmt.Fprint(os.Stderr, "Password (8+ characters): ")
	p1, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	fmt.Fprint(os.Stderr, "Again: ")
	p2, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	if string(p1) != string(p2) {
		return "", errors.New("passwords don't match")
	}
	return string(p1), nil
}

func appCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("app: expected create | list")
	}
	ctx := context.Background()
	_, st, box, err := open(ctx)
	if err != nil {
		return err
	}
	defer st.Close()

	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("app create", flag.ContinueOnError)
		owner := fs.String("owner", "", "console user (email) who owns the app")
		name := fs.String("name", "", "app name")
		webhook := fs.String("webhook", "", "webhook URL for inbound events")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		u, err := st.UserByEmail(ctx, strings.TrimSpace(*owner))
		if err != nil {
			return fmt.Errorf("--owner %q: no such console user (create one with imc admin create, or in the console)", *owner)
		}
		a, key, err := apps.Create(ctx, st, box, u.ID, *name, *webhook)
		if err != nil {
			return err
		}
		whsec, err := apps.WebhookSecret(box, a)
		if err != nil {
			return err
		}
		fmt.Printf("app:            %s (%s, owner %s)\napi key:        %s\nwebhook secret: %s\n\nThe API key is shown once — store it now. The secret is also shown in the console.\n",
			a.ID, a.Name, u.Email, key, whsec)
	case "list":
		users, err := st.ListUsers(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tOWNER\tWEBHOOK\tDISABLED")
		for _, u := range users {
			list, err := st.ListOwnedApps(ctx, u.ID)
			if err != nil {
				return err
			}
			for _, a := range list {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\n", a.ID, a.Name, u.Email, a.WebhookURL, a.Disabled)
			}
		}
		return tw.Flush()
	default:
		return fmt.Errorf("app: unknown command %q", args[0])
	}
	return nil
}
