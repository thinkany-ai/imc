// Package ilink is a client for WeChat's iLink bot protocol: QR login, the
// getupdates long poll, text / media sends, the typing indicator, and the
// AES-128-ECB CDN used for attachments. Stateless: callers keep the sync
// cursor and per-chat context tokens (imc keeps them in its database so
// any pod can poll or reply). Ported from fastclaw internal/channels/wechat.go.
package ilink

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Protocol constants.
const (
	DefaultBaseURL    = "https://ilinkai.weixin.qq.com"
	DefaultCDNBaseURL = "https://novac2c.cdn.weixin.qq.com/c2c"

	// ErrCodeSessionExpired: the sync cursor was rotated (reset it and poll
	// again) — or, if it was already empty, possibly the token is dead.
	ErrCodeSessionExpired = -14

	MsgTypeUser = 1
	MsgTypeBot  = 2

	MsgStateFinish = 2

	ItemText  = 1
	ItemImage = 2
	ItemVoice = 3
	ItemFile  = 4
	ItemVideo = 5

	cdnMediaImage = 1
	cdnMediaVideo = 2
	cdnMediaFile  = 3
	cdnEncryptAES = 1

	typingOn = 1

	LongPollTimeout = 35 * time.Second
	sendTimeout     = 15 * time.Second
	typingTimeout   = 8 * time.Second
	mediaTimeout    = 90 * time.Second
)

// Credentials are what a confirmed QR scan hands back.
type Credentials struct {
	BotToken string `json:"botToken"`
	BotID    string `json:"botId"` // ilink_bot_id — the account's stable id
	BaseURL  string `json:"baseUrl"`
	UserID   string `json:"userId"` // ilink_user_id of the scanner
}

// Client talks to iLink as one bot.
type Client struct {
	Creds      Credentials
	CDNBaseURL string
	HTTP       *http.Client
	uin        string
}

// New returns a client for creds.
func New(creds Credentials) *Client {
	if creds.BaseURL == "" {
		creds.BaseURL = DefaultBaseURL
	}
	return &Client{Creds: creds, CDNBaseURL: DefaultCDNBaseURL, HTTP: &http.Client{}, uin: generateUIN()}
}

// --- Wire types ---

type BaseInfo struct {
	ChannelVersion string `json:"channel_version,omitempty"`
}

type UpdatesResponse struct {
	Ret           int       `json:"ret"`
	ErrCode       int       `json:"errcode,omitempty"`
	ErrMsg        string    `json:"errmsg,omitempty"`
	Msgs          []Message `json:"msgs"`
	GetUpdatesBuf string    `json:"get_updates_buf"`
}

type Message struct {
	Seq          int    `json:"seq,omitempty"`
	MessageID    int64  `json:"message_id,omitempty"`
	FromUserID   string `json:"from_user_id"`
	ToUserID     string `json:"to_user_id"`
	MessageType  int    `json:"message_type"`
	MessageState int    `json:"message_state"`
	ItemList     []Item `json:"item_list"`
	ContextToken string `json:"context_token"`
}

type Item struct {
	Type      int        `json:"type"`
	TextItem  *TextItem  `json:"text_item,omitempty"`
	ImageItem *ImageItem `json:"image_item,omitempty"`
	VoiceItem *VoiceItem `json:"voice_item,omitempty"`
	VideoItem *VideoItem `json:"video_item,omitempty"`
	FileItem  *FileItem  `json:"file_item,omitempty"`
}

type TextItem struct {
	Text string `json:"text"`
}

type ImageItem struct {
	URL     string     `json:"url,omitempty"`
	Media   *MediaInfo `json:"media,omitempty"`
	MidSize int        `json:"mid_size,omitempty"`
}

type VoiceItem struct {
	Text     string `json:"text,omitempty"`     // speech-to-text transcription
	Playtime int    `json:"playtime,omitempty"` // ms
}

type VideoItem struct {
	Media     *MediaInfo `json:"media,omitempty"`
	VideoSize int        `json:"video_size,omitempty"`
}

type FileItem struct {
	Media    *MediaInfo `json:"media,omitempty"`
	FileName string     `json:"file_name,omitempty"`
	Len      string     `json:"len,omitempty"`
}

// MediaInfo references an AES-128-ECB encrypted CDN object.
type MediaInfo struct {
	EncryptQueryParam string `json:"encrypt_query_param"`
	AESKey            string `json:"aes_key"` // base64(hex(raw key))
	EncryptType       int    `json:"encrypt_type"`
}

type sendRequest struct {
	Msg      sendMsg  `json:"msg"`
	BaseInfo BaseInfo `json:"base_info"`
}

type sendMsg struct {
	FromUserID   string `json:"from_user_id"`
	ToUserID     string `json:"to_user_id"`
	ClientID     string `json:"client_id"`
	MessageType  int    `json:"message_type"`
	MessageState int    `json:"message_state"`
	ItemList     []Item `json:"item_list"`
	ContextToken string `json:"context_token,omitempty"`
}

type retResponse struct {
	Ret    int    `json:"ret"`
	ErrMsg string `json:"errmsg,omitempty"`
}

// --- Long poll ---

// GetUpdates long-polls for new messages after cursor (≈35s server hold).
func (c *Client) GetUpdates(ctx context.Context, cursor string) (*UpdatesResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, LongPollTimeout+5*time.Second)
	defer cancel()
	var resp UpdatesResponse
	err := c.post(ctx, "/ilink/bot/getupdates", map[string]any{
		"get_updates_buf": cursor,
		"base_info":       BaseInfo{ChannelVersion: "1.0.0"},
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// --- Sending ---

// SendText sends one plain-text bubble to toUserID. contextToken is the
// latest one seen from that user ("" is accepted).
func (c *Client) SendText(ctx context.Context, toUserID, contextToken, text string) error {
	return c.sendItem(ctx, toUserID, contextToken, Item{Type: ItemText, TextItem: &TextItem{Text: text}})
}

func (c *Client) sendItem(ctx context.Context, toUserID, contextToken string, item Item) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	var resp retResponse
	err := c.post(ctx, "/ilink/bot/sendmessage", sendRequest{Msg: sendMsg{
		FromUserID:   c.Creds.BotID,
		ToUserID:     toUserID,
		ClientID:     newClientID(),
		MessageType:  MsgTypeBot,
		MessageState: MsgStateFinish,
		ItemList:     []Item{item},
		ContextToken: contextToken,
	}}, &resp)
	if err != nil {
		return fmt.Errorf("ilink sendmessage: %w", err)
	}
	if resp.Ret != 0 {
		return fmt.Errorf("ilink sendmessage: ret=%d errmsg=%s", resp.Ret, resp.ErrMsg)
	}
	return nil
}

// SendTyping shows "对方正在输入…" to toUserID (getconfig → sendtyping).
// Accounts without a typing ticket silently skip it.
func (c *Client) SendTyping(ctx context.Context, toUserID, contextToken string) error {
	ctx, cancel := context.WithTimeout(ctx, typingTimeout)
	defer cancel()
	var cfg struct {
		Ret          int    `json:"ret"`
		ErrMsg       string `json:"errmsg,omitempty"`
		TypingTicket string `json:"typing_ticket,omitempty"`
	}
	if err := c.post(ctx, "/ilink/bot/getconfig", map[string]any{
		"ilink_user_id": toUserID, "context_token": contextToken, "base_info": BaseInfo{},
	}, &cfg); err != nil {
		return fmt.Errorf("ilink getconfig: %w", err)
	}
	if cfg.Ret != 0 {
		return fmt.Errorf("ilink getconfig: ret=%d errmsg=%s", cfg.Ret, cfg.ErrMsg)
	}
	if cfg.TypingTicket == "" {
		return nil
	}
	var resp retResponse
	if err := c.post(ctx, "/ilink/bot/sendtyping", map[string]any{
		"ilink_user_id": toUserID, "typing_ticket": cfg.TypingTicket, "status": typingOn, "base_info": BaseInfo{},
	}, &resp); err != nil {
		return fmt.Errorf("ilink sendtyping: %w", err)
	}
	if resp.Ret != 0 {
		return fmt.Errorf("ilink sendtyping: ret=%d errmsg=%s", resp.Ret, resp.ErrMsg)
	}
	return nil
}

// --- HTTP plumbing ---

func (c *Client) post(ctx context.Context, path string, body, result any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.Creds.BaseURL, "/")+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("AuthorizationType", "ilink_bot_token")
	req.Header.Set("Authorization", "Bearer "+c.Creds.BotToken)
	req.Header.Set("X-WECHAT-UIN", c.uin)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	return json.Unmarshal(raw, result)
}

// generateUIN is the randomized X-WECHAT-UIN header iLink wants ("anything
// stable-ish per process").
func generateUIN() string {
	var n uint32
	_ = binary.Read(rand.Reader, binary.LittleEndian, &n)
	return base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%d", n)))
}

func newClientID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// --- QR login ---

// QRCode is a fresh login QR: QRCode is both the polling key and the QR
// payload; QRCodeImg is iLink's pre-rendered image (base64 PNG or URL).
type QRCode struct {
	QRCode    string `json:"qrcode"`
	QRCodeImg string `json:"qrcode_img_content"`
}

// QR login statuses.
const (
	QRWait      = "wait"
	QRScanned   = "scaned" // (sic) iLink's spelling
	QRConfirmed = "confirmed"
	QRExpired   = "expired"
)

// QRStatus is one poll of a QR login; on QRConfirmed it carries the bot's
// credentials.
type QRStatus struct {
	Status   string `json:"status"`
	BotToken string `json:"bot_token"`
	BotID    string `json:"ilink_bot_id"`
	BaseURL  string `json:"baseurl"`
	UserID   string `json:"ilink_user_id"`
}

// Credentials returns the confirmed scan's credentials.
func (s *QRStatus) Credentials() Credentials {
	return Credentials{BotToken: s.BotToken, BotID: s.BotID, BaseURL: s.BaseURL, UserID: s.UserID}
}

// FetchQRCode asks iLink for a new login QR code.
func FetchQRCode(ctx context.Context, baseURL string) (*QRCode, error) {
	var out QRCode
	if err := getJSON(ctx, 10*time.Second, strings.TrimRight(orDefault(baseURL), "/")+"/ilink/bot/get_bot_qrcode?bot_type=3", &out); err != nil {
		return nil, fmt.Errorf("ilink qrcode: %w", err)
	}
	if out.QRCode == "" {
		return nil, errors.New("ilink qrcode: empty qrcode")
	}
	return &out, nil
}

// PollQRStatus does one round-trip on a login QR (iLink may hold it up to
// ~40s while nothing changes; pass a shorter ctx to bound it).
func PollQRStatus(ctx context.Context, baseURL, qrcode string) (*QRStatus, error) {
	var out QRStatus
	u := strings.TrimRight(orDefault(baseURL), "/") + "/ilink/bot/get_qrcode_status?qrcode=" + url.QueryEscape(qrcode)
	if err := getJSON(ctx, 45*time.Second, u, &out); err != nil {
		return nil, fmt.Errorf("ilink qrcode status: %w", err)
	}
	return &out, nil
}

func orDefault(baseURL string) string {
	if baseURL == "" {
		return DefaultBaseURL
	}
	return baseURL
}

func getJSON(ctx context.Context, timeout time.Duration, u string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	return json.Unmarshal(raw, out)
}

// --- Text ---

// StripMarkdown is a best-effort plain-text pass: WeChat renders text
// literally, so `**bold**` / `### title` / backticks would show raw. URLs are
// left alone (a token in a link may well contain "__"), and so are markdown
// links: WeChat shows `[text](url)` as a tappable "text".
func StripMarkdown(text string) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		for _, p := range []string{"### ", "## ", "# "} {
			if strings.HasPrefix(l, p) {
				lines[i] = strings.TrimPrefix(l, p)
				break
			}
		}
	}
	out := strings.Join(lines, "\n")
	// Set URLs aside so the marker removal can't touch them.
	var urls []string
	out = urlPattern.ReplaceAllStringFunc(out, func(u string) string {
		urls = append(urls, u)
		return fmt.Sprintf("\x00%d\x00", len(urls)-1)
	})
	for _, m := range []string{"```", "**", "__", "`"} {
		out = strings.ReplaceAll(out, m, "")
	}
	if len(urls) > 0 {
		out = urlPlaceholder.ReplaceAllStringFunc(out, func(p string) string {
			var i int
			fmt.Sscanf(p, "\x00%d\x00", &i)
			if i >= 0 && i < len(urls) {
				return urls[i]
			}
			return p
		})
	}
	return out
}

var (
	// A URL ends at whitespace, a parenthesis (markdown link), a markdown
	// marker (`**url**`, `` `url` ``) or a CJK punctuation mark.
	urlPattern     = regexp.MustCompile("https?://[^\\s()<>`*\\x00，。、；！？）】」]+")
	urlPlaceholder = regexp.MustCompile("\x00[0-9]+\x00")
)
