// Package telegram is a small Telegram Bot API client: long-polled updates,
// text, chat actions, file upload and download. Only what imc needs.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the public Bot API.
const DefaultBaseURL = "https://api.telegram.org"

// MaxDownload is the Bot API's limit for getFile downloads.
const MaxDownload = 20 << 20

// Credentials are what imc stores for a Telegram bot.
type Credentials struct {
	BotToken string `json:"botToken"`
	Username string `json:"username,omitempty"`
}

// Client talks to one bot.
type Client struct {
	Token   string
	BaseURL string
	HTTP    *http.Client
}

// New returns a client for token; baseURL "" means the public Bot API.
func New(token, baseURL string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		Token:   token,
		BaseURL: strings.TrimRight(baseURL, "/"),
		// Long polls hold up to PollTimeout; leave room for the answer.
		HTTP: &http.Client{Timeout: 90 * time.Second},
	}
}

// Error is a Bot API error reply.
type Error struct {
	Code        int
	Description string
	RetryAfter  int // seconds, on 429
}

func (e *Error) Error() string {
	return fmt.Sprintf("telegram: %d %s", e.Code, e.Description)
}

// IsUnauthorized reports a revoked or wrong bot token.
func IsUnauthorized(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Code == 401 || e.Code == 404)
}

// IsParseError reports a message the API refused to parse (bad HTML).
func IsParseError(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == 400 &&
		strings.Contains(strings.ToLower(e.Description), "parse")
}

type envelope struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// User is a Telegram user or bot.
type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

// Name is the display name.
func (u *User) Name() string {
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}

// Chat is where a message was sent.
type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"` // private | group | supergroup | channel
}

// PhotoSize is one size of a photo.
type PhotoSize struct {
	FileID   string `json:"file_id"`
	FileSize int64  `json:"file_size"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

// File is a document, video, voice or audio attachment.
type File struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
	FileSize int64  `json:"file_size"`
}

// Message is an inbound message.
type Message struct {
	MessageID int64       `json:"message_id"`
	From      *User       `json:"from"`
	Chat      Chat        `json:"chat"`
	Date      int64       `json:"date"`
	Text      string      `json:"text"`
	Caption   string      `json:"caption"`
	Photo     []PhotoSize `json:"photo"`
	Document  *File       `json:"document"`
	Video     *File       `json:"video"`
	Voice     *File       `json:"voice"`
	Audio     *File       `json:"audio"`
}

// Update is one getUpdates entry.
type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message"`
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.methodURL(method), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, out)
}

func (c *Client) methodURL(method string) string {
	return c.BaseURL + "/bot" + c.Token + "/" + method
}

func (c *Client) do(req *http.Request, out any) error {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return scrub(err, c.Token)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return scrub(err, c.Token)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("telegram: http %d: bad reply", resp.StatusCode)
	}
	if !env.OK {
		return &Error{Code: env.ErrorCode, Description: env.Description, RetryAfter: env.Parameters.RetryAfter}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(env.Result, out)
}

// scrub removes the bot token from transport errors (they quote the URL).
func scrub(err error, token string) error {
	if token == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), token, "<token>"))
}

// GetMe checks the token and returns the bot.
func (c *Client) GetMe(ctx context.Context) (*User, error) {
	var u User
	if err := c.call(ctx, "getMe", struct{}{}, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// DeleteWebhook turns off a webhook so getUpdates works. Pending updates
// are kept.
func (c *Client) DeleteWebhook(ctx context.Context) error {
	return c.call(ctx, "deleteWebhook", map[string]any{"drop_pending_updates": false}, nil)
}

// GetUpdates long-polls for updates after offset (the next update id).
func (c *Client) GetUpdates(ctx context.Context, offset int64, timeout time.Duration) ([]Update, error) {
	var out []Update
	err := c.call(ctx, "getUpdates", map[string]any{
		"offset":          offset,
		"timeout":         int(timeout.Seconds()),
		"allowed_updates": []string{"message"},
	}, &out)
	return out, err
}

// SendText sends one message. parseMode is "" (plain) or "HTML".
func (c *Client) SendText(ctx context.Context, chatID, text, parseMode string) error {
	p := map[string]any{
		"chat_id":              chatID,
		"text":                 text,
		"link_preview_options": map[string]any{"is_disabled": true},
	}
	if parseMode != "" {
		p["parse_mode"] = parseMode
	}
	return c.call(ctx, "sendMessage", p, nil)
}

// SendTyping shows "typing…" for about five seconds.
func (c *Client) SendTyping(ctx context.Context, chatID string) error {
	return c.call(ctx, "sendChatAction", map[string]any{"chat_id": chatID, "action": "typing"}, nil)
}

// SendMedia uploads a file as a photo, video or document, picked from the
// content type or the extension. Photos over the 10 MB photo limit go as
// documents.
func (c *Client) SendMedia(ctx context.Context, chatID string, data []byte, filename, contentType string) error {
	method, field := "sendDocument", "document"
	switch kind(filename, contentType) {
	case "image":
		if len(data) <= 10<<20 && !strings.Contains(contentType, "gif") {
			method, field = "sendPhoto", "photo"
		}
	case "video":
		method, field = "sendVideo", "video"
	}
	if filename == "" {
		filename = field + extFor(contentType)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("chat_id", chatID)
	fw, err := mw.CreateFormFile(field, filename)
	if err != nil {
		return err
	}
	if _, err := fw.Write(data); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.methodURL(method), &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return c.do(req, nil)
}

// Download fetches an attachment by file id (≤ MaxDownload).
func (c *Client) Download(ctx context.Context, fileID string) ([]byte, string, error) {
	var f struct {
		FilePath string `json:"file_path"`
		FileSize int64  `json:"file_size"`
	}
	if err := c.call(ctx, "getFile", map[string]any{"file_id": fileID}, &f); err != nil {
		return nil, "", err
	}
	if f.FilePath == "" {
		return nil, "", errors.New("telegram: file has no path (too big?)")
	}
	if f.FileSize > MaxDownload {
		return nil, "", errors.New("telegram: file too big")
	}
	u := c.BaseURL + "/file/bot" + c.Token + "/" + (&url.URL{Path: f.FilePath}).EscapedPath()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, "", scrub(err, c.Token)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("telegram: download http %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxDownload+1))
	if err != nil {
		return nil, "", scrub(err, c.Token)
	}
	if len(data) > MaxDownload {
		return nil, "", errors.New("telegram: file too big")
	}
	return data, path.Base(f.FilePath), nil
}

// ChatID formats a chat id for the API and for events.
func ChatID(id int64) string { return strconv.FormatInt(id, 10) }

func kind(filename, contentType string) string {
	ct := strings.ToLower(contentType)
	switch {
	case strings.HasPrefix(ct, "image/"):
		return "image"
	case strings.HasPrefix(ct, "video/"):
		return "video"
	}
	switch strings.ToLower(path.Ext(filename)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return "image"
	case ".mp4", ".mov", ".webm":
		return "video"
	}
	return "file"
}

func extFor(contentType string) string {
	switch strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0])) {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "video/mp4":
		return ".mp4"
	case "application/pdf":
		return ".pdf"
	}
	return ""
}
