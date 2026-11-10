package e2e_test

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/thinkany-ai/imc/internal/api"
	"github.com/thinkany-ai/imc/internal/event"
	"github.com/thinkany-ai/imc/internal/runner"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/internal/testutil/faketelegram"
	"github.com/thinkany-ai/imc/pkg/telegram"
)

const tgToken = "123456:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw0"

func telegramEnv(t *testing.T) (*env, *faketelegram.Fake) {
	e := newEnv(t)
	tg := faketelegram.New()
	t.Cleanup(tg.Close)
	tg.AddBot(tgToken, faketelegram.Bot{ID: 123456, Username: "weclaw_test_bot"})
	e.podCfg = func(c *runner.Config) {
		c.TelegramBaseURL = tg.URL
		c.TelegramPollTimeout = time.Second
	}
	// The env's API server doesn't know the fake: serve one that does.
	srv := httptest.NewServer(api.New(e.st, e.box, api.Config{TelegramBaseURL: tg.URL}).Handler())
	t.Cleanup(srv.Close)
	e.api = srv
	return e, tg
}

func tgMsg(id, from int64, text string) telegram.Message {
	return telegram.Message{
		MessageID: id,
		From:      &telegram.User{ID: from, FirstName: "Ada", Username: "ada"},
		Chat:      telegram.Chat{ID: from, Type: "private"},
		Text:      text,
	}
}

// Connect a bot by token → poll → signed webhook (with a photo) → reply as
// HTML in chunks, with a plain-text retry when Telegram refuses the markup
// → typing → uploads → revoked token marks the account expired.
func TestTelegramEndToEnd(t *testing.T) {
	e, tg := telegramEnv(t)
	pod := e.startPod("pod-a")

	if code, out := e.call("POST", "/v1/accounts/telegram", map[string]any{"owner": "app", "botToken": "nope"}); code != 400 {
		t.Fatalf("bad token shape: %d %v", code, out)
	}
	if code, out := e.call("POST", "/v1/accounts/telegram", map[string]any{"owner": "app", "botToken": "999:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw0"}); code != 400 {
		t.Fatalf("unknown token: %d %v", code, out)
	}
	code, out := e.call("POST", "/v1/accounts/telegram", map[string]any{"owner": "app", "botToken": tgToken})
	if code != 200 {
		t.Fatalf("connect: %d %v", code, out)
	}
	acc := out["account"].(map[string]any)
	bot := out["bot"].(map[string]any)
	if acc["channel"] != "telegram" || acc["externalId"] != "123456" || bot["username"] != "weclaw_test_bot" || acc["credentials"] != nil {
		t.Fatalf("connect view: %v", out)
	}
	accID := acc["id"].(string)
	eventually(t, "polling", func() bool { return len(pod.rn.Running()) == 1 && tg.Polls(tgToken) > 0 })

	// Inbound /start with a payload, then a captioned photo.
	tg.Push(tgToken, tgMsg(1, 42, "/start abc123"))
	photo := tgMsg(2, 42, "")
	photo.Caption = "看看这个"
	photo.Photo = []telegram.PhotoSize{
		{FileID: tg.AddFile([]byte("small")), FileSize: 5},
		{FileID: tg.AddFile([]byte("\x89PNG\r\n\x1a\nbig image")), FileSize: 17},
	}
	tg.Push(tgToken, photo)
	eventually(t, "two messages", func() bool { return len(e.hook.messages()) == 2 })
	var msgs []event.Payload
	for _, p := range e.hook.events() {
		if p.Type == event.MessageReceived {
			msgs = append(msgs, p)
		}
	}
	first, second := msgs[0].Message, msgs[1].Message
	if first.Text != "/start abc123" || first.ChatID != "42" || first.ChatType != "dm" ||
		first.Sender.ID != "42" || first.Sender.Username != "ada" || first.Sender.Name != "Ada" ||
		msgs[0].Account.ID != accID || msgs[0].Account.Channel != "telegram" {
		t.Fatalf("first: %+v", msgs[0])
	}
	if second.Text != "看看这个" || len(second.Media) != 1 || second.Media[0].Kind != "image" || second.Media[0].Size != 17 {
		t.Fatalf("second: %+v", second)
	}

	// Restarting the pod doesn't replay delivered updates (cursor saved).
	pod.stop()
	pod = e.startPod("pod-b")
	eventually(t, "re-polling", func() bool { return len(pod.rn.Running()) == 1 })
	time.Sleep(300 * time.Millisecond)
	if n := len(e.hook.messages()); n != 2 {
		t.Fatalf("replayed: %d messages", n)
	}

	// Reply: markdown → HTML; <|split|> → two messages; long text → chunks.
	long := strings.Repeat("line of text\n", 400) // ~5200 chars
	code, out = e.call("POST", "/v1/messages", map[string]any{
		"accountId": accID, "chatId": "42",
		"text": "## Done\n**ok** `x<y`<|split|>" + long,
	})
	if code != 200 {
		t.Fatalf("send: %d %v", code, out)
	}
	sent := tg.Sent()
	if len(sent) != 3 || out["sent"].(float64) != 3 {
		t.Fatalf("sent %v: %+v", out, sent)
	}
	if sent[0].ParseMode != "HTML" || sent[0].Text != "<b>Done</b>\n<b>ok</b> <code>x&lt;y</code>" || sent[0].ChatID != "42" {
		t.Fatalf("html: %+v", sent[0])
	}
	if len(sent[1].Text) > telegram.MaxChunk || len(sent[1].Text)+len(sent[2].Text) < len(long)-20 {
		t.Fatalf("chunks: %d + %d", len(sent[1].Text), len(sent[2].Text))
	}

	// Markup Telegram refuses goes again as plain text.
	if code, out := e.call("POST", "/v1/messages", map[string]any{"accountId": accID, "chatId": "42", "text": "**<bad** markup"}); code != 200 {
		t.Fatalf("fallback send: %d %v", code, out)
	}
	sent = tg.Sent()
	if last := sent[len(sent)-1]; last.ParseMode != "" || last.Text != "<bad markup" {
		t.Fatalf("fallback: %+v", last)
	}

	// Typing and an upload.
	if code, _ := e.call("POST", "/v1/typing", map[string]any{"accountId": accID, "chatId": "42"}); code != 200 || tg.Typing() != 1 {
		t.Fatalf("typing: %d %d", code, tg.Typing())
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 100)...)
	code, out = e.call("POST", "/v1/messages", map[string]any{
		"accountId": accID, "chatId": "42",
		"media": []map[string]any{
			{"data": base64.StdEncoding.EncodeToString(png), "contentType": "image/png"},
			{"data": base64.StdEncoding.EncodeToString([]byte("%PDF-1.4")), "filename": "r.pdf", "contentType": "application/pdf"},
		},
	})
	sent = tg.Sent()
	if code != 200 || sent[len(sent)-2].Method != "sendPhoto" || sent[len(sent)-1].Method != "sendDocument" || sent[len(sent)-1].Filename != "r.pdf" {
		t.Fatalf("uploads: %d %v %+v", code, out, sent[len(sent)-2:])
	}

	// A revoked token expires the account and tells the app.
	tg.Revoke(tgToken)
	eventually(t, "expired", func() bool {
		a, err := e.st.GetAccount(t.Context(), accID)
		return err == nil && a.Status == store.AccountExpired
	})
	eventually(t, "account.disconnected", func() bool {
		for _, p := range e.hook.events() {
			if p.Type == event.AccountDisconnected && p.Reason == event.ReasonExpired && p.Account.ID == accID {
				return true
			}
		}
		return false
	})
	if code, out := e.call("POST", "/v1/messages", map[string]any{"accountId": accID, "chatId": "42", "text": "hi"}); code != http.StatusConflict {
		t.Fatalf("send on expired: %d %v", code, out)
	}
}
