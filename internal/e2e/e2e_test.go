package e2e_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thinkany-ai/imc/internal/api"
	"github.com/thinkany-ai/imc/internal/apps"
	"github.com/thinkany-ai/imc/internal/delivery"
	"github.com/thinkany-ai/imc/internal/event"
	"github.com/thinkany-ai/imc/internal/runner"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
	"github.com/thinkany-ai/imc/internal/testutil/fakeilink"
	"github.com/thinkany-ai/imc/pkg/ilink"
)

// --- harness ---------------------------------------------------------------

// testDSN is a fresh SQLite file, or — with IMC_TEST_POSTGRES set to an
// admin URL (postgres://me@localhost:5432/postgres?sslmode=disable) — a fresh
// Postgres database dropped after the test.
func testDSN(t *testing.T) string {
	admin := os.Getenv("IMC_TEST_POSTGRES")
	if admin == "" {
		return "file:" + filepath.Join(t.TempDir(), "imc.db")
	}
	db, err := sql.Open("postgres", admin)
	if err != nil {
		t.Fatal(err)
	}
	name := "imc_test_" + secret.RandomHex(6)
	if _, err := db.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
		db.Close()
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

type hook struct {
	t      *testing.T
	secret string
	srv    *httptest.Server

	mu     sync.Mutex
	got    []event.Payload
	fail   map[string]int // message text → remaining 500s to answer
	badSig int
}

func newHook(t *testing.T) *hook {
	h := &hook{t: t, fail: map[string]int{}}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !h.verify(r.Header.Get("X-Imc-Signature"), body) {
			h.mu.Lock()
			h.badSig++
			h.mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var p event.Payload
		_ = json.Unmarshal(body, &p)
		h.mu.Lock()
		defer h.mu.Unlock()
		if p.Message != nil && h.fail[p.Message.Text] > 0 {
			h.fail[p.Message.Text]--
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		h.got = append(h.got, p)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hook) verify(sig string, body []byte) bool {
	var ts, v1 string
	for _, part := range strings.Split(sig, ",") {
		k, v, _ := strings.Cut(part, "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			v1 = v
		}
	}
	mac := hmac.New(sha256.New, []byte(h.secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return hmac.Equal([]byte(v1), []byte(hex.EncodeToString(mac.Sum(nil))))
}

func (h *hook) events() []event.Payload {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]event.Payload(nil), h.got...)
}

func (h *hook) messages() []string {
	var out []string
	for _, p := range h.events() {
		if p.Type == event.MessageReceived {
			out = append(out, p.Message.Text)
		}
	}
	return out
}

// pod is one imc process: its own Store handle on the shared database, a
// runner and a deliverer.
type pod struct {
	name   string
	st     *store.Store
	rn     *runner.Runner
	cancel context.CancelFunc
	done   chan struct{}
}

type env struct {
	t     *testing.T
	dsn   string
	box   *secret.Box
	fake  *fakeilink.Fake
	hook  *hook
	api   *httptest.Server
	key   string
	appID string
	owner *store.User
	st    *store.Store
	// podCfg tweaks each pod's runner config.
	podCfg func(*runner.Config)
}

func newEnv(t *testing.T) *env {
	t.Helper()
	delivery.Schedule = []time.Duration{50 * time.Millisecond, 50 * time.Millisecond, 50 * time.Millisecond, 50 * time.Millisecond}
	e := &env{t: t, dsn: testDSN(t), fake: fakeilink.New()}
	t.Cleanup(e.fake.Close)
	var err error
	if e.box, err = secret.NewBox("test-secret-key"); err != nil {
		t.Fatal(err)
	}
	if e.st, err = store.Open(context.Background(), e.dsn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.st.Close() })
	e.hook = newHook(t)
	e.owner = &store.User{ID: secret.ID("usr_"), Email: "owner@example.test", PasswordHash: "x", Role: store.RoleAdmin}
	if err := e.st.CreateUser(context.Background(), e.owner); err != nil {
		t.Fatal(err)
	}
	a, key, err := apps.Create(context.Background(), e.st, e.box, e.owner.ID, "weclaw", e.hook.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	whsec, err := apps.WebhookSecret(e.box, a)
	if err != nil {
		t.Fatal(err)
	}
	e.key, e.appID, e.hook.secret = key, a.ID, whsec
	e.api = httptest.NewServer(api.New(e.st, e.box, api.Config{ILinkBaseURL: e.fake.URL, CDNBaseURL: e.fake.CDN()}).Handler())
	t.Cleanup(e.api.Close)
	return e
}

func (e *env) startPod(name string) *pod {
	e.t.Helper()
	st, err := store.Open(context.Background(), e.dsn)
	if err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &pod{name: name, st: st, cancel: cancel, done: make(chan struct{})}
	rc := runner.Config{
		Pod: name, LeaseTTL: 900 * time.Millisecond, Tick: 150 * time.Millisecond,
		ILinkBaseURL: e.fake.URL, CDNBaseURL: e.fake.CDN(),
	}
	if e.podCfg != nil {
		e.podCfg(&rc)
	}
	p.rn = runner.New(st, e.box, rc)
	dl := delivery.New(st, e.box, delivery.Config{Worker: name, Interval: 30 * time.Millisecond, Timeout: 2 * time.Second, AllowPrivate: true})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); p.rn.Run(ctx) }()
	go func() { defer wg.Done(); dl.Run(ctx) }()
	go func() { wg.Wait(); st.Close(); close(p.done) }()
	e.t.Cleanup(p.stop)
	return p
}

func (p *pod) stop() {
	p.cancel()
	<-p.done
}

func (e *env) call(method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.api.URL+path, rd)
	req.Header.Set("Authorization", "Bearer "+e.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// connect runs the QR login for owner and returns the account id.
func (e *env) connect(owner, token, botID, scanner string) string {
	e.t.Helper()
	code, out := e.call("POST", "/v1/accounts/wechat/login", map[string]any{"owner": owner})
	if code != 200 || out["sessionId"] == "" || out["qrCodeImg"] == "" {
		e.t.Fatalf("start login: %d %v", code, out)
	}
	sid := out["sessionId"].(string)
	if code, out := e.call("GET", "/v1/accounts/wechat/login/"+sid, nil); code != 200 || out["status"] != "wait" {
		e.t.Fatalf("login wait: %d %v", code, out)
	}
	e.fake.Confirm(token, botID, scanner)
	code, out = e.call("GET", "/v1/accounts/wechat/login/"+sid, nil)
	if code != 200 || out["status"] != "confirmed" {
		e.t.Fatalf("login confirm: %d %v", code, out)
	}
	acc := out["account"].(map[string]any)
	if acc["owner"] != owner || acc["externalId"] != botID || acc["credentials"] != nil {
		e.t.Fatalf("account view: %v", acc)
	}
	// Polling the finished session again is stable.
	if _, again := e.call("GET", "/v1/accounts/wechat/login/"+sid, nil); again["status"] != "confirmed" {
		e.t.Fatalf("finished session: %v", again)
	}
	return acc["id"].(string)
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func textMsg(id int64, from, ctxTok, text string) ilink.Message {
	return ilink.Message{
		MessageID: id, FromUserID: from, MessageType: ilink.MsgTypeUser, MessageState: ilink.MsgStateFinish,
		ContextToken: ctxTok, ItemList: []ilink.Item{{Type: ilink.ItemText, TextItem: &ilink.TextItem{Text: text}}},
	}
}

func holders(pods ...*pod) map[string][]string {
	out := map[string][]string{}
	for _, p := range pods {
		out[p.name] = p.rn.Running()
	}
	return out
}

// --- tests -----------------------------------------------------------------

// The main path across two pods: scan → one pod polls → signed webhook with
// the attachment → reply through the API (any pod) with the chat's context
// token → dedupe → failover when the polling pod goes away.
func TestTwoPodsEndToEnd(t *testing.T) {
	e := newEnv(t)
	podA, podB := e.startPod("pod-a"), e.startPod("pod-b")
	accID := e.connect("user:alice", "tok-1", "bot1@im.bot", "wx-alice")

	eventually(t, "exactly one pod polling the bot", func() bool {
		h := holders(podA, podB)
		return len(h["pod-a"])+len(h["pod-b"]) == 1
	})
	eventually(t, "account.connected", func() bool {
		ev := e.hook.events()
		return len(ev) > 0 && ev[0].Type == event.AccountConnected && ev[0].Account.Owner == "user:alice"
	})

	// Inbound text + image.
	img := []byte("\x89PNG\r\n\x1a\nfake image bytes")
	m := textMsg(101, "wx-alice", "ctx-1", "你好")
	m.ItemList = append(m.ItemList, ilink.Item{Type: ilink.ItemImage, ImageItem: &ilink.ImageItem{Media: e.fake.AddCDNObject(img)}})
	e.fake.Push("tok-1", m)
	eventually(t, "message.received", func() bool { return len(e.hook.messages()) == 1 })
	var got event.Payload
	for _, p := range e.hook.events() {
		if p.Type == event.MessageReceived {
			got = p
		}
	}
	if got.Message.Text != "你好" || got.Message.ChatID != "wx-alice" || !got.Message.Sender.IsOwner ||
		got.Account.ID != accID || len(got.Message.Media) != 1 || got.Message.Media[0].Kind != "image" {
		t.Fatalf("payload: %+v", got)
	}
	// The attachment downloads decrypted.
	req, _ := http.NewRequest("GET", e.api.URL+"/v1/media/"+got.Message.Media[0].ID, nil)
	req.Header.Set("Authorization", "Bearer "+e.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(data, img) || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("media: %q %s", data, resp.Header.Get("Content-Type"))
	}

	// Reply through the API: markdown flattened, split into bubbles, the
	// chat's context token attached (the API server isn't the polling pod).
	code, out := e.call("POST", "/v1/messages", map[string]any{
		"accountId": accID, "chatId": "wx-alice",
		"text":  "## 结果\n**完成**<|split|>第二条",
		"media": []map[string]any{{"data": base64.StdEncoding.EncodeToString([]byte("report")), "filename": "r.txt"}},
	})
	if code != 200 || out["sent"] != float64(3) {
		t.Fatalf("send: %d %v", code, out)
	}
	sent := e.fake.Sent()
	if len(sent) != 3 || sent[0].Item.TextItem.Text != "结果\n完成" || sent[1].Item.TextItem.Text != "第二条" ||
		sent[2].Item.Type != ilink.ItemFile || sent[0].ContextToken != "ctx-1" || sent[0].To != "wx-alice" || sent[0].Token != "tok-1" {
		t.Fatalf("sent: %+v", sent)
	}
	if code, _ := e.call("POST", "/v1/typing", map[string]any{"accountId": accID, "chatId": "wx-alice"}); code != 200 || e.fake.Typing() != 1 {
		t.Fatalf("typing: %d", code)
	}

	// The same upstream message delivered twice → one event.
	e.fake.Push("tok-1", textMsg(101, "wx-alice", "ctx-1", "你好"))
	e.fake.Push("tok-1", textMsg(102, "wx-alice", "ctx-2", "第二句"))
	eventually(t, "second message", func() bool { return len(e.hook.messages()) == 2 })
	time.Sleep(200 * time.Millisecond)
	if msgs := e.hook.messages(); len(msgs) != 2 || msgs[1] != "第二句" {
		t.Fatalf("dedupe: %v", msgs)
	}

	// Failover: stop the polling pod; the other takes the bot over.
	var polling, other *pod = podA, podB
	if len(podB.rn.Running()) == 1 {
		polling, other = podB, podA
	}
	polling.stop()
	eventually(t, "the other pod takes over", func() bool { return len(other.rn.Running()) == 1 })
	e.fake.Push("tok-1", textMsg(103, "wx-alice", "ctx-3", "换了 pod"))
	eventually(t, "message after failover", func() bool { return len(e.hook.messages()) == 3 })

	if e.hook.badSig != 0 {
		t.Fatalf("%d webhook calls with a bad signature", e.hook.badSig)
	}
}

// A webhook failure holds back only its own chat, and retries keep order.
func TestDeliveryOrderPerChat(t *testing.T) {
	e := newEnv(t)
	e.startPod("pod-a")
	e.connect("user:bob", "tok-2", "bot2@im.bot", "wx-bob")
	eventually(t, "connected", func() bool { return len(e.hook.events()) == 1 })

	e.hook.mu.Lock()
	e.hook.fail["one"] = 2 // two 500s, then OK
	e.hook.mu.Unlock()
	e.fake.Push("tok-2", textMsg(1, "wx-carol", "c", "one"))
	e.fake.Push("tok-2", textMsg(2, "wx-carol", "c", "two"))
	e.fake.Push("tok-2", textMsg(3, "wx-dave", "d", "other chat"))
	eventually(t, "all delivered", func() bool { return len(e.hook.messages()) == 3 })
	msgs := e.hook.messages()
	if msgs[0] != "other chat" || msgs[1] != "one" || msgs[2] != "two" {
		t.Fatalf("order: %v (the other chat must not wait; carol's must stay in order)", msgs)
	}
}

// Accounts spread over pods: ceil(n / pods) each.
func TestFairShare(t *testing.T) {
	e := newEnv(t)
	for i := 1; i <= 4; i++ {
		e.connect(fmt.Sprintf("user:%d", i), fmt.Sprintf("tok-f%d", i), fmt.Sprintf("bot-f%d@im.bot", i), "wx")
	}
	podA := e.startPod("pod-a")
	eventually(t, "one pod holds all", func() bool { return len(podA.rn.Running()) == 4 })
	podB := e.startPod("pod-b")
	eventually(t, "two pods share", func() bool {
		h := holders(podA, podB)
		return len(h["pod-a"]) >= 1 && len(h["pod-b"]) >= 1 && len(h["pod-a"])+len(h["pod-b"]) == 4 && len(h["pod-a"]) <= 3
	})
	// Every bot polled by exactly one pod.
	seen := map[string]int{}
	for _, ids := range holders(podA, podB) {
		for _, id := range ids {
			seen[id]++
		}
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("%s polled by %d pods", id, n)
		}
	}
}

// A revoked token: the account goes expired, the app hears about it, sends
// are refused, and a rescan brings it back under the same id.
func TestExpiryAndRescan(t *testing.T) {
	e := newEnv(t)
	e.podCfg = func(c *runner.Config) { c.ExpiredAfter = 3; c.Backoff = 20 * time.Millisecond }
	p := e.startPod("pod-a")
	accID := e.connect("user:erin", "tok-3", "bot3@im.bot", "wx-erin")
	eventually(t, "polling", func() bool { return len(p.rn.Running()) == 1 })
	e.fake.Expire("tok-3")
	eventually(t, "account.disconnected", func() bool {
		for _, ev := range e.hook.events() {
			if ev.Type == event.AccountDisconnected && ev.Reason == event.ReasonExpired && ev.Account.ID == accID {
				return true
			}
		}
		return false
	})
	eventually(t, "poller stopped", func() bool { return len(p.rn.Running()) == 0 })
	if _, out := e.call("GET", "/v1/accounts/"+accID, nil); out["account"].(map[string]any)["status"] != "expired" {
		t.Fatalf("status: %v", out)
	}
	if code, out := e.call("POST", "/v1/messages", map[string]any{"accountId": accID, "chatId": "wx-erin", "text": "hi"}); code != 409 {
		t.Fatalf("send to expired: %d %v", code, out)
	}
	// Rescan: same bot, new token → same account, active, polled again.
	if again := e.connect("user:erin", "tok-3b", "bot3@im.bot", "wx-erin"); again != accID {
		t.Fatalf("rescan id: %s", again)
	}
	eventually(t, "polling again", func() bool { return len(p.rn.Running()) == 1 })
	e.fake.Push("tok-3b", textMsg(9, "wx-erin", "c", "回来了"))
	eventually(t, "message after rescan", func() bool { return len(e.hook.messages()) == 1 })
}

// Scanning a bot already connected to another owner moves it there and
// tells the old binding it's gone.
func TestRebind(t *testing.T) {
	e := newEnv(t)
	first := e.connect("user:frank", "tok-4", "bot4@im.bot", "wx-frank")
	second := e.connect("user:grace", "tok-5", "bot4@im.bot", "wx-grace")
	if first != second {
		t.Fatalf("same bot must keep its account id: %s vs %s", first, second)
	}
	e.startPod("pod-a")
	eventually(t, "events", func() bool { return len(e.hook.events()) == 3 })
	var types []string
	for _, ev := range e.hook.events() {
		types = append(types, ev.Type+":"+ev.Account.Owner+":"+ev.Reason)
	}
	want := []string{"account.connected:user:frank:", "account.disconnected:user:frank:rebound", "account.connected:user:grace:"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("events: %v", types)
	}
	// Owner filter.
	_, out := e.call("GET", "/v1/accounts?owner=user:grace", nil)
	if list := out["accounts"].([]any); len(list) != 1 {
		t.Fatalf("list: %v", out)
	}
	_, out = e.call("GET", "/v1/accounts?owner=user:frank", nil)
	if list := out["accounts"].([]any); len(list) != 0 {
		t.Fatalf("frank must have none: %v", out)
	}
}

// Apps are isolated: another app's key sees nothing of this one's.
func TestAppIsolationAndAuth(t *testing.T) {
	e := newEnv(t)
	accID := e.connect("user:h", "tok-6", "bot6@im.bot", "wx-h")
	_, other, err := apps.Create(context.Background(), e.st, e.box, e.owner.ID, "workany", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/accounts/" + accID} {
		req, _ := http.NewRequest("GET", e.api.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+other)
		resp, _ := http.DefaultClient.Do(req)
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("other app reads %s: %d", path, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest("POST", e.api.URL+"/v1/messages", strings.NewReader(`{"accountId":"`+accID+`","chatId":"x","text":"hi"}`))
	req.Header.Set("Authorization", "Bearer "+other)
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("other app sends: %d", resp.StatusCode)
	}
	req, _ = http.NewRequest("GET", e.api.URL+"/v1/accounts", nil)
	req.Header.Set("Authorization", "Bearer imc_wrong")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("bad key: %d", resp.StatusCode)
	}
	// Delete stops it from being used.
	if code, _ := e.call("DELETE", "/v1/accounts/"+accID, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := e.call("GET", "/v1/accounts/"+accID, nil); code != 404 {
		t.Fatalf("after delete: %d", code)
	}
}
