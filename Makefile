VERSION ?= 0.1.0

# Optional local settings (IMC_SECRET_KEY, IMC_ADDR, …) for `make dev`.
-include .env
export

build:
	go build -ldflags "-X main.version=$(VERSION)" -o imc ./cmd/imc

# Hot-reload dev server: rebuilds and restarts on .go / template / asset changes.
dev:
	@command -v air >/dev/null || go install github.com/air-verse/air@latest
	IMC_WEBHOOK_ALLOW_PRIVATE=$${IMC_WEBHOOK_ALLOW_PRIVATE:-true} air -c .air.toml

test:
	go test ./...

test-pg:
	IMC_TEST_POSTGRES="postgres://$(USER)@localhost:5432/postgres?sslmode=disable" go test -race ./internal/e2e/

.PHONY: build dev test test-pg
