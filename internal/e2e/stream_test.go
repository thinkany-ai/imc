package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/thinkany-ai/imc/internal/api"
	"github.com/thinkany-ai/imc/internal/event"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

func TestEventStreamOrderingAckAndRelease(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir()+"/stream.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	box, err := secret.NewBox(secret.RandomHex(32))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateApp(ctx, &store.App{ID: "app_local", OwnerID: "local", Name: "local"}); err != nil {
		t.Fatal(err)
	}

	token := "imc_local_" + secret.RandomHex(16)
	srv := httptest.NewServer(api.New(st, box, api.Config{
		Version:           "test",
		StaticToken:       token,
		StaticAppID:       "app_local",
		EventClaimTTL:     30 * time.Second,
		EventPollInterval: 30 * time.Millisecond,
	}).Handler())
	defer srv.Close()

	// Queue two events on the same chat (same seq_key) — strict ordering required.
	for _, msgID := range []string{"m1", "m2"} {
		ok, err := event.Queue(ctx, st, "app_local", "acc_1:chat_1", "dedupe:"+msgID, event.Payload{
			Type:    event.MessageReceived,
			Account: event.Account{ID: "acc_1", Channel: "wechat", ExternalID: "bot@im.bot", Owner: "local"},
			Message: &event.Message{
				ID:       msgID,
				ChatID:   "chat_1",
				ChatType: "dm",
				Sender:   event.Sender{ID: "user_1", IsOwner: true},
				Text:     "hello " + msgID,
			},
		})
		if err != nil || !ok {
			t.Fatalf("queue %s: ok=%v err=%v", msgID, ok, err)
		}
	}

	type sseMsg struct {
		id, ev, data string
	}
	readSSE := func(ctx context.Context) (<-chan sseMsg, func()) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/events/stream", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stream status %d", resp.StatusCode)
		}
		ch := make(chan sseMsg, 8)
		go func() {
			defer resp.Body.Close()
			defer close(ch)
			sc := bufio.NewScanner(resp.Body)
			var cur sseMsg
			for sc.Scan() {
				line := sc.Text()
				if line == "" {
					if cur.data != "" {
						ch <- cur
						cur = sseMsg{}
					}
					continue
				}
				if strings.HasPrefix(line, ":") {
					continue
				}
				if v, ok := strings.CutPrefix(line, "id: "); ok {
					cur.id = v
				} else if v, ok := strings.CutPrefix(line, "event: "); ok {
					cur.ev = v
				} else if v, ok := strings.CutPrefix(line, "data: "); ok {
					cur.data = v
				}
			}
		}()
		return ch, func() { _ = resp.Body.Close() }
	}

	// First connection: receives m1, does NOT ack, disconnects.
	c1Ctx, c1Cancel := context.WithCancel(ctx)
	ch1, close1 := readSSE(c1Ctx)
	var first sseMsg
	select {
	case first = <-ch1:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first event")
	}
	var p1 event.Payload
	if err := json.Unmarshal([]byte(first.data), &p1); err != nil {
		t.Fatal(err)
	}
	if p1.Message == nil || p1.Message.ID != "m1" {
		t.Fatalf("expected m1, got %+v", p1.Message)
	}
	// Ensure m2 is NOT delivered while m1 is unacked.
	select {
	case extra := <-ch1:
		t.Fatalf("unexpected second event before ack: %+v", extra)
	case <-time.After(120 * time.Millisecond):
	}
	c1Cancel()
	close1()
	// Wait briefly for server defer ReleaseClaimedEvents.
	time.Sleep(80 * time.Millisecond)

	// Second connection: immediately receives m1 again, acks it, then receives m2.
	c2Ctx, c2Cancel := context.WithCancel(ctx)
	defer c2Cancel()
	ch2, close2 := readSSE(c2Ctx)
	defer close2()

	select {
	case again := <-ch2:
		if again.id != first.id {
			t.Fatalf("expected redelivered %s, got %s", first.id, again.id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for redelivered m1 after disconnect")
	}

	// Nack m1 with 0 delay and confirm it comes back before m2.
	nackReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/events/"+first.id+"/nack",
		bytes.NewBufferString(`{"delayMs":0,"error":"retry"}`))
	nackReq.Header.Set("Authorization", "Bearer "+token)
	nackResp, err := srv.Client().Do(nackReq)
	if err != nil || nackResp.StatusCode != http.StatusOK {
		t.Fatalf("nack failed: err=%v resp=%v", err, nackResp)
	}
	nackResp.Body.Close()

	select {
	case retryMsg := <-ch2:
		if retryMsg.id != first.id {
			t.Fatalf("expected nacked %s, got %s", first.id, retryMsg.id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for nacked m1")
	}

	// Ack m1 -> m2 must arrive next.
	ackReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/events/"+first.id+"/ack", nil)
	ackReq.Header.Set("Authorization", "Bearer "+token)
	ackResp, err := srv.Client().Do(ackReq)
	if err != nil || ackResp.StatusCode != http.StatusOK {
		t.Fatalf("ack failed: err=%v resp=%v", err, ackResp)
	}
	ackResp.Body.Close()

	select {
	case second := <-ch2:
		var p2 event.Payload
		if err := json.Unmarshal([]byte(second.data), &p2); err != nil {
			t.Fatal(err)
		}
		if p2.Message == nil || p2.Message.ID != "m2" {
			t.Fatalf("expected m2, got %+v", p2.Message)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for m2 after acking m1")
	}
}
