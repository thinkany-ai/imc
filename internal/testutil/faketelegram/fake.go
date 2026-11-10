// Package faketelegram is an in-memory Telegram Bot API for tests: getMe,
// getUpdates, sendMessage, sendChatAction, uploads and getFile downloads.
package faketelegram

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thinkany-ai/imc/pkg/telegram"
)

// Sent is one message or upload the fake received.
type Sent struct {
	Token     string
	Method    string // sendMessage | sendPhoto | sendVideo | sendDocument
	ChatID    string
	Text      string
	ParseMode string
	Filename  string
	Size      int
}

// Bot is a bot the fake knows.
type Bot struct {
	ID       int64
	Username string
}

// Fake is the server. Point IMC_TELEGRAM_BASE_URL at URL.
type Fake struct {
	*httptest.Server

	mu      sync.Mutex
	bots    map[string]Bot // token → bot
	revoked map[string]bool
	updates map[string][]telegram.Update
	nextID  int64
	files   map[string][]byte // file id → bytes
	sent    []Sent
	typing  int
	polls   map[string]int
}

// New starts a fake.
func New() *Fake {
	f := &Fake{
		bots: map[string]Bot{}, revoked: map[string]bool{}, updates: map[string][]telegram.Update{},
		files: map[string][]byte{}, polls: map[string]int{}, nextID: 1000,
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// AddBot registers a token.
func (f *Fake) AddBot(token string, b Bot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bots[token] = b
}

// Revoke makes the token fail with 401.
func (f *Fake) Revoke(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked[token] = true
}

// AddFile stores a downloadable file and returns its id.
func (f *Fake) AddFile(data []byte) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := "file" + strconv.FormatInt(f.nextID, 10)
	f.files[id] = data
	return id
}

// Push queues a message for the bot; it gets the next update id.
func (f *Fake) Push(token string, m telegram.Message) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.updates[token] = append(f.updates[token], telegram.Update{UpdateID: f.nextID, Message: &m})
	return f.nextID
}

// Sent lists what was sent, in order.
func (f *Fake) Sent() []Sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Sent(nil), f.sent...)
}

// Typing counts chat actions.
func (f *Fake) Typing() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.typing
}

// Polls counts getUpdates calls for a token.
func (f *Fake) Polls(token string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.polls[token]
}

func reply(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
}

func fail(w http.ResponseWriter, code int, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": code, "description": desc})
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	if rest, ok := strings.CutPrefix(r.URL.Path, "/file/bot"); ok {
		_, fileID, _ := strings.Cut(rest, "/")
		fileID = strings.TrimPrefix(fileID, "photos/")
		f.mu.Lock()
		data, ok := f.files[fileID]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/bot")
	if !ok {
		http.NotFound(w, r)
		return
	}
	token, method, _ := strings.Cut(rest, "/")
	f.mu.Lock()
	bot, known := f.bots[token]
	revoked := f.revoked[token]
	f.mu.Unlock()
	if !known || revoked {
		fail(w, 401, "Unauthorized")
		return
	}

	var p map[string]any
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		_ = json.NewDecoder(r.Body).Decode(&p)
	}
	str := func(k string) string {
		switch v := p[k].(type) {
		case string:
			return v
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
		return ""
	}

	switch method {
	case "getMe":
		reply(w, map[string]any{"id": bot.ID, "is_bot": true, "first_name": "Test", "username": bot.Username})
	case "deleteWebhook":
		reply(w, true)
	case "getUpdates":
		offset := int64(0)
		if v, ok := p["offset"].(float64); ok {
			offset = int64(v)
		}
		f.mu.Lock()
		f.polls[token]++
		var out []telegram.Update
		for _, u := range f.updates[token] {
			if u.UpdateID >= offset {
				out = append(out, u)
			}
		}
		f.mu.Unlock()
		if len(out) == 0 {
			time.Sleep(50 * time.Millisecond)
		}
		if out == nil {
			out = []telegram.Update{}
		}
		reply(w, out)
	case "sendMessage":
		text, mode := str("text"), str("parse_mode")
		if mode == "HTML" && strings.Contains(text, "&lt;bad") {
			fail(w, 400, "Bad Request: can't parse entities: unsupported start tag")
			return
		}
		f.mu.Lock()
		f.sent = append(f.sent, Sent{Token: token, Method: method, ChatID: str("chat_id"), Text: text, ParseMode: mode})
		f.mu.Unlock()
		reply(w, map[string]any{"message_id": 1})
	case "sendChatAction":
		f.mu.Lock()
		f.typing++
		f.mu.Unlock()
		reply(w, true)
	case "sendPhoto", "sendVideo", "sendDocument":
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			fail(w, 400, "Bad Request: no file")
			return
		}
		field := map[string]string{"sendPhoto": "photo", "sendVideo": "video", "sendDocument": "document"}[method]
		file, hdr, err := r.FormFile(field)
		if err != nil {
			fail(w, 400, "Bad Request: no file")
			return
		}
		data, _ := io.ReadAll(file)
		f.mu.Lock()
		f.sent = append(f.sent, Sent{Token: token, Method: method, ChatID: r.FormValue("chat_id"), Filename: hdr.Filename, Size: len(data)})
		f.mu.Unlock()
		reply(w, map[string]any{"message_id": 2})
	case "getFile":
		id := str("file_id")
		f.mu.Lock()
		data, ok := f.files[id]
		f.mu.Unlock()
		if !ok {
			fail(w, 400, "Bad Request: invalid file_id")
			return
		}
		reply(w, map[string]any{"file_id": id, "file_size": len(data), "file_path": "photos/" + id})
	default:
		fail(w, 404, "Not Found")
	}
}
