package store

import (
	"context"
	"database/sql"
	"errors"
)

// Account statuses.
const (
	AccountActive  = "active"
	AccountExpired = "expired" // the channel revoked the bot; the owner must rescan
)

// Account is one connected IM bot (e.g. one WeChat bot from one QR scan),
// owned by an app and, within it, by an owner the app chose ("user:42").
type Account struct {
	ID          string `json:"id"`
	AppID       string `json:"appId"`
	Owner       string `json:"owner"`
	Channel     string `json:"channel"`
	ExternalID  string `json:"externalId"`
	Credentials string `json:"-"` // as stored (possibly encrypted JSON)
	Status      string `json:"status"`
	SyncCursor  string `json:"-"`
	// LastMessageAt is when the bot last received a message (unix ms, 0 = never).
	LastMessageAt int64 `json:"lastMessageAt"`
	CreatedAt     int64 `json:"createdAt"`
	UpdatedAt     int64 `json:"updatedAt"`
}

const accountCols = `id, app_id, owner, channel, external_id, credentials, status, sync_cursor, last_message_at, created_at, updated_at`

func scanAccount(row interface{ Scan(...any) error }) (*Account, error) {
	var a Account
	if err := row.Scan(&a.ID, &a.AppID, &a.Owner, &a.Channel, &a.ExternalID, &a.Credentials,
		&a.Status, &a.SyncCursor, &a.LastMessageAt, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, scanErr(err)
	}
	return &a, nil
}

// UpsertAccount stores a freshly confirmed bot. The same bot scanned again
// (same channel + external id) is re-bound to the new app/owner with the new
// credentials — the scanner proved they control it. prev is the binding it
// had before (nil when new), so the caller can tell the old app it's gone.
func (s *Store) UpsertAccount(ctx context.Context, a *Account) (prev *Account, err error) {
	now := Now()
	existing, err := scanAccount(s.queryRow(ctx, `SELECT `+accountCols+` FROM accounts WHERE channel = ? AND external_id = ?`,
		a.Channel, a.ExternalID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if existing == nil {
		a.Status, a.CreatedAt, a.UpdatedAt = AccountActive, now, now
		_, err := s.exec(ctx, `INSERT INTO accounts (`+accountCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ID, a.AppID, a.Owner, a.Channel, a.ExternalID, a.Credentials, a.Status, "", 0, now, now)
		return nil, err
	}
	// New credentials mint a new session upstream: start the sync cursor over.
	_, err = s.exec(ctx, `UPDATE accounts SET app_id = ?, owner = ?, credentials = ?, status = ?, sync_cursor = '', updated_at = ? WHERE id = ?`,
		a.AppID, a.Owner, a.Credentials, AccountActive, now, existing.ID)
	if err != nil {
		return nil, err
	}
	a.ID, a.Status, a.CreatedAt, a.UpdatedAt = existing.ID, AccountActive, existing.CreatedAt, now
	return existing, nil
}

// GetAccount loads an account by id (any app; internal use).
func (s *Store) GetAccount(ctx context.Context, id string) (*Account, error) {
	return scanAccount(s.queryRow(ctx, `SELECT `+accountCols+` FROM accounts WHERE id = ?`, id))
}

// GetAppAccount loads an account only if it belongs to appID.
func (s *Store) GetAppAccount(ctx context.Context, appID, id string) (*Account, error) {
	return scanAccount(s.queryRow(ctx, `SELECT `+accountCols+` FROM accounts WHERE id = ? AND app_id = ?`, id, appID))
}

// ListAccounts lists an app's accounts, optionally for one owner, newest first.
func (s *Store) ListAccounts(ctx context.Context, appID, owner string) ([]Account, error) {
	var rows *sql.Rows
	var err error
	if owner != "" {
		rows, err = s.query(ctx, `SELECT `+accountCols+` FROM accounts WHERE app_id = ? AND owner = ? ORDER BY created_at DESC`, appID, owner)
	} else {
		rows, err = s.query(ctx, `SELECT `+accountCols+` FROM accounts WHERE app_id = ? ORDER BY created_at DESC`, appID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// ActiveAccountIDs lists every active account (for the runners), by id.
func (s *Store) ActiveAccountIDs(ctx context.Context) ([]string, error) {
	rows, err := s.query(ctx, `SELECT a.id FROM accounts a JOIN apps p ON p.id = a.app_id
		WHERE a.status = ? AND p.disabled = 0 ORDER BY a.id`, AccountActive)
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

// SetSyncCursor saves a poller's upstream cursor.
func (s *Store) SetSyncCursor(ctx context.Context, id, cursor string) error {
	_, err := s.exec(ctx, `UPDATE accounts SET sync_cursor = ?, updated_at = ? WHERE id = ?`, cursor, Now(), id)
	return err
}

// SetAccountStatus marks an account active / expired.
func (s *Store) SetAccountStatus(ctx context.Context, id, status string) error {
	_, err := s.exec(ctx, `UPDATE accounts SET status = ?, updated_at = ? WHERE id = ?`, status, Now(), id)
	return err
}

// DeleteAccount removes an account and its per-chat state. Its lease is
// dropped so the pod polling it stops on its next renewal.
func (s *Store) DeleteAccount(ctx context.Context, appID, id string) error {
	res, err := s.exec(ctx, `DELETE FROM accounts WHERE id = ? AND app_id = ?`, id, appID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, _ = s.exec(ctx, `DELETE FROM chats WHERE account_id = ?`, id)
	_, _ = s.exec(ctx, `DELETE FROM leases WHERE account_id = ?`, id)
	_, _ = s.exec(ctx, `DELETE FROM links WHERE account_id = ?`, id)
	return nil
}

// SetChatToken remembers the latest upstream reply context for a chat
// (WeChat's context_token), so any pod can reply in it.
func (s *Store) SetChatToken(ctx context.Context, accountID, chatID, token string) error {
	_, err := s.exec(ctx, `INSERT INTO chats (account_id, chat_id, context_token, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (account_id, chat_id) DO UPDATE SET context_token = excluded.context_token, updated_at = excluded.updated_at`,
		accountID, chatID, token, Now())
	return err
}

// ChatToken returns the chat's reply context ("" when unknown).
func (s *Store) ChatToken(ctx context.Context, accountID, chatID string) (string, error) {
	var tok string
	err := s.queryRow(ctx, `SELECT context_token FROM chats WHERE account_id = ? AND chat_id = ?`, accountID, chatID).Scan(&tok)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return tok, err
}
