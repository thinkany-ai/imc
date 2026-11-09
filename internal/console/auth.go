package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/mail"
	"strings"
	"time"

	"golang.org/x/crypto/scrypt"

	"github.com/thinkany-ai/imc/internal/secret"
	"github.com/thinkany-ai/imc/internal/store"
)

// Passwords: scrypt (N=32768, r=8, p=1, 64 bytes), stored as
// "scrypt:<salt hex>:<key hex>" — the same format as connany.

const (
	sessionTTL     = 8 * time.Hour
	limitWindowMs  = 15 * 60 * 1000
	minPasswordLen = 8
	maxPasswordLen = 256
)

// ErrUser is an error whose message is shown to the user (status code inside).
type ErrUser struct {
	Status  int
	Code    string
	Message string
}

func (e *ErrUser) Error() string { return e.Message }

func userErr(status int, code, msg string) error {
	return &ErrUser{Status: status, Code: code, Message: msg}
}

func derive(password string, salt []byte) ([]byte, error) {
	return scrypt.Key([]byte(password), salt, 32768, 8, 1, 64)
}

// HashPassword returns the stored form of password.
func HashPassword(password string) (string, error) {
	if err := validPassword(password); err != nil {
		return "", err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	saltHex := hex.EncodeToString(salt)
	// The salt is used as its hex string, matching connany's format.
	key, err := derive(password, []byte(saltHex))
	if err != nil {
		return "", err
	}
	return "scrypt:" + saltHex + ":" + hex.EncodeToString(key), nil
}

// dummyHash makes a sign-in for an unknown email take as long as a real one.
var dummyHash = "scrypt:" + strings.Repeat("0", 32) + ":" + strings.Repeat("0", 128)

// VerifyPassword checks password against a stored hash.
func VerifyPassword(password, stored string) bool {
	parts := strings.Split(stored, ":")
	if len(parts) != 3 || parts[0] != "scrypt" || len(parts[1]) != 32 || len(parts[2]) != 128 {
		return false
	}
	want, err := hex.DecodeString(parts[2])
	if err != nil {
		return false
	}
	got, err := derive(password, []byte(parts[1]))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

func validPassword(p string) error {
	if len(p) < minPasswordLen || len(p) > maxPasswordLen {
		return userErr(400, "invalid_password", "密码需为 8–256 个字符。")
	}
	return nil
}

// NormalizeEmail lower-cases and validates an email.
func NormalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if len(email) > 254 {
		return "", userErr(400, "invalid_email", "邮箱格式不正确。")
	}
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email {
		return "", userErr(400, "invalid_email", "邮箱格式不正确。")
	}
	return email, nil
}

func newToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b) // 43 chars
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// csrfToken is derived from the session, so it needs no storage.
func csrfToken(session string) string { return hashToken("admin-csrf:" + session) }

// limit counts an attempt and fails when bucket exceeded max in 15 min.
func (c *Console) limit(ctx context.Context, bucket string, max int, msg string) error {
	n, err := c.st.Attempt(ctx, bucket, limitWindowMs)
	if err != nil {
		return err
	}
	if n > max {
		return userErr(429, "rate_limited", msg)
	}
	return nil
}

// login checks credentials and starts a session; returns the token.
func (c *Console) login(ctx context.Context, email, password string) (string, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return "", userErr(401, "invalid_login", "邮箱或密码不正确。")
	}
	if len(password) == 0 || len(password) > maxPasswordLen {
		return "", userErr(401, "invalid_login", "邮箱或密码不正确。")
	}
	if err := c.limit(ctx, "login:global", 100, "登录尝试过多，请在 15 分钟后重试。"); err != nil {
		return "", err
	}
	if err := c.limit(ctx, "login:"+hashToken(email), 10, "登录尝试过多，请在 15 分钟后重试。"); err != nil {
		return "", err
	}
	u, err := c.st.UserByEmail(ctx, email)
	stored := dummyHash
	if err == nil {
		stored = u.PasswordHash
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if !VerifyPassword(password, stored) || u == nil {
		return "", userErr(401, "invalid_login", "邮箱或密码不正确。")
	}
	_ = c.st.ClearAttempts(ctx, "login:"+hashToken(email))
	return c.startSession(ctx, u.ID)
}

func (c *Console) startSession(ctx context.Context, userID string) (string, error) {
	token := newToken()
	if err := c.st.CreateSession(ctx, hashToken(token), userID, store.Now()+sessionTTL.Milliseconds()); err != nil {
		return "", err
	}
	return token, nil
}

// signup registers a member when signup is open and signs them in.
func (c *Console) signup(ctx context.Context, email, password string) (string, error) {
	open, err := c.signupOpen(ctx)
	if err != nil {
		return "", err
	}
	if !open {
		return "", userErr(403, "signup_disabled", "当前未开放注册，请联系管理员创建账号。")
	}
	if email, err = NormalizeEmail(email); err != nil {
		return "", err
	}
	if err := validPassword(password); err != nil {
		return "", err
	}
	if err := c.limit(ctx, "signup", 30, "注册请求过多，请在 15 分钟后重试。"); err != nil {
		return "", err
	}
	u, err := c.newUser(ctx, email, password, store.RoleMember)
	if err != nil {
		return "", err
	}
	_ = c.st.Audit(ctx, u.ID, u.Email, "user.signed_up", u.Email)
	return c.startSession(ctx, u.ID)
}

func (c *Console) newUser(ctx context.Context, email, password, role string) (*store.User, error) {
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	u := &store.User{ID: secret.ID("usr_"), Email: email, PasswordHash: hash, Role: role}
	if err := c.st.CreateUser(ctx, u); err != nil {
		if errors.Is(err, store.ErrExists) {
			return nil, userErr(409, "user_exists", "该邮箱已注册。")
		}
		return nil, err
	}
	return u, nil
}

func (c *Console) signupOpen(ctx context.Context) (bool, error) {
	v, err := c.st.Setting(ctx, "signup_enabled")
	return v == "true", err
}

// EnsureAdmin creates an administrator, or resets the password and restores
// the role of an existing user (the CLI's `imc admin create`).
func EnsureAdmin(ctx context.Context, st *store.Store, email, password string) (*store.User, bool, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return nil, false, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, false, err
	}
	u, err := st.UserByEmail(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		u = &store.User{ID: secret.ID("usr_"), Email: email, PasswordHash: hash, Role: store.RoleAdmin}
		if err := st.CreateUser(ctx, u); err != nil {
			return nil, false, err
		}
		_ = st.Audit(ctx, u.ID, email, "admin.created", email)
		return u, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	if err := st.SetUserPassword(ctx, u.ID, hash); err != nil {
		return nil, false, err
	}
	if err := st.SetUserRole(ctx, u.ID, store.RoleAdmin); err != nil {
		return nil, false, err
	}
	_ = st.Audit(ctx, u.ID, email, "admin.reset", email)
	u.Role = store.RoleAdmin
	return u, false, nil
}
