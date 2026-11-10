// Package config reads imc's environment.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/thinkany-ai/imc/internal/secret"
)

// Config is imc's runtime configuration (all from IMC_* env vars).
type Config struct {
	Addr        string // IMC_ADDR, default ":8790"
	DatabaseURL string // IMC_DATABASE_URL: postgres://… for several pods, else a SQLite path (default "imc.db")
	SecretKey   string // IMC_SECRET_KEY: encrypts bot credentials and webhook secrets at rest
	PublicURL   string // IMC_PUBLIC_URL: the console's public origin, e.g. https://imc.example.com (CSRF origin check, secure cookies)
	// IMC_WEBHOOK_ALLOW_PRIVATE: let webhooks reach loopback / private
	// addresses (local development). Off by default: console users pick
	// webhook URLs, so they must not be able to probe the internal network.
	WebhookAllowPrivate bool
	PodID               string        // IMC_POD_ID: unique per pod, default hostname + random
	MaxPerPod           int           // IMC_MAX_ACCOUNTS_PER_POD, default 1000
	RunPollers          bool          // IMC_RUN_POLLERS, default true
	RunDelivery         bool          // IMC_RUN_DELIVERY, default true
	MediaTTL            time.Duration // IMC_MEDIA_TTL, default 24h
	ILinkBaseURL        string        // IMC_ILINK_BASE_URL (tests / proxies)
	CDNBaseURL          string        // IMC_ILINK_CDN_URL (tests / proxies)
	TelegramBaseURL     string        // IMC_TELEGRAM_BASE_URL: a local Bot API server or a test fake
}

// FromEnv loads the config.
func FromEnv() (Config, error) {
	c := Config{
		Addr:            env("IMC_ADDR", ":8790"),
		DatabaseURL:     env("IMC_DATABASE_URL", "imc.db"),
		SecretKey:       os.Getenv("IMC_SECRET_KEY"),
		PublicURL:       os.Getenv("IMC_PUBLIC_URL"),
		PodID:           os.Getenv("IMC_POD_ID"),
		ILinkBaseURL:    os.Getenv("IMC_ILINK_BASE_URL"),
		CDNBaseURL:      os.Getenv("IMC_ILINK_CDN_URL"),
		TelegramBaseURL: os.Getenv("IMC_TELEGRAM_BASE_URL"),
	}
	var err error
	if c.MaxPerPod, err = envInt("IMC_MAX_ACCOUNTS_PER_POD", 1000); err != nil {
		return c, err
	}
	if c.RunPollers, err = envBool("IMC_RUN_POLLERS", true); err != nil {
		return c, err
	}
	if c.RunDelivery, err = envBool("IMC_RUN_DELIVERY", true); err != nil {
		return c, err
	}
	if c.WebhookAllowPrivate, err = envBool("IMC_WEBHOOK_ALLOW_PRIVATE", false); err != nil {
		return c, err
	}
	if c.MediaTTL, err = envDuration("IMC_MEDIA_TTL", 24*time.Hour); err != nil {
		return c, err
	}
	if c.PodID == "" {
		host, _ := os.Hostname()
		c.PodID = host + "-" + secret.RandomHex(3)
	}
	return c, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) (int, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a positive integer", k)
	}
	return n, nil
}

func envBool(k string, def bool) (bool, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", k)
	}
	return b, nil
}

func envDuration(k string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a duration like 24h", k)
	}
	return d, nil
}
