package ilink

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Attachments go through iLink's CDN, AES-128-ECB encrypted:
//   send: getuploadurl → POST ciphertext to the CDN → X-Encrypted-Param
//         becomes media.encrypt_query_param in the sendmessage item;
//   receive: GET the CDN object by encrypt_query_param, decrypt with the
//         item's aes_key (wire format base64(hex(raw key))).

// uploadRetryDelay is the pause before another CDN upload attempt.
var uploadRetryDelay = 1500 * time.Millisecond

// MaxDownloadBytes caps one inbound attachment.
const MaxDownloadBytes = 25 << 20

// SendMedia uploads data and sends it as an image, video or file bubble
// (picked from contentType, else the filename's extension).
func (c *Client) SendMedia(ctx context.Context, toUserID, contextToken string, data []byte, filename, contentType string) error {
	if len(data) == 0 {
		return errors.New("ilink: empty attachment")
	}
	cdnType, itemType := classify(filename, contentType)
	ctx, cancel := context.WithTimeout(ctx, mediaTimeout)
	defer cancel()
	// The CDN upload fails now and then (HTTP 500), more often the bigger
	// the file. Try again after a moment; an image smaller each time.
	attempts := 2
	if itemType == ItemImage {
		attempts = len(shrinkSteps)
	}
	original, name := data, filename
	var up *uploaded
	var errs []error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-time.After(uploadRetryDelay):
			case <-ctx.Done():
				return errors.Join(append(errs, ctx.Err())...)
			}
		}
		if itemType == ItemImage {
			data, filename = shrinkImageTo(original, name, shrinkSteps[i])
		}
		var err error
		if up, err = c.upload(ctx, toUserID, data, cdnType); err == nil {
			break
		}
		errs = append(errs, fmt.Errorf("upload %d (%d bytes): %w", i+1, len(data), err))
		if ctx.Err() != nil {
			break
		}
	}
	if up == nil {
		return errors.Join(errs...)
	}
	media := &MediaInfo{
		EncryptQueryParam: up.downloadParam,
		AESKey:            base64.StdEncoding.EncodeToString([]byte(up.aesKeyHex)),
		EncryptType:       cdnEncryptAES,
	}
	var item Item
	switch itemType {
	case ItemImage:
		item = Item{Type: ItemImage, ImageItem: &ImageItem{Media: media, MidSize: up.cipherSize}}
	case ItemVideo:
		item = Item{Type: ItemVideo, VideoItem: &VideoItem{Media: media, VideoSize: up.cipherSize}}
	default:
		if filename == "" {
			filename = "file"
		}
		item = Item{Type: ItemFile, FileItem: &FileItem{Media: media, FileName: filename, Len: strconv.Itoa(len(data))}}
	}
	return c.sendItem(ctx, toUserID, contextToken, item)
}

// Download fetches and decrypts an inbound attachment.
func (c *Client) Download(ctx context.Context, m *MediaInfo) ([]byte, error) {
	if m == nil || m.EncryptQueryParam == "" {
		return nil, errors.New("ilink: no media reference")
	}
	u := fmt.Sprintf("%s/download?encrypted_query_param=%s", strings.TrimRight(c.CDNBaseURL, "/"), url.QueryEscape(m.EncryptQueryParam))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ilink cdn: HTTP %d", resp.StatusCode)
	}
	ciphertext, err := io.ReadAll(io.LimitReader(resp.Body, MaxDownloadBytes+aes.BlockSize+1))
	if err != nil {
		return nil, err
	}
	if len(ciphertext) > MaxDownloadBytes+aes.BlockSize {
		return nil, fmt.Errorf("ilink cdn: attachment over %d bytes", MaxDownloadBytes)
	}
	keyHex, err := base64.StdEncoding.DecodeString(m.AESKey)
	if err != nil {
		return nil, fmt.Errorf("ilink: aes key base64: %w", err)
	}
	key, err := hex.DecodeString(string(keyHex))
	if err != nil {
		// Some items carry the raw 16-byte key base64'd directly.
		if len(keyHex) == 16 {
			key = keyHex
		} else {
			return nil, fmt.Errorf("ilink: aes key hex: %w", err)
		}
	}
	return decryptECB(ciphertext, key)
}

type uploaded struct {
	downloadParam string
	aesKeyHex     string
	cipherSize    int
}

func (c *Client) upload(ctx context.Context, toUserID string, data []byte, mediaType int) (*uploaded, error) {
	filekey, aeskey := make([]byte, 16), make([]byte, 16)
	if _, err := rand.Read(filekey); err != nil {
		return nil, err
	}
	if _, err := rand.Read(aeskey); err != nil {
		return nil, err
	}
	filekeyHex, aeskeyHex := hex.EncodeToString(filekey), hex.EncodeToString(aeskey)
	sum := md5.Sum(data)
	cipherSize := paddedSize(len(data))
	var up struct {
		Ret           int    `json:"ret"`
		ErrMsg        string `json:"errmsg,omitempty"`
		UploadParam   string `json:"upload_param"`
		UploadFullURL string `json:"upload_full_url,omitempty"`
	}
	if err := c.post(ctx, "/ilink/bot/getuploadurl", map[string]any{
		"filekey": filekeyHex, "media_type": mediaType, "to_user_id": toUserID,
		"rawsize": len(data), "rawfilemd5": hex.EncodeToString(sum[:]), "filesize": cipherSize,
		"no_need_thumb": true, "aeskey": aeskeyHex, "base_info": BaseInfo{},
	}, &up); err != nil {
		return nil, fmt.Errorf("ilink getuploadurl: %w", err)
	}
	if up.Ret != 0 {
		return nil, fmt.Errorf("ilink getuploadurl: ret=%d errmsg=%s", up.Ret, up.ErrMsg)
	}
	encrypted, err := encryptECB(data, aeskey)
	if err != nil {
		return nil, err
	}
	cdnURL := strings.TrimSpace(up.UploadFullURL)
	if cdnURL == "" {
		if up.UploadParam == "" {
			return nil, errors.New("ilink getuploadurl: no upload URL")
		}
		cdnURL = fmt.Sprintf("%s/upload?encrypted_query_param=%s&filekey=%s",
			strings.TrimRight(c.CDNBaseURL, "/"), url.QueryEscape(up.UploadParam), url.QueryEscape(filekeyHex))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cdnURL, bytes.NewReader(encrypted))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ilink cdn upload: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("ilink cdn upload: HTTP %d: %s", resp.StatusCode, body)
	}
	param := resp.Header.Get("X-Encrypted-Param")
	if param == "" {
		return nil, errors.New("ilink cdn upload: missing X-Encrypted-Param")
	}
	return &uploaded{downloadParam: param, aesKeyHex: aeskeyHex, cipherSize: cipherSize}, nil
}

func classify(filename, contentType string) (cdnType, itemType int) {
	ct := strings.ToLower(contentType)
	if ct == "" {
		ct = strings.ToLower(mime.TypeByExtension(filepath.Ext(filename)))
	}
	ext := strings.ToLower(filepath.Ext(filename))
	switch {
	case strings.HasPrefix(ct, "image/") || ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp" || ext == ".bmp":
		return cdnMediaImage, ItemImage
	case strings.HasPrefix(ct, "video/") || ext == ".mp4" || ext == ".mov" || ext == ".webm" || ext == ".mkv" || ext == ".avi":
		return cdnMediaVideo, ItemVideo
	}
	return cdnMediaFile, ItemFile
}

func paddedSize(n int) int { return (n/aes.BlockSize + 1) * aes.BlockSize }

func encryptECB(plaintext, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	pad := aes.BlockSize - len(plaintext)%aes.BlockSize
	buf := make([]byte, len(plaintext)+pad)
	copy(buf, plaintext)
	for i := len(plaintext); i < len(buf); i++ {
		buf[i] = byte(pad)
	}
	for i := 0; i < len(buf); i += aes.BlockSize {
		block.Encrypt(buf[i:i+aes.BlockSize], buf[i:i+aes.BlockSize])
	}
	return buf, nil
}

func decryptECB(ciphertext, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("ilink: ciphertext not block-aligned")
	}
	out := make([]byte, len(ciphertext))
	for i := 0; i < len(ciphertext); i += aes.BlockSize {
		block.Decrypt(out[i:i+aes.BlockSize], ciphertext[i:i+aes.BlockSize])
	}
	if len(out) == 0 {
		return out, nil
	}
	pad := int(out[len(out)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(out) {
		return out, nil
	}
	return out[:len(out)-pad], nil
}
