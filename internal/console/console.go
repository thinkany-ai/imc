// Package console is imc's web console at /admin: console users sign in,
// create apps, manage their API keys and webhooks, and watch their bots and
// events. Administrators also manage users, signup, and see the cluster.
// Modeled on connany's console (same look, same request conventions).
package console

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/thinkany-ai/imc/internal/safehttp"
	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

//go:embed assets templates
var files embed.FS

// Config tunes the console.
type Config struct {
	// PublicURL is the console's public origin (https://imc.example.com).
	// State-changing requests must come from it; https makes cookies Secure.
	// Empty: the request's own host is accepted (local development).
	PublicURL            string
	Version              string
	AllowPrivateWebhooks bool
	// Docs is the API reference shown at /admin/docs (markdown).
	Docs string
}

// Console serves /admin.
type Console struct {
	st    *store.Store
	box   *secret.Box
	cfg   Config
	pages map[string]*template.Template
	ping  *http.Client
}

// New parses the templates.
func New(st *store.Store, box *secret.Box, cfg Config) (*Console, error) {
	c := &Console{st: st, box: box, cfg: cfg, pages: map[string]*template.Template{},
		ping: safehttp.Client(10*time.Second, cfg.AllowPrivateWebhooks)}
	base, err := template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html")
	if err != nil {
		return nil, err
	}
	names, _ := fs.Glob(files, "templates/*.html")
	for _, n := range names {
		name := strings.TrimSuffix(strings.TrimPrefix(n, "templates/"), ".html")
		if name == "layout" {
			continue
		}
		t, err := template.Must(base.Clone()).ParseFS(files, n)
		if err != nil {
			return nil, err
		}
		c.pages[name] = t
	}
	return c, nil
}

const cookieName = "imc_admin"

type ctxKey struct{}

type session struct {
	user  *store.User
	token string
}

// Register mounts the console on mux.
func (c *Console) Register(mux *http.ServeMux) {
	assets, _ := fs.Sub(files, "assets")
	static := http.StripPrefix("/admin/assets/", http.FileServer(http.FS(assets)))
	mux.Handle("GET /admin/assets/", c.secure(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=300")
		static.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /favicon.svg", func(w http.ResponseWriter, r *http.Request) {
		b, _ := files.ReadFile("assets/favicon.svg")
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(b)
	})

	mux.Handle("GET /admin/login", c.secure(c.loginPage))
	mux.Handle("GET /admin/signup", c.secure(c.signupPage))
	mux.Handle("POST /admin/api/login", c.secure(c.publicAPI(c.apiLogin)))
	mux.Handle("POST /admin/api/signup", c.secure(c.publicAPI(c.apiSignup)))

	page := func(pattern string, h func(http.ResponseWriter, *http.Request, *session), adminOnly bool) {
		mux.Handle("GET "+pattern, c.secure(c.withPage(h, adminOnly)))
	}
	page("/admin", c.overview, false)
	page("/admin/{$}", c.overview, false)
	page("/admin/apps", c.appsPage, false)
	page("/admin/apps/{id}", c.appPage, false)
	page("/admin/bots", c.botsPage, false)
	page("/admin/events", c.eventsPage, false)
	page("/admin/activity", c.activityPage, false)
	page("/admin/docs", c.docsPage, false)
	page("/admin/users", c.usersPage, true)
	page("/admin/cluster", c.clusterPage, true)

	api := func(pattern string, h apiHandler, adminOnly bool) {
		mux.Handle("POST "+pattern, c.secure(c.withAPI(h, adminOnly)))
	}
	api("/admin/api/logout", c.apiLogout, false)
	api("/admin/api/account/password", c.apiChangePassword, false)
	api("/admin/api/apps", c.apiCreateApp, false)
	api("/admin/api/apps/{id}", c.apiRenameApp, false)
	api("/admin/api/apps/{id}/webhook", c.apiSetWebhook, false)
	api("/admin/api/apps/{id}/webhook-test", c.apiTestWebhook, false)
	api("/admin/api/apps/{id}/webhook-secret/reveal", c.apiRevealSecret, false)
	api("/admin/api/apps/{id}/webhook-secret/rotate", c.apiRotateSecret, false)
	api("/admin/api/apps/{id}/status", c.apiAppStatus, false)
	api("/admin/api/apps/{id}/delete", c.apiDeleteApp, false)
	api("/admin/api/apps/{id}/api-keys", c.apiCreateKey, false)
	api("/admin/api/api-keys/{id}/revoke", c.apiRevokeKey, false)
	api("/admin/api/bots/{id}/disconnect", c.apiDisconnectBot, false)
	api("/admin/api/events/{id}/retry", c.apiRetryEvent, false)
	api("/admin/api/users", c.apiCreateUser, true)
	api("/admin/api/users/{id}/role", c.apiSetRole, true)
	api("/admin/api/users/{id}/password", c.apiResetPassword, true)
	api("/admin/api/users/{id}/delete", c.apiDeleteUser, true)
	api("/admin/api/settings/signup", c.apiSetSignup, true)
}

// secure sets the console's security headers.
func (c *Console) secure(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/admin/assets/") {
			hd.Set("Cache-Control", "no-store")
		}
		h(w, r)
	})
}

func (c *Console) current(r *http.Request) *session {
	ck, err := r.Cookie(cookieName)
	if err != nil || len(ck.Value) != 43 {
		return nil
	}
	u, err := c.st.SessionUser(r.Context(), hashToken(ck.Value))
	if err != nil {
		return nil
	}
	return &session{user: u, token: ck.Value}
}

func (c *Console) withPage(h func(http.ResponseWriter, *http.Request, *session), adminOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s := c.current(r)
		if s == nil {
			http.Redirect(w, r, "/admin/login", http.StatusFound)
			return
		}
		if adminOnly && s.user.Role != store.RoleAdmin {
			http.Redirect(w, r, "/admin", http.StatusFound)
			return
		}
		h(w, r, s)
	}
}

type apiHandler func(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error)

// sameOrigin: state changes must come from the console's own pages.
func (c *Console) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	if c.cfg.PublicURL != "" {
		return strings.TrimRight(c.cfg.PublicURL, "/") == origin
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host == r.Host
}

func (c *Console) readJSON(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	if !c.sameOrigin(r) {
		return nil, userErr(403, "invalid_origin", "管理操作必须从本站页面发起。")
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return nil, userErr(415, "invalid_content_type", "请使用 JSON 请求。")
	}
	body := map[string]any{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		return nil, userErr(400, "invalid_request", "请求格式不正确。")
	}
	return body, nil
}

// publicAPI handles sign-in / signup (no session yet).
func (c *Console) publicAPI(h func(http.ResponseWriter, *http.Request, map[string]any) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := c.readJSON(w, r)
		if err == nil {
			var out any
			if out, err = h(w, r, body); err == nil {
				writeJSON(w, 200, out)
				return
			}
		}
		writeError(w, err)
	}
}

func (c *Console) withAPI(h apiHandler, adminOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := c.readJSON(w, r)
		if err != nil {
			writeError(w, err)
			return
		}
		s := c.current(r)
		if s == nil {
			writeError(w, userErr(401, "admin_unauthorized", "请先登录。"))
			return
		}
		if adminOnly && s.user.Role != store.RoleAdmin {
			writeError(w, userErr(403, "forbidden", "需要系统管理员权限。"))
			return
		}
		if r.Header.Get("X-CSRF-Token") != csrfToken(s.token) {
			writeError(w, userErr(403, "invalid_csrf", "页面已失效，请刷新后重试。"))
			return
		}
		out, err := h(w, r, s, body)
		if err != nil {
			writeError(w, err)
			return
		}
		if out == nil {
			out = map[string]any{"ok": true}
		}
		writeJSON(w, 200, out)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	var ue *ErrUser
	switch {
	case errors.As(err, &ue):
		writeJSON(w, ue.Status, map[string]any{"error": map[string]string{"code": ue.Code, "message": ue.Message}})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": "不存在或无权访问。"}})
	case errors.Is(err, context.Canceled):
	default:
		slog.Error("console error", "error", err)
		writeJSON(w, 500, map[string]any{"error": map[string]string{"code": "internal", "message": "服务器错误，请稍后重试。"}})
	}
}

func (c *Console) setCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/admin", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: strings.HasPrefix(c.cfg.PublicURL, "https:"),
	})
}

// str reads a string field from a JSON body.
func str(body map[string]any, key string) string {
	v, _ := body[key].(string)
	return v
}

// render executes a page with the layout.
func (c *Console) render(w http.ResponseWriter, r *http.Request, s *session, name, title, active string, data any) {
	t := c.pages[name]
	if t == nil {
		http.Error(w, "page not found", 500)
		return
	}
	v := map[string]any{
		"Title": title, "Active": active, "Data": data, "Version": c.cfg.Version, "Path": r.URL.Path,
	}
	if s != nil {
		v["User"] = s.user
		v["IsAdmin"] = s.user.Role == store.RoleAdmin
		v["CSRF"] = csrfToken(s.token)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, "layout.html", v); err != nil {
		slog.Error("render", "page", name, "error", err)
	}
}

// --- template helpers ---

var utc8 = time.FixedZone("UTC+8", 8*3600)

var funcs = template.FuncMap{
	"time": func(ms int64) string {
		if ms == 0 {
			return "—"
		}
		return time.UnixMilli(ms).In(utc8).Format("2006-01-02 15:04")
	},
	"ago": func(ms int64) string {
		if ms == 0 {
			return "—"
		}
		d := time.Since(time.UnixMilli(ms))
		switch {
		case d < time.Minute:
			return "刚刚"
		case d < time.Hour:
			return itoa(int(d.Minutes())) + " 分钟前"
		case d < 24*time.Hour:
			return itoa(int(d.Hours())) + " 小时前"
		}
		return time.UnixMilli(ms).In(utc8).Format("2006-01-02")
	},
	"now": func() int64 { return store.Now() },
	"dict": func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			k, _ := kv[i].(string)
			m[k] = kv[i+1]
		}
		return m
	},
	"initials": func(email string) string {
		name, _, _ := strings.Cut(email, "@")
		if len(name) > 2 {
			name = name[:2]
		}
		if name == "" {
			name = "IM"
		}
		return strings.ToUpper(name)
	},
	"prettyJSON": func(s string) string {
		var v any
		if json.Unmarshal([]byte(s), &v) != nil {
			return s
		}
		b, _ := json.MarshalIndent(v, "", "  ")
		return string(b)
	},
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
