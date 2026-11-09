package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Console roles.
const (
	RoleAdmin  = "admin"  // system administrator: also manages users and sees the cluster
	RoleMember = "member" // own apps only
)

// User is a console user.
type User struct {
	ID           string
	Email        string
	PasswordHash string
	Role         string
	CreatedAt    int64
	LastLoginAt  int64 // newest session, for the users page
}

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	if err := row.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.CreatedAt); err != nil {
		return nil, scanErr(err)
	}
	return &u, nil
}

// ErrExists is returned when a unique email is taken.
var ErrExists = errors.New("already exists")

// CreateUser inserts a user; ErrExists when the email is taken.
func (s *Store) CreateUser(ctx context.Context, u *User) error {
	u.CreatedAt = Now()
	res, err := s.exec(ctx, `INSERT INTO users (id, email, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (email) DO NOTHING`, u.ID, u.Email, u.PasswordHash, u.Role, u.CreatedAt)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrExists
	}
	return nil
}

// UserByEmail loads a user by (lower-cased) email.
func (s *Store) UserByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(s.queryRow(ctx, `SELECT id, email, password_hash, role, created_at FROM users WHERE email = ?`, strings.ToLower(email)))
}

// GetUser loads a user by id.
func (s *Store) GetUser(ctx context.Context, id string) (*User, error) {
	return scanUser(s.queryRow(ctx, `SELECT id, email, password_hash, role, created_at FROM users WHERE id = ?`, id))
}

// ListUsers lists users, admins first, with their last sign-in.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.query(ctx, `SELECT u.id, u.email, u.password_hash, u.role, u.created_at,
		COALESCE((SELECT MAX(x.created_at) FROM sessions x WHERE x.user_id = u.id), 0)
		FROM users u ORDER BY CASE WHEN u.role = 'admin' THEN 0 ELSE 1 END, u.email`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.CreatedAt, &u.LastLoginAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountAdmins counts administrators.
func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.queryRow(ctx, `SELECT COUNT(*) FROM users WHERE role = ?`, RoleAdmin).Scan(&n)
	return n, err
}

// SetUserRole changes a role.
func (s *Store) SetUserRole(ctx context.Context, id, role string) error {
	res, err := s.exec(ctx, `UPDATE users SET role = ? WHERE id = ?`, role, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetUserPassword changes a password and signs the user out everywhere.
func (s *Store) SetUserPassword(ctx context.Context, id, hash string) error {
	res, err := s.exec(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, err = s.exec(ctx, `DELETE FROM sessions WHERE user_id = ?`, id)
	return err
}

// DeleteUser deletes a user, their sessions and every app they own.
func (s *Store) DeleteUser(ctx context.Context, id string) error {
	apps, err := s.ListAppIDs(ctx, id)
	if err != nil {
		return err
	}
	for _, a := range apps {
		if err := s.DeleteApp(ctx, a); err != nil {
			return err
		}
	}
	if _, err := s.exec(ctx, `DELETE FROM sessions WHERE user_id = ?`, id); err != nil {
		return err
	}
	_, err = s.exec(ctx, `DELETE FROM users WHERE id = ?`, id)
	return err
}

// --- sessions ---

// CreateSession stores a console session (token hash) until expiresAt.
func (s *Store) CreateSession(ctx context.Context, tokenHash, userID string, expiresAt int64) error {
	now := Now()
	if _, err := s.exec(ctx, `INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		tokenHash, userID, now, expiresAt); err != nil {
		return err
	}
	_, err := s.exec(ctx, `DELETE FROM sessions WHERE expires_at < ?`, now)
	return err
}

// SessionUser returns the user of an unexpired session.
func (s *Store) SessionUser(ctx context.Context, tokenHash string) (*User, error) {
	return scanUser(s.queryRow(ctx, `SELECT u.id, u.email, u.password_hash, u.role, u.created_at
		FROM sessions x JOIN users u ON u.id = x.user_id WHERE x.token_hash = ? AND x.expires_at > ?`, tokenHash, Now()))
}

// DeleteSession signs one session out.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.exec(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// --- rate limits ---

// Attempt counts one attempt in bucket within a window of windowMs and
// returns the count including this one.
func (s *Store) Attempt(ctx context.Context, bucket string, windowMs int64) (int, error) {
	now := Now()
	if _, err := s.exec(ctx, `INSERT INTO login_limits (bucket, window_start, count) VALUES (?, ?, 1)
		ON CONFLICT (bucket) DO UPDATE SET
			count = CASE WHEN login_limits.window_start < ? THEN 1 ELSE login_limits.count + 1 END,
			window_start = CASE WHEN login_limits.window_start < ? THEN ? ELSE login_limits.window_start END`,
		bucket, now, now-windowMs, now-windowMs, now); err != nil {
		return 0, err
	}
	var n int
	err := s.queryRow(ctx, `SELECT count FROM login_limits WHERE bucket = ?`, bucket).Scan(&n)
	return n, err
}

// ClearAttempts resets a bucket (after a successful sign-in).
func (s *Store) ClearAttempts(ctx context.Context, bucket string) error {
	_, err := s.exec(ctx, `DELETE FROM login_limits WHERE bucket = ?`, bucket)
	return err
}

// --- settings ---

// Setting reads a system setting ("" when unset).
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.queryRow(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSetting writes a system setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.exec(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// --- audit ---

// AuditEntry is one console action.
type AuditEntry struct {
	ActorEmail string
	Action     string
	Target     string
	CreatedAt  int64
}

// Audit records a console action. Never pass secrets as target.
func (s *Store) Audit(ctx context.Context, userID, email, action, target string) error {
	_, err := s.exec(ctx, `INSERT INTO audit (user_id, actor_email, action, target, created_at) VALUES (?, ?, ?, ?, ?)`,
		userID, email, action, target, Now())
	return err
}

// ListAudit returns the newest entries; userID "" = everyone's.
func (s *Store) ListAudit(ctx context.Context, userID string, limit int) ([]AuditEntry, error) {
	q, args := `SELECT actor_email, action, target, created_at FROM audit ORDER BY seq DESC LIMIT ?`, []any{limit}
	if userID != "" {
		q, args = `SELECT actor_email, action, target, created_at FROM audit WHERE user_id = ? ORDER BY seq DESC LIMIT ?`, []any{userID, limit}
	}
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ActorEmail, &e.Action, &e.Target, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- console views ---

// BotRow is an account as the console lists it.
type BotRow struct {
	Account
	AppName      string
	Holder       string // pod polling it ("" = none right now)
	LeaseExpires int64
}

// ListOwnerBots lists the bots of ownerID's apps, filtered by app and status.
func (s *Store) ListOwnerBots(ctx context.Context, ownerID, appID, status string, limit int) ([]BotRow, error) {
	q := `SELECT a.id, a.app_id, a.owner, a.channel, a.external_id, a.credentials, a.status, a.sync_cursor, a.created_at, a.updated_at,
		a.last_message_at, p.name, COALESCE(l.holder, ''), COALESCE(l.expires_at, 0)
		FROM accounts a JOIN apps p ON p.id = a.app_id LEFT JOIN leases l ON l.account_id = a.id
		WHERE p.owner_id = ?`
	args := []any{ownerID}
	if appID != "" {
		q += ` AND a.app_id = ?`
		args = append(args, appID)
	}
	if status != "" {
		q += ` AND a.status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY a.created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BotRow
	for rows.Next() {
		var b BotRow
		if err := rows.Scan(&b.ID, &b.AppID, &b.Owner, &b.Channel, &b.ExternalID, &b.Credentials, &b.Status, &b.SyncCursor,
			&b.CreatedAt, &b.UpdatedAt, &b.LastMessageAt, &b.AppName, &b.Holder, &b.LeaseExpires); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// EventRow is an outbox event as the console lists it.
type EventRow struct {
	Event
	AppName     string
	Status      string
	LastError   string
	DeliveredAt int64
}

// ListOwnerEvents lists events of ownerID's apps, newest first.
func (s *Store) ListOwnerEvents(ctx context.Context, ownerID, appID, status string, limit int) ([]EventRow, error) {
	q := `SELECT e.seq, e.id, e.app_id, e.type, e.seq_key, COALESCE(e.dedupe_key, ''), e.payload, e.attempts, e.next_attempt_at, e.created_at,
		p.name, e.status, e.last_error, e.delivered_at
		FROM events e JOIN apps p ON p.id = e.app_id WHERE p.owner_id = ?`
	args := []any{ownerID}
	if appID != "" {
		q += ` AND e.app_id = ?`
		args = append(args, appID)
	}
	if status != "" {
		q += ` AND e.status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY e.seq DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EventRow
	for rows.Next() {
		var e EventRow
		if err := rows.Scan(&e.Seq, &e.ID, &e.AppID, &e.Type, &e.SeqKey, &e.DedupeKey, &e.Payload, &e.Attempts, &e.NextAttemptAt,
			&e.CreatedAt, &e.AppName, &e.Status, &e.LastError, &e.DeliveredAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// RetryEvent re-queues a failed (or still pending) event of ownerID's for
// delivery now, with a fresh retry schedule.
func (s *Store) RetryEvent(ctx context.Context, ownerID, eventID string) error {
	res, err := s.exec(ctx, `UPDATE events SET status = ?, attempts = 0, next_attempt_at = ?, claimed_until = 0
		WHERE id = ? AND status <> ? AND app_id IN (SELECT id FROM apps WHERE owner_id = ?)`,
		EventPending, Now(), eventID, EventDelivered, ownerID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// PodRow is a pod as the cluster page shows it.
type PodRow struct {
	ID          string
	HeartbeatAt int64
	Holding     int
}

// ListPods lists pods seen within staleMs with how many bots each holds.
func (s *Store) ListPods(ctx context.Context, staleMs int64) ([]PodRow, error) {
	now := Now()
	rows, err := s.query(ctx, `SELECT p.id, p.heartbeat_at,
		(SELECT COUNT(*) FROM leases l WHERE l.holder = p.id AND l.expires_at > ?)
		FROM pods p WHERE p.heartbeat_at > ? ORDER BY p.id`, now, now-staleMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PodRow
	for rows.Next() {
		var p PodRow
		if err := rows.Scan(&p.ID, &p.HeartbeatAt, &p.Holding); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ClusterStats counts bots by status and pending/failed events overall.
func (s *Store) ClusterStats(ctx context.Context) (active, expired, pending, failed, apps, users int, err error) {
	err = s.queryRow(ctx, `SELECT
		(SELECT COUNT(*) FROM accounts WHERE status = 'active'),
		(SELECT COUNT(*) FROM accounts WHERE status = 'expired'),
		(SELECT COUNT(*) FROM events WHERE status = 'pending'),
		(SELECT COUNT(*) FROM events WHERE status = 'failed'),
		(SELECT COUNT(*) FROM apps),
		(SELECT COUNT(*) FROM users)`).Scan(&active, &expired, &pending, &failed, &apps, &users)
	return
}

// SetLastMessage records when a bot last received a message.
func (s *Store) SetLastMessage(ctx context.Context, accountID string) error {
	_, err := s.exec(ctx, `UPDATE accounts SET last_message_at = ? WHERE id = ?`, Now(), accountID)
	return err
}
