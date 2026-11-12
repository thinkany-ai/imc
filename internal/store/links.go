package store

import "context"

// Link is a one-time start link on a shared bot (Telegram
// t.me/<bot>?start=<token>). The app mints it for one person with its own
// opaque data; the first chat that opens it claims it, and imc hands the
// data back on that chat's message so the app knows who it is.
type Link struct {
	Token     string
	AppID     string
	AccountID string
	Data      string
	ChatID    string // the chat that claimed it ("" = unused)
	UsedAt    int64
	CreatedAt int64
	ExpiresAt int64
}

// PutLink stores a new link.
func (s *Store) PutLink(ctx context.Context, l *Link) error {
	l.CreatedAt = Now()
	_, err := s.exec(ctx, `INSERT INTO links (token, app_id, account_id, data, chat_id, used_at, created_at, expires_at)
		VALUES (?, ?, ?, ?, '', 0, ?, ?)`,
		l.Token, l.AppID, l.AccountID, l.Data, l.CreatedAt, l.ExpiresAt)
	return err
}

// ClaimLink uses a link for chatID on accountID (of appID): its data, or
// ErrNotFound when it's unknown, expired, for another bot/app, or already
// claimed by a different chat. The conditional update is the claim, so two
// chats racing on one link can't both win; the same chat claiming it again
// (an update replayed after a crash) gets the data again.
func (s *Store) ClaimLink(ctx context.Context, appID, accountID, token, chatID string) (string, error) {
	now := Now()
	if _, err := s.exec(ctx, `UPDATE links SET used_at = ?, chat_id = ?
		WHERE token = ? AND app_id = ? AND account_id = ? AND used_at = 0 AND expires_at > ?`,
		now, chatID, token, appID, accountID, now); err != nil {
		return "", err
	}
	var data string
	err := s.queryRow(ctx, `SELECT data FROM links WHERE token = ? AND app_id = ? AND account_id = ? AND chat_id = ?`,
		token, appID, accountID, chatID).Scan(&data)
	if err != nil {
		return "", scanErr(err)
	}
	return data, nil
}

// PruneLinks deletes links that expired more than a day ago.
func (s *Store) PruneLinks(ctx context.Context) error {
	_, err := s.exec(ctx, `DELETE FROM links WHERE expires_at < ?`, Now()-24*3600_000)
	return err
}
