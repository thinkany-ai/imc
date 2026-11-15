package ilink

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeILink is iLink and its CDN; the CDN fails the first `fail` uploads.
type fakeILink struct {
	mu      sync.Mutex
	fail    int
	uploads []int // body sizes
	sent    int
}

func (f *fakeILink) server(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/getuploadurl"):
			_, _ = io.WriteString(w, `{"ret":0,"upload_param":"p"}`)
		case r.URL.Path == "/upload":
			f.uploads = append(f.uploads, len(body))
			if len(f.uploads) <= f.fail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("X-Encrypted-Param", "dl")
		case strings.HasSuffix(r.URL.Path, "/sendmessage"):
			f.sent++
			_, _ = io.WriteString(w, `{"ret":0}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}))
}

func fakeClient(srv *httptest.Server) *Client {
	c := New(Credentials{BotToken: "t", BaseURL: srv.URL})
	c.CDNBaseURL = srv.URL
	return c
}

func TestSendMediaRetriesUploadSmallerEachTime(t *testing.T) {
	defer func(d time.Duration) { uploadRetryDelay = d }(uploadRetryDelay)
	uploadRetryDelay = time.Millisecond
	f := &fakeILink{fail: 2}
	srv := f.server(t)
	defer srv.Close()
	data := noisyPNG(t, 2000, 1200)
	if err := fakeClient(srv).SendMedia(context.Background(), "u", "tok", data, "a.png", "image/png"); err != nil {
		t.Fatal(err)
	}
	if len(f.uploads) != 3 || f.sent != 1 {
		t.Fatalf("uploads %v, sent %d", f.uploads, f.sent)
	}
	if !(f.uploads[0] > f.uploads[1] && f.uploads[1] > f.uploads[2]) {
		t.Fatalf("each retry should be smaller: %v", f.uploads)
	}
}

func TestSendMediaGivesUpWithEveryAttemptInTheError(t *testing.T) {
	defer func(d time.Duration) { uploadRetryDelay = d }(uploadRetryDelay)
	uploadRetryDelay = time.Millisecond
	f := &fakeILink{fail: 99}
	srv := f.server(t)
	defer srv.Close()
	err := fakeClient(srv).SendMedia(context.Background(), "u", "tok", []byte("%PDF-1"), "r.pdf", "application/pdf")
	if err == nil || f.sent != 0 || len(f.uploads) != 2 {
		t.Fatalf("err %v, uploads %v, sent %d", err, f.uploads, f.sent)
	}
	if !strings.Contains(err.Error(), "upload 1 (") || !strings.Contains(err.Error(), "upload 2 (") || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("err = %v", err)
	}
}
