# imc — IM connector

imc connects IM bots to agent products. It keeps each bot's upstream
connection alive, turns inbound messages into signed webhooks, and gives
products one HTTP API to reply, show "typing…", and move files — so the
product owns its users, billing and agent calls, and the agent runtime
(e.g. FastClaw) only runs agents.

```
WeChat (iLink)     ⇄ imc ──webhook──▶ your product ──/v1/chat──▶ agent runtime
Telegram (Bot API) ⇄     ◀──HTTP API──
```

Sibling of [agl](https://github.com/thinkany-ai/agl) (agent link): agl links
the user's computer, imc links the user's IM.

- **Channels:** WeChat via iLink (QR login, text, voice transcripts,
  images, files, video, typing) and Telegram via the Bot API (connect a bot
  with its token; long polling, Markdown as HTML, images, files, video,
  voice, typing). The channel layer is pluggable; more IMs follow.
- **Console (`/admin`):** console users (administrators and members, optional
  open signup) each manage their own apps: API keys (two active at most, for
  zero-downtime rotation), webhook URL, signing secret and test ping, bots,
  and webhook events with redelivery. Administrators also manage users and
  see the cluster. Same look and conventions as connany.
- **Multi-tenant:** one deployment serves many products ("apps"), each with
  its own API keys, webhook and signing secret. An app sees only its bots.
- **Multi-pod:** run any number of pods on one Postgres. Each bot is polled
  by exactly one pod (database leases, fair share per pod, ~30 s failover);
  any pod serves the API and delivers webhooks.
- **Reliable inbound:** messages are written to an outbox before the upstream
  cursor moves, deduped by upstream message id, delivered at-least-once,
  in order per chat, with retries for ~16 h.

## Run

```bash
go build -o imc ./cmd/imc

export IMC_DATABASE_URL=imc.db                  # or postgres://… for several pods
export IMC_SECRET_KEY=$(openssl rand -hex 32)   # encrypts bot tokens at rest
export IMC_PUBLIC_URL=https://imc.example.com   # the console's public origin
./imc admin create you@example.com              # first administrator (prompts for a password)
./imc serve                                     # :8790 — console at /admin
```

In the console, create an app for each product (or environment): it gets
an API key (shown once) and a webhook URL + signing secret. The CLI can do
the same for automation:

```bash
./imc app create --owner you@example.com --name weclaw --webhook https://weclaw.im/api/imc/webhook
```

Docker: `docker build -t imc .`; several pods: `deploy/docker-compose.yaml`.

### Configuration

| Variable | Default | |
|---|---|---|
| `IMC_ADDR` | `:8790` | HTTP listen address |
| `IMC_DATABASE_URL` | `imc.db` | SQLite path (one pod) or `postgres://…` (any number of pods) |
| `IMC_SECRET_KEY` | — | Encrypts bot credentials and webhook secrets. **Set it in production and keep it stable.** |
| `IMC_PUBLIC_URL` | — | The console's public origin (`https://…`): its pages must post from it, and https makes the session cookie Secure. Unset: the request's own host is trusted (local only) |
| `IMC_WEBHOOK_ALLOW_PRIVATE` | `false` | Let webhooks and test pings reach loopback / private addresses (local development). Off: only public addresses — console users choose webhook URLs |
| `IMC_POD_ID` | hostname + random | Unique per pod |
| `IMC_MAX_ACCOUNTS_PER_POD` | `1000` | Hard cap on bots one pod polls |
| `IMC_RUN_POLLERS` / `IMC_RUN_DELIVERY` | `true` | Split roles across pods if you like |
| `IMC_MEDIA_TTL` | `24h` | How long attachments stay downloadable |

## Use it from a product

1. **Connect a bot** — `POST /v1/accounts/wechat/login {"owner":"user:42"}`
   returns a QR; render `qrCodeImg`, poll
   `GET /v1/accounts/wechat/login/{sessionId}` every 2–3 s until
   `confirmed`. `owner` is your id for the person; it comes back on every
   event.
2. **Receive** — imc POSTs `message.received` to your webhook. Verify
   `X-Imc-Signature`, dedupe on `id`, answer 2xx fast, then do the work.
3. **Reply** — `POST /v1/messages {"accountId","chatId","text"}` (markdown is
   flattened; `<|split|>` makes separate bubbles; attach files with
   `media`). `POST /v1/typing` while you think.

Full reference: [docs/api.md](docs/api.md).

## Develop

```bash
go test ./...                                   # SQLite
IMC_TEST_POSTGRES="postgres://me@localhost:5432/postgres?sslmode=disable" \
  go test -race ./internal/e2e/                 # same suite on Postgres
```

The e2e suite runs two pods against a fake iLink server: login, polling,
signed webhooks, attachments, replies from a non-polling pod, dedupe,
per-chat ordering under retries, failover, fair share, expiry and rescans.

## Layout

```
cmd/imc            CLI: serve, app management
pkg/ilink          iLink protocol client (importable; FastClaw can embed it)
pkg/imtext         reply shaping: bubble splitting, markdown tables
internal/api       app API (/v1)
internal/console   web console (/admin): users, apps, keys, webhooks, bots, events
internal/apps      app operations shared by console and CLI
internal/runner    per-pod supervisor: leases, fair share, pollers
internal/delivery  webhook outbox: claims, signing, retries
internal/store     SQLite / Postgres
```
