// Package fakeilink is an in-memory iLink server for tests: QR login,
// getupdates, sendmessage, typing, and the encrypted CDN.
package fakeilink

import (
	"crypto/aes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/thinkany-ai/imc/pkg/ilink"
)

// Sent is one sendmessage the fake received.
type Sent struct {
	Token        string
	To           string
	ContextToken string
	Item         ilink.Item
}

// Fake is the server. Point IMC_ILINK_BASE_URL at URL and the CDN at CDN().
type Fake struct {
	*httptest.Server

	mu        sync.Mutex
	queue     map[string][]ilink.Message // bot token → pending messages
	polls     map[string]int             // bot token → getupdates calls
	sent      []Sent
	typing    int
	qrStatus  ilink.QRStatus
	cdn       map[string][]byte // encrypt_query_param → ciphertext
	uploads   int
	expireTok map[string]bool
	PollHold  time.Duration // how long an empty getupdates is held
}

// New starts a fake.
func New() *Fake {
	f := &Fake{
		queue: map[string][]ilink.Message{}, polls: map[string]int{},
		cdn: map[string][]byte{}, expireTok: map[string]bool{}, PollHold: 50 * time.Millisecond,
		qrStatus: ilink.QRStatus{Status: ilink.QRWait},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// CDN is the CDN base URL to configure.
func (f *Fake) CDN() string { return f.URL + "/c2c" }

// Confirm makes the next QR status poll confirm with these credentials.
func (f *Fake) Confirm(token, botID, userID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.qrStatus = ilink.QRStatus{Status: ilink.QRConfirmed, BotToken: token, BotID: botID, UserID: userID}
}

// Push queues an inbound message for the bot with this token.
func (f *Fake) Push(token string, m ilink.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue[token] = append(f.queue[token], m)
}

// Expire makes every poll with this token answer SessionExpired.
func (f *Fake) Expire(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expireTok[token] = true
}

// Sent returns what was sent so far.
func (f *Fake) Sent() []Sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Sent(nil), f.sent...)
}

// Polls returns how many getupdates calls a token made.
func (f *Fake) Polls(token string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.polls[token]
}

// Typing returns how many typing indicators were sent.
func (f *Fake) Typing() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.typing
}

// AddCDNObject stores plaintext encrypted on the CDN and returns the media
// reference an inbound item carries.
func (f *Fake) AddCDNObject(plaintext []byte) *ilink.MediaInfo {
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	param := "obj-" + hex.EncodeToString(key[:4])
	f.mu.Lock()
	f.cdn[param] = ecb(plaintext, key, true)
	f.mu.Unlock()
	return &ilink.MediaInfo{
		EncryptQueryParam: param,
		AESKey:            base64.StdEncoding.EncodeToString([]byte(hex.EncodeToString(key))),
		EncryptType:       1,
	}
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case r.URL.Path == "/ilink/bot/get_bot_qrcode":
		writeJSON(w, map[string]any{"qrcode": "qr-" + hex.EncodeToString([]byte(time.Now().String()))[:12], "qrcode_img_content": "iVBORw0KGgo="})
	case r.URL.Path == "/ilink/bot/get_qrcode_status":
		f.mu.Lock()
		st := f.qrStatus
		if st.Status == ilink.QRConfirmed {
			f.qrStatus = ilink.QRStatus{Status: ilink.QRWait} // one scan per QR
		}
		f.mu.Unlock()
		writeJSON(w, st)
	case r.URL.Path == "/ilink/bot/getupdates":
		f.getUpdates(w, r, token)
	case r.URL.Path == "/ilink/bot/sendmessage":
		var req struct {
			Msg struct {
				ToUserID     string       `json:"to_user_id"`
				ContextToken string       `json:"context_token"`
				ItemList     []ilink.Item `json:"item_list"`
			} `json:"msg"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		for _, it := range req.Msg.ItemList {
			f.sent = append(f.sent, Sent{Token: token, To: req.Msg.ToUserID, ContextToken: req.Msg.ContextToken, Item: it})
		}
		f.mu.Unlock()
		writeJSON(w, map[string]any{"ret": 0})
	case r.URL.Path == "/ilink/bot/getconfig":
		writeJSON(w, map[string]any{"ret": 0, "typing_ticket": "ticket"})
	case r.URL.Path == "/ilink/bot/sendtyping":
		f.mu.Lock()
		f.typing++
		f.mu.Unlock()
		writeJSON(w, map[string]any{"ret": 0})
	case r.URL.Path == "/ilink/bot/getuploadurl":
		writeJSON(w, map[string]any{"ret": 0, "upload_full_url": f.URL + "/c2c/upload?n=1"})
	case r.URL.Path == "/c2c/upload":
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.uploads++
		param := fmt.Sprintf("up-%d", f.uploads)
		f.cdn[param] = body
		f.mu.Unlock()
		w.Header().Set("X-Encrypted-Param", param)
	case r.URL.Path == "/c2c/download":
		f.mu.Lock()
		data, ok := f.cdn[r.URL.Query().Get("encrypted_query_param")]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	default:
		http.NotFound(w, r)
	}
}

func (f *Fake) getUpdates(w http.ResponseWriter, r *http.Request, token string) {
	var req struct {
		Buf string `json:"get_updates_buf"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	f.polls[token]++
	if f.expireTok[token] {
		f.mu.Unlock()
		writeJSON(w, map[string]any{"ret": -1, "errcode": ilink.ErrCodeSessionExpired})
		return
	}
	msgs := f.queue[token]
	delete(f.queue, token)
	n := f.polls[token]
	f.mu.Unlock()
	if len(msgs) == 0 {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(f.PollHold):
		}
	}
	if msgs == nil {
		msgs = []ilink.Message{}
	}
	writeJSON(w, map[string]any{"ret": 0, "msgs": msgs, "get_updates_buf": fmt.Sprintf("buf-%d", n)})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// ecb is AES-128-ECB with PKCS7 (encrypt) — mirrors the CDN.
func ecb(data, key []byte, encrypt bool) []byte {
	block, _ := aes.NewCipher(key)
	pad := aes.BlockSize - len(data)%aes.BlockSize
	buf := make([]byte, len(data)+pad)
	copy(buf, data)
	for i := len(data); i < len(buf); i++ {
		buf[i] = byte(pad)
	}
	for i := 0; i < len(buf); i += aes.BlockSize {
		block.Encrypt(buf[i:i+aes.BlockSize], buf[i:i+aes.BlockSize])
	}
	return buf
}
