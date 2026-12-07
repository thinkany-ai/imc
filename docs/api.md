# imc API

Base URL: wherever `imc serve` listens. JSON in and out, camelCase.
Errors: non-2xx with `{"error": {"code": "...", "message": "..."}}`.

## Auth

Apps: `Authorization: Bearer imc_…` — an API key of the app, created in the
console (or `imc app create`). Every `/v1` call sees only that app's bots,
sessions, media and events. Revoked keys and disabled apps are refused.

## Accounts (bots)

An **account** is one connected bot: one WeChat bot from one QR scan, or
one Telegram bot connected with its @BotFather token. It
belongs to an app and to an **owner** — any string the app picks for the
person (`"user:42"`). Scanning a bot that is already connected moves it to
the new app/owner (same account id, new credentials); the previous binding
gets `account.disconnected` with reason `rebound`.

```jsonc
Account = {
  "id": "acc_…", "appId": "app_…", "owner": "user:42",
  "channel": "wechat" | "telegram", "externalId": "…@im.bot",   // telegram: the bot's numeric id
  "status": "active" | "expired",       // expired: the owner must scan again
  "createdAt": 1793958036376, "updatedAt": 1793958036376   // unix ms
}
```

| Method & path | Body | 200 response |
|---|---|---|
| `POST /v1/accounts/wechat/login` | `{"owner"}` | `{"sessionId","qrCode","qrCodeImg","expiresAt"}` — render `qrCodeImg` as a QR code (today it is a `liteapp.weixin.qq.com` URL). Valid 5 min. |
| `GET /v1/accounts/wechat/login/{sessionId}` | — | `{"status": "wait"\|"scaned"\|"confirmed"\|"expired", "account"?}` — poll every 2–3 s; one call waits ≤ 15 s upstream. `confirmed` carries the account and queues `account.connected`. |
| `POST /v1/accounts/telegram` | `{"owner","botToken"}` | `{"account","bot": {"id","username","name"}}` — checks the token with `getMe`, removes any webhook on the bot (imc long-polls it) and starts polling. Connecting the same bot again updates its token/owner. `400` for a token Telegram rejects. |
| `GET /v1/accounts?owner=` | — | `{"accounts": [Account]}` newest first; `owner` optional |
| `GET /v1/accounts/{id}` | — | `{"account": Account}` |
| `DELETE /v1/accounts/{id}` | — | `{"ok": true}` — stops polling within a lease tick (~10 s) |
| `POST /v1/accounts/{id}/links` | `{"data", "ttlSeconds"?}` | `{"link": {"token","url","expiresAt"}}` — Telegram only; see **Start links**. |

## Start links

One Telegram bot is shared by everyone, so a chat on it doesn't say which
of your users it is. A start link does: mint one for the person signed in
on your site, with whatever you need to know about them in `data`, and
show `url` as a button or QR code.

```jsonc
POST /v1/accounts/acc_…/links
{ "data": "{\"user\":\"42\",\"agent\":\"a1\"}",   // opaque string, ≤ 2 KB
  "ttlSeconds": 900 }                               // 60 s – 7 days, default 15 min
→ { "link": { "token": "lnk_…", "url": "https://t.me/<bot>?start=lnk_…", "expiresAt": 1793958936376 } }
```

Opening the link sends `/start lnk_…` in a private chat. The first chat to
do so claims it, and that message.received carries the link:

```jsonc
"message": { …, "text": "/start lnk_…",
  "link": { "token": "lnk_…", "valid": true, "data": "{\"user\":\"42\",\"agent\":\"a1\"}" } }
```

`valid: false` (no `data`) means the link is unknown, expired, or was
claimed by another chat; ask the person for a fresh one. The same chat
opening it again still gets `valid: true`. Links are one-time and only work
on the bot they were made for. Other `/start` payloads arrive as plain text
with no `link`.

## Sending

`POST /v1/messages`

```jsonc
{
  "accountId": "acc_…",
  "chatId": "…",                 // message.chatId from the webhook
  "text": "## 结果\n**完成**<|split|>第二条",
  "format": "markdown",          // default; "plain" sends text untouched
  "media": [                     // ≤ 10; each ≤ 25 MB
    { "mediaId": "med_…" },
    { "data": "<base64>", "filename": "report.pdf", "contentType": "application/pdf" }
  ]
}
→ { "ok": true, "sent": 3 }      // bubbles + attachments sent
```

- Markdown is flattened for WeChat (headings, bold, code markers removed;
  tables become `label: value` lines). On Telegram it is sent as HTML
  (bold, code, links, bullets; tables flattened), falling back to plain
  text if Telegram refuses the markup, and long text is split into several
  messages (one bubble may count as more than one in `sent`).
- `<|split|>` splits the text into separate bubbles, in order.
- Images / videos / other files are picked from `contentType` or the file
  extension.
- Images go as photos, videos as videos, anything else as a document.
- Any pod can send: the chat's reply context (WeChat `context_token`) is
  shared in the database. Upstream failures return `502 upstream_error`;
  an expired account returns `409 account_inactive`.

`POST /v1/typing {"accountId","chatId"}` → `{"ok": true}` — "typing…" for a
few seconds; repeat every ~5 s while you work.

## Media

| Method & path | Body | 200 response |
|---|---|---|
| `POST /v1/media?filename=` | the file (raw), `Content-Type` set | `{"media": {"id","contentType","filename","size","expiresAt"}}` |
| `GET /v1/media/{id}` | — | the bytes (inbound attachments and your uploads) |

Media lives `IMC_MEDIA_TTL` (24 h). Inbound attachments are downloaded and
decrypted by imc; the webhook carries ids, not bytes.

## Webhooks

imc POSTs each event to the app's webhook URL:

```http
POST <webhookUrl>
Content-Type: application/json
X-Imc-Event-Id: evt_…
X-Imc-Event-Type: message.received
X-Imc-Signature: t=1793958036,v1=<hex hmac-sha256(webhookSecret, t + "." + body)>
```

Verify the signature (and reject old `t`), dedupe on `id`, and return 2xx
within 10 s — do slow work (running the agent) after responding. Any other
answer is retried after 5 s, 15 s, 30 s, 1 m, 2 m, 5 m, 10 m, 30 m, 1 h, 2 h,
4 h, 8 h, then the event is dropped. Events of one chat arrive in order: a
failing event holds back later events of **its chat only**.

```jsonc
// message.received
{
  "id": "evt_…", "type": "message.received", "createdAt": "2026-11-06T09:40:36.4Z",
  "account": { "id": "acc_…", "channel": "wechat", "externalId": "…@im.bot", "owner": "user:42" },
  "message": {
    "id": "7311…", "chatId": "o9cq…@im.wechat", "chatType": "dm",
    "sender": { "id": "o9cq…@im.wechat", "isOwner": true },   // isOwner: the person who scanned (WeChat)
    // Telegram: chatId / sender.id are numeric strings, chatType "dm" or
    // "group", and sender carries "name" and "username". "/start <payload>"
    // arrives as text; a start link from the links API also sets "link".
    "text": "帮我看下这个",                                     // voice → its transcript
    "media": [ { "id": "med_…", "kind": "image", "contentType": "image/png", "size": 48213 } ]
  }
}

// account.connected — after a confirmed scan
{ "id": "evt_…", "type": "account.connected", "createdAt": "…", "account": { … } }

// account.disconnected — reason "expired" (WeChat revoked the bot, or the
// Telegram token was revoked; the owner must connect it again) or "rebound" (scanned into another app / owner)
{ "id": "evt_…", "type": "account.disconnected", "createdAt": "…", "account": { … }, "reason": "expired" }
```

## Event Stream (Sidecar / Pull)

Apps without a public webhook URL (such as local desktop sidecars started via
`imc sidecar --db PATH --secret-file PATH --addr 127.0.0.1:0`) can consume the
same outbox over Server-Sent Events:

| Method & path | Body | Response |
|---|---|---|
| `GET /v1/events/stream` | — | `text/event-stream` emitting `id`, `event`, and `data` (same JSON payload as webhooks), strictly ordered per chat. Disconnecting immediately releases unacked claims. |
| `POST /v1/events/{id}/ack` | — | `{"ok": true}` — marks delivered and unblocks the next event in that chat. |
| `POST /v1/events/{id}/nack` | `{"delayMs"?, "error"?}` | `{"ok": true}` — releases and schedules retry. |

## App info

`GET /v1/app` → `{"app": {...}, "events": {"pending": 0, "delivered": 120, "failed": 0}}`

## Apps, keys and the console

Apps are created and managed in the console (`/admin`) by their owner:

- **API keys** — an app has at most two active keys. Rotate without
  downtime: create a second key, deploy it, then revoke the old one. Only a
  hash and a display prefix are stored; a key is shown once.
- **Webhook** — URL, signing secret (show / rotate), and **Send test event**,
  which POSTs `{"id","type":"ping","createdAt","app":{"id","name"}}` signed
  like any event. Answer it with 2xx.
- **Disable** — API calls get 403, bots stop being polled, events wait.
- **Delete** — revokes every key, deletes its bots (users must scan again),
  events and media.

Webhook URLs must resolve to public addresses unless the deployment sets
`IMC_WEBHOOK_ALLOW_PRIVATE=true`.

## Scaling

- Point every pod at the same Postgres. Each active bot is polled by one
  pod: pods heartbeat, take `ceil(bots / live pods)` each through leases
  (30 s TTL, renewed every 10 s), and hand extras back when pods join. A
  dead pod's bots move within ~30 s.
- The upstream sync cursor and each chat's reply context live in the
  database, so a bot can move between pods, and any pod can send.
- Inbound messages are queued before the cursor advances and deduped by
  upstream message id, so a crash or a handover replays rather than loses
  — and never doubles.
- `IMC_RUN_POLLERS=false` / `IMC_RUN_DELIVERY=false` split API, polling and
  delivery onto different pods if you want.
