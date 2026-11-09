package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/thinkany-ai/imc/internal/api"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

// A hash made by connany's Node code verifies here (same format).
func TestPasswordCompatibleWithConnany(t *testing.T) {
	stored := "scrypt:0123456789abcdef0123456789abcdef:16cbb6364b5e3a57ab1d0d8d1d16adc5dcd56652952c966da8267222e2177a0b94f92db68046f78fe6e6ba1fce75d933154b416ffe2da042fabc3c04e13f1503"
	if !VerifyPassword("correct horse", stored) || VerifyPassword("wrong horse", stored) {
		t.Fatal("connany hash must verify")
	}
	h, err := HashPassword("another secret")
	if err != nil || !VerifyPassword("another secret", h) || VerifyPassword("x", h) {
		t.Fatalf("round trip: %v", err)
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password must be refused")
	}
}

// testDSN: SQLite, or a throwaway Postgres database with IMC_TEST_POSTGRES.
func testDSN(t *testing.T) string {
	admin := os.Getenv("IMC_TEST_POSTGRES")
	if admin == "" {
		return "file:" + filepath.Join(t.TempDir(), "c.db")
	}
	db, err := sql.Open("postgres", admin)
	if err != nil {
		t.Fatal(err)
	}
	name := "imc_console_" + secret.RandomHex(6)
	if _, err := db.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)"); db.Close() })
	u, _ := url.Parse(admin)
	u.Path = "/" + name
	return u.String()
}

type env struct {
	t   *testing.T
	st  *store.Store
	srv *httptest.Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(context.Background(), testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secret.NewBox("k")
	c, err := New(st, box, Config{Version: "test", Docs: "# imc API"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/", api.New(st, box, api.Config{}).Handler())
	c.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	if _, _, err := EnsureAdmin(context.Background(), st, "admin@example.test", "admin-pass-1"); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, st: st, srv: srv}
}

// client is a browser: cookie jar + the page's CSRF token.
type client struct {
	e    *env
	http *http.Client
	csrf string
}

func (e *env) browser() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e: e, http: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

var csrfRe = regexp.MustCompile(`name="csrf-token" content="([^"]*)"`)

func (c *client) get(path string) (int, string) {
	c.e.t.Helper()
	resp, err := c.http.Get(c.e.srv.URL + path)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if m := csrfRe.FindSubmatch(b); m != nil && len(m[1]) > 0 {
		c.csrf = string(m[1])
	}
	if resp.StatusCode == http.StatusFound {
		return resp.StatusCode, resp.Header.Get("Location")
	}
	return resp.StatusCode, string(b)
}

func (c *client) post(path string, body map[string]any, mods ...func(*http.Request)) (int, map[string]any) {
	c.e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", c.e.srv.URL+path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.e.srv.URL)
	req.Header.Set("X-CSRF-Token", c.csrf)
	for _, m := range mods {
		m(req)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (c *client) login(email, password string) {
	c.e.t.Helper()
	if code, out := c.post("/admin/api/login", map[string]any{"email": email, "password": password}); code != 200 {
		c.e.t.Fatalf("login %s: %d %v", email, code, out)
	}
	if code, _ := c.get("/admin"); code != 200 || c.csrf == "" {
		c.e.t.Fatalf("after login: %d", code)
	}
}

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestSignInAndPages(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	if code, loc := c.get("/admin"); code != 302 || loc != "/admin/login" {
		t.Fatalf("anonymous: %d %s", code, loc)
	}
	if code, body := c.get("/admin/login"); code != 200 || !strings.Contains(body, "进入工作台") {
		t.Fatalf("login page: %d", code)
	}
	if code, out := c.post("/admin/api/login", map[string]any{"email": "admin@example.test", "password": "nope-nope"}); code != 401 || errCode(out) != "invalid_login" {
		t.Fatalf("bad password: %d %v", code, out)
	}
	if code, out := c.post("/admin/api/login", map[string]any{"email": "ghost@example.test", "password": "nope-nope"}); code != 401 {
		t.Fatalf("unknown user: %d %v", code, out)
	}
	c.login("admin@example.test", "admin-pass-1")

	// Create an app so every page has content to render.
	code, out := c.post("/admin/api/apps", map[string]any{"name": "WeClaw", "webhook_url": "https://weclaw.example/api/imc"})
	if code != 200 || !strings.HasPrefix(out["api_key"].(string), "imc_") {
		t.Fatalf("create app: %d %v", code, out)
	}
	appID := out["app"].(map[string]any)["id"].(string)
	for _, p := range []string{"/admin", "/admin/apps", "/admin/apps/" + appID, "/admin/bots", "/admin/events", "/admin/activity", "/admin/docs", "/admin/users", "/admin/cluster"} {
		code, body := c.get(p)
		if code != 200 || !strings.Contains(body, "</html>") || strings.Contains(body, "ZgotmplZ") {
			t.Fatalf("%s: %d\n%s", p, code, body[:min(len(body), 400)])
		}
	}
	if _, body := c.get("/admin/apps/" + appID); !strings.Contains(body, "WeClaw") || !strings.Contains(body, "imc_") {
		t.Fatal("app page must show the app and its key prefix")
	}

	// Sign out.
	if code, _ := c.post("/admin/api/logout", map[string]any{}); code != 200 {
		t.Fatal("logout")
	}
	if code, _ := c.get("/admin"); code != 302 {
		t.Fatal("signed out")
	}
}

func TestCSRFAndOrigin(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	c.login("admin@example.test", "admin-pass-1")
	if code, out := c.post("/admin/api/apps", map[string]any{"name": "x"}, func(r *http.Request) { r.Header.Set("X-CSRF-Token", "bad") }); code != 403 || errCode(out) != "invalid_csrf" {
		t.Fatalf("bad csrf: %d %v", code, out)
	}
	if code, out := c.post("/admin/api/apps", map[string]any{"name": "x"}, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }); code != 403 || errCode(out) != "invalid_origin" {
		t.Fatalf("cross origin: %d %v", code, out)
	}
	if code, _ := c.post("/admin/api/apps", map[string]any{"name": "x"}, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }); code != 415 {
		t.Fatalf("non-JSON: %d", code)
	}
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	for i := 0; i < 10; i++ {
		c.post("/admin/api/login", map[string]any{"email": "admin@example.test", "password": "wrong-pass"})
	}
	if code, out := c.post("/admin/api/login", map[string]any{"email": "admin@example.test", "password": "admin-pass-1"}); code != 429 {
		t.Fatalf("11th attempt must be limited: %d %v", code, out)
	}
}

func TestAPIKeysWorkAgainstV1(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	c.login("admin@example.test", "admin-pass-1")
	_, out := c.post("/admin/api/apps", map[string]any{"name": "WorkAny"})
	key1 := out["api_key"].(string)
	appID := out["app"].(map[string]any)["id"].(string)

	v1 := func(key string) int {
		req, _ := http.NewRequest("GET", e.srv.URL+"/v1/app", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if v1(key1) != 200 {
		t.Fatal("first key must work")
	}
	_, out = c.post("/admin/api/apps/"+appID+"/api-keys", map[string]any{"name": "rotation"})
	key2, _ := out["api_key"].(string)
	if v1(key2) != 200 || v1(key1) != 200 {
		t.Fatal("both keys work during rotation")
	}
	if code, out := c.post("/admin/api/apps/"+appID+"/api-keys", map[string]any{}); code != 409 || errCode(out) != "too_many_keys" {
		t.Fatalf("third key: %d %v", code, out)
	}
	keys, _ := e.st.ListAPIKeys(context.Background(), appID)
	var oldID string
	for _, k := range keys {
		if strings.HasPrefix(key1, k.Prefix) {
			oldID = k.ID
		}
	}
	if code, _ := c.post("/admin/api/api-keys/"+oldID+"/revoke", map[string]any{}); code != 200 {
		t.Fatal("revoke")
	}
	if v1(key1) != 401 || v1(key2) != 200 {
		t.Fatal("revoked key must stop, new one keeps working")
	}
	// Disabled app: its keys stop.
	c.post("/admin/api/apps/"+appID+"/status", map[string]any{"enabled": false})
	if v1(key2) != 403 {
		t.Fatal("disabled app must refuse")
	}
	// Webhook secret: reveal, rotate.
	_, out = c.post("/admin/api/apps/"+appID+"/webhook-secret/reveal", map[string]any{})
	s1, _ := out["secret"].(string)
	_, out = c.post("/admin/api/apps/"+appID+"/webhook-secret/rotate", map[string]any{})
	s2, _ := out["secret"].(string)
	if !strings.HasPrefix(s1, "whsec_") || !strings.HasPrefix(s2, "whsec_") || s1 == s2 {
		t.Fatalf("secrets: %q %q", s1, s2)
	}
	// Delete: the remaining key stops.
	if code, _ := c.post("/admin/api/apps/"+appID+"/delete", map[string]any{}); code != 200 || v1(key2) != 401 {
		t.Fatal("deleted app's keys must stop")
	}
}

func TestUsersAndIsolation(t *testing.T) {
	e := newEnv(t)
	admin := e.browser()
	admin.login("admin@example.test", "admin-pass-1")

	// Signup is closed by default.
	anon := e.browser()
	if code, _ := anon.get("/admin/signup"); code != 302 {
		t.Fatal("signup page must redirect while closed")
	}
	if code, out := anon.post("/admin/api/signup", map[string]any{"email": "a@example.test", "password": "member-pass", "confirm_password": "member-pass"}); code != 403 {
		t.Fatalf("closed signup: %d %v", code, out)
	}
	admin.post("/admin/api/settings/signup", map[string]any{"enabled": true})
	if code, out := anon.post("/admin/api/signup", map[string]any{"email": "a@example.test", "password": "member-pass", "confirm_password": "member-pass"}); code != 200 {
		t.Fatalf("open signup: %d %v", code, out)
	}
	alice := anon
	alice.get("/admin")
	if code, loc := alice.get("/admin/users"); code != 302 || loc != "/admin" {
		t.Fatalf("member on users page: %d %s", code, loc)
	}
	if code, _ := alice.post("/admin/api/users", map[string]any{"email": "x@example.test", "password": "xxxxxxxx"}); code != 403 {
		t.Fatal("member can't add users")
	}
	_, out := alice.post("/admin/api/apps", map[string]any{"name": "Alice app"})
	aliceApp := out["app"].(map[string]any)["id"].(string)

	// Admin adds bob; bob can't see or touch alice's app.
	if code, out := admin.post("/admin/api/users", map[string]any{"email": "bob@example.test", "password": "bob-pass-1", "role": "member"}); code != 200 {
		t.Fatalf("add bob: %d %v", code, out)
	}
	bob := e.browser()
	bob.login("bob@example.test", "bob-pass-1")
	if code, loc := bob.get("/admin/apps/" + aliceApp); code != 302 || loc != "/admin/apps" {
		t.Fatalf("bob views alice's app: %d %s", code, loc)
	}
	for _, p := range []string{"/delete", "/api-keys", "/webhook-secret/reveal", "/status"} {
		if code, _ := bob.post("/admin/api/apps/"+aliceApp+p, map[string]any{"enabled": false}); code != 404 {
			t.Fatalf("bob %s on alice's app: %d", p, code)
		}
	}
	if _, body := bob.get("/admin/apps"); strings.Contains(body, "Alice app") {
		t.Fatal("bob must not list alice's app")
	}

	// The last administrator can't be demoted or removed.
	users, _ := e.st.ListUsers(context.Background())
	var adminID, aliceID string
	for _, u := range users {
		switch u.Email {
		case "admin@example.test":
			adminID = u.ID
		case "a@example.test":
			aliceID = u.ID
		}
	}
	if code, _ := admin.post("/admin/api/users/"+adminID+"/role", map[string]any{"role": "member"}); code != 400 {
		t.Fatal("own role")
	}
	admin.post("/admin/api/users/"+aliceID+"/role", map[string]any{"role": "admin"})
	if code, out := admin.post("/admin/api/users/"+aliceID+"/role", map[string]any{"role": "member"}); code != 200 {
		t.Fatalf("demote alice (two admins): %d %v", code, out)
	}
	// Deleting alice deletes her app.
	if code, _ := admin.post("/admin/api/users/"+aliceID+"/delete", map[string]any{}); code != 200 {
		t.Fatal("delete alice")
	}
	if _, err := e.st.GetApp(context.Background(), aliceApp); err == nil {
		t.Fatal("alice's app must be gone")
	}
	// Reset bob's password: his session ends.
	admin.post("/admin/api/users/"+bobID(e)+"/password", map[string]any{"password": "bob-pass-2"})
	if code, _ := bob.get("/admin"); code != 302 {
		t.Fatal("bob must be signed out after a reset")
	}
}

func bobID(e *env) string {
	u, _ := e.st.UserByEmail(context.Background(), "bob@example.test")
	return u.ID
}

func TestWebhookTestRefusesPrivateAddresses(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	c.login("admin@example.test", "admin-pass-1")
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer hook.Close()
	_, out := c.post("/admin/api/apps", map[string]any{"name": "local", "webhook_url": hook.URL})
	appID := out["app"].(map[string]any)["id"].(string)
	_, out = c.post("/admin/api/apps/"+appID+"/webhook-test", map[string]any{})
	ping, _ := out["ping"].(map[string]any)
	if ping["ok"] == true || !strings.Contains(ping["error"].(string), "not public") {
		t.Fatalf("private webhook must be refused: %v", out)
	}
}
