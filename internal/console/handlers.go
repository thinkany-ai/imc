package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/thinkany-ai/imc/internal/apps"
	"github.com/thinkany-ai/imc/internal/store"
)

// --- sign-in ---

func (c *Console) loginPage(w http.ResponseWriter, r *http.Request) {
	if c.current(r) != nil {
		http.Redirect(w, r, "/admin", http.StatusFound)
		return
	}
	open, _ := c.signupOpen(r.Context())
	c.render(w, r, nil, "login", "登录", "login", map[string]any{"Signup": open, "Mode": "login"})
}

func (c *Console) signupPage(w http.ResponseWriter, r *http.Request) {
	if c.current(r) != nil {
		http.Redirect(w, r, "/admin", http.StatusFound)
		return
	}
	if open, _ := c.signupOpen(r.Context()); !open {
		http.Redirect(w, r, "/admin/login", http.StatusFound)
		return
	}
	c.render(w, r, nil, "login", "注册", "login", map[string]any{"Signup": true, "Mode": "signup"})
}

func (c *Console) apiLogin(w http.ResponseWriter, r *http.Request, body map[string]any) (any, error) {
	token, err := c.login(r.Context(), str(body, "email"), str(body, "password"))
	if err != nil {
		return nil, err
	}
	c.setCookie(w, token, int(sessionTTL.Seconds()))
	return map[string]any{"ok": true}, nil
}

func (c *Console) apiSignup(w http.ResponseWriter, r *http.Request, body map[string]any) (any, error) {
	if str(body, "password") != str(body, "confirm_password") {
		return nil, userErr(400, "password_mismatch", "两次输入的密码不一致。")
	}
	token, err := c.signup(r.Context(), str(body, "email"), str(body, "password"))
	if err != nil {
		return nil, err
	}
	c.setCookie(w, token, int(sessionTTL.Seconds()))
	return map[string]any{"ok": true}, nil
}

func (c *Console) apiLogout(w http.ResponseWriter, r *http.Request, s *session, _ map[string]any) (any, error) {
	_ = c.st.DeleteSession(r.Context(), hashToken(s.token))
	c.setCookie(w, "", -1)
	return nil, nil
}

func (c *Console) apiChangePassword(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	cur, next := str(body, "current_password"), str(body, "new_password")
	if next != str(body, "confirm_password") {
		return nil, userErr(400, "password_mismatch", "两次输入的新密码不一致。")
	}
	if err := c.limit(r.Context(), "password:"+s.user.ID, 10, "尝试过多，请在 15 分钟后重试。"); err != nil {
		return nil, err
	}
	if !VerifyPassword(cur, s.user.PasswordHash) {
		return nil, userErr(400, "invalid_password", "当前密码不正确。")
	}
	if cur == next {
		return nil, userErr(400, "password_unchanged", "新密码不能与当前密码相同。")
	}
	hash, err := HashPassword(next)
	if err != nil {
		return nil, err
	}
	if err := c.st.SetUserPassword(r.Context(), s.user.ID, hash); err != nil {
		return nil, err
	}
	_ = c.st.Audit(r.Context(), s.user.ID, s.user.Email, "account.password_changed", s.user.Email)
	c.setCookie(w, "", -1)
	return nil, nil
}

// --- pages ---

func (c *Console) overview(w http.ResponseWriter, r *http.Request, s *session) {
	list, err := c.st.ListOwnedApps(r.Context(), s.user.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	var bots, pending, failed, enabled int
	for _, a := range list {
		bots += a.Accounts
		pending += a.PendingEvents
		failed += a.FailedEvents
		if !a.Disabled {
			enabled++
		}
	}
	active, err := c.st.ListOwnerBots(r.Context(), s.user.ID, "", store.AccountActive, 1000)
	if err != nil {
		writeError(w, err)
		return
	}
	c.render(w, r, s, "overview", "总览", "overview", map[string]any{
		"Apps": list, "Enabled": enabled, "Bots": bots, "ActiveBots": len(active), "Pending": pending, "Failed": failed,
	})
}

func (c *Console) appsPage(w http.ResponseWriter, r *http.Request, s *session) {
	list, err := c.st.ListOwnedApps(r.Context(), s.user.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	c.render(w, r, s, "apps", "应用", "apps", map[string]any{"Apps": list})
}

func (c *Console) appPage(w http.ResponseWriter, r *http.Request, s *session) {
	a, err := c.st.GetOwnedApp(r.Context(), s.user.ID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		http.Redirect(w, r, "/admin/apps", http.StatusFound)
		return
	} else if err != nil {
		writeError(w, err)
		return
	}
	keys, err := c.st.ListAPIKeys(r.Context(), a.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	bots, err := c.st.ListOwnerBots(r.Context(), s.user.ID, a.ID, "", 10)
	if err != nil {
		writeError(w, err)
		return
	}
	events, err := c.st.ListOwnerEvents(r.Context(), s.user.ID, a.ID, "", 10)
	if err != nil {
		writeError(w, err)
		return
	}
	stats, _ := c.st.EventStats(r.Context(), a.ID)
	active := 0
	for _, k := range keys {
		if k.RevokedAt == 0 {
			active++
		}
	}
	c.render(w, r, s, "app", a.Name, "apps", map[string]any{
		"App": a, "Keys": keys, "ActiveKeys": active, "MaxKeys": store.MaxActiveKeys,
		"Bots": bots, "Events": events, "Stats": stats, "APIBase": c.apiBase(r),
	})
}

// apiBase is the URL products call (for the integration snippet).
func (c *Console) apiBase(r *http.Request) string {
	if c.cfg.PublicURL != "" {
		return strings.TrimRight(c.cfg.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (c *Console) botsPage(w http.ResponseWriter, r *http.Request, s *session) {
	appID, status := r.URL.Query().Get("app"), r.URL.Query().Get("status")
	if status != "" && status != store.AccountActive && status != store.AccountExpired {
		status = ""
	}
	bots, err := c.st.ListOwnerBots(r.Context(), s.user.ID, appID, status, 200)
	if err != nil {
		writeError(w, err)
		return
	}
	list, _ := c.st.ListOwnedApps(r.Context(), s.user.ID)
	c.render(w, r, s, "bots", "Bot", "bots", map[string]any{"Bots": bots, "Apps": list, "AppID": appID, "Status": status})
}

func (c *Console) eventsPage(w http.ResponseWriter, r *http.Request, s *session) {
	appID, status := r.URL.Query().Get("app"), r.URL.Query().Get("status")
	switch status {
	case store.EventPending, store.EventDelivered, store.EventFailed:
	default:
		status = ""
	}
	events, err := c.st.ListOwnerEvents(r.Context(), s.user.ID, appID, status, 100)
	if err != nil {
		writeError(w, err)
		return
	}
	list, _ := c.st.ListOwnedApps(r.Context(), s.user.ID)
	c.render(w, r, s, "events", "事件", "events", map[string]any{"Events": events, "Apps": list, "AppID": appID, "Status": status})
}

func (c *Console) activityPage(w http.ResponseWriter, r *http.Request, s *session) {
	who := s.user.ID
	if s.user.Role == store.RoleAdmin {
		who = "" // administrators see everyone's
	}
	entries, err := c.st.ListAudit(r.Context(), who, 100)
	if err != nil {
		writeError(w, err)
		return
	}
	c.render(w, r, s, "activity", "操作记录", "activity", map[string]any{"Entries": entries, "All": who == ""})
}

func (c *Console) docsPage(w http.ResponseWriter, r *http.Request, s *session) {
	c.render(w, r, s, "docs", "文档", "docs", map[string]any{"Doc": c.cfg.Docs})
}

func (c *Console) usersPage(w http.ResponseWriter, r *http.Request, s *session) {
	users, err := c.st.ListUsers(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	open, _ := c.signupOpen(r.Context())
	c.render(w, r, s, "users", "用户管理", "users", map[string]any{"Users": users, "Me": s.user.ID, "Signup": open})
}

func (c *Console) clusterPage(w http.ResponseWriter, r *http.Request, s *session) {
	pods, err := c.st.ListPods(r.Context(), 60_000)
	if err != nil {
		writeError(w, err)
		return
	}
	active, expired, pending, failed, nApps, nUsers, err := c.st.ClusterStats(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	c.render(w, r, s, "cluster", "集群", "cluster", map[string]any{
		"Pods": pods, "Active": active, "Expired": expired, "Pending": pending, "Failed": failed, "Apps": nApps, "Users": nUsers,
	})
}

// --- apps ---

func (c *Console) ownedApp(ctx context.Context, s *session, id string) (*store.App, error) {
	return c.st.GetOwnedApp(ctx, s.user.ID, id)
}

func (c *Console) audit(ctx context.Context, s *session, action, target string) {
	_ = c.st.Audit(ctx, s.user.ID, s.user.Email, action, target)
}

func (c *Console) apiCreateApp(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	a, key, err := apps.Create(r.Context(), c.st, c.box, s.user.ID, str(body, "name"), str(body, "webhook_url"))
	if err != nil {
		var ue *ErrUser
		if errors.As(err, &ue) {
			return nil, err
		}
		if strings.Contains(err.Error(), "name") || strings.Contains(err.Error(), "webhook") {
			return nil, userErr(400, "invalid_request", localize(err))
		}
		return nil, err
	}
	c.audit(r.Context(), s, "app.created", a.Name+" ("+a.ID+")")
	return map[string]any{"api_key": key, "app": map[string]string{"id": a.ID}}, nil
}

func (c *Console) apiRenameApp(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	a, err := c.ownedApp(r.Context(), s, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	name, err := apps.ValidName(str(body, "name"), true)
	if err != nil {
		return nil, userErr(400, "invalid_request", localize(err))
	}
	a.Name = name
	if err := c.st.UpdateApp(r.Context(), a); err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "app.renamed", a.Name+" ("+a.ID+")")
	return nil, nil
}

func (c *Console) apiSetWebhook(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	a, err := c.ownedApp(r.Context(), s, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	u, err := apps.ValidWebhookURL(str(body, "webhook_url"))
	if err != nil {
		return nil, userErr(400, "invalid_request", localize(err))
	}
	a.WebhookURL = u
	if err := c.st.UpdateApp(r.Context(), a); err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "app.webhook_updated", a.Name+" ("+a.ID+")")
	return nil, nil
}

func (c *Console) apiTestWebhook(w http.ResponseWriter, r *http.Request, s *session, _ map[string]any) (any, error) {
	a, err := c.ownedApp(r.Context(), s, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	res := apps.Ping(r.Context(), c.ping, c.box, a, "imc/"+c.cfg.Version)
	return map[string]any{"ping": res}, nil
}

func (c *Console) apiRevealSecret(w http.ResponseWriter, r *http.Request, s *session, _ map[string]any) (any, error) {
	a, err := c.ownedApp(r.Context(), s, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	whsec, err := apps.WebhookSecret(c.box, a)
	if err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "app.webhook_secret_revealed", a.Name+" ("+a.ID+")")
	return map[string]any{"secret": whsec}, nil
}

func (c *Console) apiRotateSecret(w http.ResponseWriter, r *http.Request, s *session, _ map[string]any) (any, error) {
	a, err := c.ownedApp(r.Context(), s, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	whsec, err := apps.RotateWebhookSecret(r.Context(), c.st, c.box, a)
	if err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "app.webhook_secret_rotated", a.Name+" ("+a.ID+")")
	return map[string]any{"secret": whsec}, nil
}

func (c *Console) apiAppStatus(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	a, err := c.ownedApp(r.Context(), s, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	enabled, _ := body["enabled"].(bool)
	a.Disabled = !enabled
	if err := c.st.UpdateApp(r.Context(), a); err != nil {
		return nil, err
	}
	action := "app.enabled"
	if a.Disabled {
		action = "app.disabled"
	}
	c.audit(r.Context(), s, action, a.Name+" ("+a.ID+")")
	return nil, nil
}

func (c *Console) apiDeleteApp(w http.ResponseWriter, r *http.Request, s *session, _ map[string]any) (any, error) {
	a, err := c.ownedApp(r.Context(), s, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if err := c.st.DeleteApp(r.Context(), a.ID); err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "app.deleted", a.Name+" ("+a.ID+")")
	return nil, nil
}

func (c *Console) apiCreateKey(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	a, err := c.ownedApp(r.Context(), s, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	key, k, err := apps.IssueKey(r.Context(), c.st, a.ID, str(body, "name"))
	if errors.Is(err, apps.ErrTooManyKeys) {
		return nil, userErr(409, "too_many_keys", fmt.Sprintf("每个应用最多 %d 个有效 API Key，请先吊销旧的。", store.MaxActiveKeys))
	} else if err != nil {
		return nil, userErr(400, "invalid_request", localize(err))
	}
	c.audit(r.Context(), s, "api_key.created", a.Name+" · "+k.Prefix+"…")
	return map[string]any{"api_key": key, "app": map[string]string{"id": a.ID}}, nil
}

func (c *Console) apiRevokeKey(w http.ResponseWriter, r *http.Request, s *session, _ map[string]any) (any, error) {
	k, err := c.st.GetAPIKey(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	a, err := c.ownedApp(r.Context(), s, k.AppID)
	if err != nil {
		return nil, err
	}
	if err := c.st.RevokeAPIKey(r.Context(), k.ID); err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "api_key.revoked", a.Name+" · "+k.Prefix+"…")
	return nil, nil
}

func (c *Console) apiDisconnectBot(w http.ResponseWriter, r *http.Request, s *session, _ map[string]any) (any, error) {
	acc, err := c.st.GetAccount(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	a, err := c.ownedApp(r.Context(), s, acc.AppID)
	if err != nil {
		return nil, err
	}
	if err := c.st.DeleteAccount(r.Context(), a.ID, acc.ID); err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "bot.disconnected", acc.ExternalID+" · "+a.Name)
	return nil, nil
}

func (c *Console) apiRetryEvent(w http.ResponseWriter, r *http.Request, s *session, _ map[string]any) (any, error) {
	if err := c.st.RetryEvent(r.Context(), s.user.ID, r.PathValue("id")); err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "event.retried", r.PathValue("id"))
	return nil, nil
}

// --- users (administrators) ---

func (c *Console) apiCreateUser(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	email, err := NormalizeEmail(str(body, "email"))
	if err != nil {
		return nil, err
	}
	role := str(body, "role")
	if role != store.RoleAdmin {
		role = store.RoleMember
	}
	u, err := c.newUser(r.Context(), email, str(body, "password"), role)
	if err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "user.created", u.Email)
	return nil, nil
}

func (c *Console) apiSetRole(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	id := r.PathValue("id")
	if id == s.user.ID {
		return nil, userErr(400, "own_role", "不能修改自己的身份。")
	}
	role := str(body, "role")
	if role != store.RoleAdmin && role != store.RoleMember {
		return nil, userErr(400, "invalid_request", "身份不正确。")
	}
	u, err := c.st.GetUser(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if u.Role == store.RoleAdmin && role != store.RoleAdmin {
		if err := c.keepAnAdmin(r.Context()); err != nil {
			return nil, err
		}
	}
	if err := c.st.SetUserRole(r.Context(), id, role); err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "user.role_"+role, u.Email)
	return nil, nil
}

func (c *Console) apiResetPassword(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	u, err := c.st.GetUser(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	hash, err := HashPassword(str(body, "password"))
	if err != nil {
		return nil, err
	}
	if err := c.st.SetUserPassword(r.Context(), u.ID, hash); err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "user.password_reset", u.Email)
	return nil, nil
}

func (c *Console) apiDeleteUser(w http.ResponseWriter, r *http.Request, s *session, _ map[string]any) (any, error) {
	id := r.PathValue("id")
	if id == s.user.ID {
		return nil, userErr(400, "delete_self", "不能删除自己的账号。")
	}
	u, err := c.st.GetUser(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if u.Role == store.RoleAdmin {
		if err := c.keepAnAdmin(r.Context()); err != nil {
			return nil, err
		}
	}
	if err := c.st.DeleteUser(r.Context(), id); err != nil {
		return nil, err
	}
	c.audit(r.Context(), s, "user.deleted", u.Email)
	return nil, nil
}

func (c *Console) keepAnAdmin(ctx context.Context) error {
	n, err := c.st.CountAdmins(ctx)
	if err != nil {
		return err
	}
	if n <= 1 {
		return userErr(409, "last_admin", "至少需要保留一个系统管理员。")
	}
	return nil
}

func (c *Console) apiSetSignup(w http.ResponseWriter, r *http.Request, s *session, body map[string]any) (any, error) {
	enabled, _ := body["enabled"].(bool)
	if err := c.st.SetSetting(r.Context(), "signup_enabled", fmt.Sprint(enabled)); err != nil {
		return nil, err
	}
	action := "signup.closed"
	if enabled {
		action = "signup.opened"
	}
	c.audit(r.Context(), s, action, "signup")
	return nil, nil
}

// localize maps the apps package's validation errors to console copy.
func localize(err error) string {
	switch msg := err.Error(); {
	case strings.Contains(msg, "name is required"):
		return "请填写名称。"
	case strings.Contains(msg, "name is too long"):
		return "名称过长（最多 100 个字符）。"
	case strings.Contains(msg, "webhook URL"):
		return "Webhook 地址必须是 http(s) 链接。"
	default:
		return msg
	}
}
