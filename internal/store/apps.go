package store

import (
	"context"
)

// MaxActiveKeys is how many unrevoked API keys an app may have: two, so a
// key can be rotated without downtime (add the new one, deploy, revoke).
const MaxActiveKeys = 2

// App is a product using imc (WeClaw, WorkAny, …), owned by a console user.
// Every bot belongs to exactly one app.
type App struct {
	ID            string `json:"id"`
	OwnerID       string `json:"ownerId"`
	Name          string `json:"name"`
	WebhookURL    string `json:"webhookUrl"`
	WebhookSecret string `json:"-"` // as stored (encrypted)
	Disabled      bool   `json:"disabled"`
	CreatedAt     int64  `json:"createdAt"`
}

const appCols = `id, owner_id, name, webhook_url, webhook_secret, disabled, created_at`

func scanApp(row interface{ Scan(...any) error }) (*App, error) {
	var a App
	var disabled int
	if err := row.Scan(&a.ID, &a.OwnerID, &a.Name, &a.WebhookURL, &a.WebhookSecret, &disabled, &a.CreatedAt); err != nil {
		return nil, scanErr(err)
	}
	a.Disabled = disabled != 0
	return &a, nil
}

// CreateApp inserts an app (webhookSecret already sealed).
func (s *Store) CreateApp(ctx context.Context, a *App) error {
	a.CreatedAt = Now()
	_, err := s.exec(ctx, `INSERT INTO apps (`+appCols+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.OwnerID, a.Name, a.WebhookURL, a.WebhookSecret, boolInt(a.Disabled), a.CreatedAt)
	return err
}

// GetApp loads an app by id.
func (s *Store) GetApp(ctx context.Context, id string) (*App, error) {
	return scanApp(s.queryRow(ctx, `SELECT `+appCols+` FROM apps WHERE id = ?`, id))
}

// GetOwnedApp loads an app only if ownerID owns it.
func (s *Store) GetOwnedApp(ctx context.Context, ownerID, id string) (*App, error) {
	return scanApp(s.queryRow(ctx, `SELECT `+appCols+` FROM apps WHERE id = ? AND owner_id = ?`, id, ownerID))
}

// AppSummary is an app with counts for the console.
type AppSummary struct {
	App
	ActiveKeys    int
	Accounts      int
	PendingEvents int
	FailedEvents  int
}

// ListOwnedApps lists ownerID's apps, newest first.
func (s *Store) ListOwnedApps(ctx context.Context, ownerID string) ([]AppSummary, error) {
	rows, err := s.query(ctx, `SELECT `+appCols+`,
		(SELECT COUNT(*) FROM api_keys k WHERE k.app_id = apps.id AND k.revoked_at = 0),
		(SELECT COUNT(*) FROM accounts a WHERE a.app_id = apps.id),
		(SELECT COUNT(*) FROM events e WHERE e.app_id = apps.id AND e.status = 'pending'),
		(SELECT COUNT(*) FROM events e WHERE e.app_id = apps.id AND e.status = 'failed')
		FROM apps WHERE owner_id = ? ORDER BY created_at DESC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppSummary
	for rows.Next() {
		var a AppSummary
		var disabled int
		if err := rows.Scan(&a.ID, &a.OwnerID, &a.Name, &a.WebhookURL, &a.WebhookSecret, &disabled, &a.CreatedAt,
			&a.ActiveKeys, &a.Accounts, &a.PendingEvents, &a.FailedEvents); err != nil {
			return nil, err
		}
		a.Disabled = disabled != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListAppIDs lists ownerID's app ids.
func (s *Store) ListAppIDs(ctx context.Context, ownerID string) ([]string, error) {
	rows, err := s.query(ctx, `SELECT id FROM apps WHERE owner_id = ? ORDER BY created_at`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// UpdateApp writes name, webhook and disabled.
func (s *Store) UpdateApp(ctx context.Context, a *App) error {
	res, err := s.exec(ctx, `UPDATE apps SET name = ?, webhook_url = ?, webhook_secret = ?, disabled = ? WHERE id = ?`,
		a.Name, a.WebhookURL, a.WebhookSecret, boolInt(a.Disabled), a.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteApp removes an app and everything under it: keys, bots (their
// pollers stop on the next lease tick), chats, events, media and logins.
func (s *Store) DeleteApp(ctx context.Context, id string) error {
	for _, q := range []string{
		`DELETE FROM api_keys WHERE app_id = ?`,
		`DELETE FROM chats WHERE account_id IN (SELECT id FROM accounts WHERE app_id = ?)`,
		`DELETE FROM leases WHERE account_id IN (SELECT id FROM accounts WHERE app_id = ?)`,
		`DELETE FROM accounts WHERE app_id = ?`,
		`DELETE FROM events WHERE app_id = ?`,
		`DELETE FROM media WHERE app_id = ?`,
		`DELETE FROM login_sessions WHERE app_id = ?`,
		`DELETE FROM links WHERE app_id = ?`,
		`DELETE FROM apps WHERE id = ?`,
	} {
		if _, err := s.exec(ctx, q, id); err != nil {
			return err
		}
	}
	return nil
}

// APIKey is an app credential; only its hash and a display prefix are kept.
type APIKey struct {
	ID         string
	AppID      string
	Name       string
	Prefix     string
	CreatedAt  int64
	LastUsedAt int64
	RevokedAt  int64
}

// CreateAPIKey stores a key (hash + prefix).
func (s *Store) CreateAPIKey(ctx context.Context, k *APIKey, hash string) error {
	k.CreatedAt = Now()
	_, err := s.exec(ctx, `INSERT INTO api_keys (id, app_id, name, key_hash, key_prefix, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		k.ID, k.AppID, k.Name, hash, k.Prefix, k.CreatedAt)
	return err
}

// ListAPIKeys lists an app's keys, active first, newest first.
func (s *Store) ListAPIKeys(ctx context.Context, appID string) ([]APIKey, error) {
	rows, err := s.query(ctx, `SELECT id, app_id, name, key_prefix, created_at, last_used_at, revoked_at
		FROM api_keys WHERE app_id = ? ORDER BY revoked_at <> 0, created_at DESC`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.AppID, &k.Name, &k.Prefix, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// CountActiveKeys counts an app's unrevoked keys.
func (s *Store) CountActiveKeys(ctx context.Context, appID string) (int, error) {
	var n int
	err := s.queryRow(ctx, `SELECT COUNT(*) FROM api_keys WHERE app_id = ? AND revoked_at = 0`, appID).Scan(&n)
	return n, err
}

// GetAPIKey loads a key with its app id.
func (s *Store) GetAPIKey(ctx context.Context, id string) (*APIKey, error) {
	var k APIKey
	err := s.queryRow(ctx, `SELECT id, app_id, name, key_prefix, created_at, last_used_at, revoked_at FROM api_keys WHERE id = ?`, id).
		Scan(&k.ID, &k.AppID, &k.Name, &k.Prefix, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt)
	if err != nil {
		return nil, scanErr(err)
	}
	return &k, nil
}

// RevokeAPIKey revokes a key at once.
func (s *Store) RevokeAPIKey(ctx context.Context, id string) error {
	_, err := s.exec(ctx, `UPDATE api_keys SET revoked_at = ? WHERE id = ? AND revoked_at = 0`, Now(), id)
	return err
}

// AppByKeyHash resolves an unrevoked API key to its app and key id.
func (s *Store) AppByKeyHash(ctx context.Context, hash string) (*App, string, int64, error) {
	var keyID string
	var lastUsed int64
	var a App
	var disabled int
	err := s.queryRow(ctx, `SELECT k.id, k.last_used_at, a.id, a.owner_id, a.name, a.webhook_url, a.webhook_secret, a.disabled, a.created_at
		FROM api_keys k JOIN apps a ON a.id = k.app_id WHERE k.key_hash = ? AND k.revoked_at = 0`, hash).
		Scan(&keyID, &lastUsed, &a.ID, &a.OwnerID, &a.Name, &a.WebhookURL, &a.WebhookSecret, &disabled, &a.CreatedAt)
	if err != nil {
		return nil, "", 0, scanErr(err)
	}
	a.Disabled = disabled != 0
	return &a, keyID, lastUsed, nil
}

// TouchAPIKey records a key's use.
func (s *Store) TouchAPIKey(ctx context.Context, id string) error {
	_, err := s.exec(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`, Now(), id)
	return err
}
