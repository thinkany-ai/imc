package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestSidecarHandshakeAuthAndStdinEOFShutdown(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "imc")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}

	dbPath := filepath.Join(dir, "imc.db")
	keyPath := filepath.Join(dir, "imc.key")
	cmd := exec.Command(bin, "sidecar", "--db", dbPath, "--secret-file", keyPath, "--addr", "127.0.0.1:0")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	lineCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			lineCh <- sc.Text()
		}
	}()

	var line string
	select {
	case line = <-lineCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for sidecar handshake")
	}

	var hs struct {
		Port    int    `json:"port"`
		Addr    string `json:"addr"`
		Token   string `json:"token"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(line), &hs); err != nil {
		t.Fatalf("invalid handshake JSON %q: %v", line, err)
	}
	if hs.Port == 0 || hs.Token == "" {
		t.Fatalf("unexpected handshake: %+v", hs)
	}

	// Verify /v1/accounts rejects missing auth and accepts ephemeral token.
	resp, err := http.Get("http://" + hs.Addr + "/v1/accounts")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, "http://"+hs.Addr+"/v1/accounts", nil)
	req.Header.Set("Authorization", "Bearer "+hs.Token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with sidecar token, got %d", resp.StatusCode)
	}

	// Closing stdin must trigger a clean shutdown (zero orphan processes).
	_ = stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("sidecar exited with error after stdin EOF: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sidecar did not shut down after stdin EOF")
	}
}
