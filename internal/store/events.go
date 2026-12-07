package store

import (
	"context"
)

// Event statuses.
const (
	EventPending   = "pending"
	EventDelivered = "delivered"
	EventFailed    = "failed" // gave up after the retry schedule
)

// Event is one outbox row: a webhook to deliver to an app. Events sharing a
// SeqKey (one chat) are delivered strictly in order; a failing event holds
// back only its own chat.
type Event struct {
	Seq           int64
	ID            string
	AppID         string
	Type          string
	SeqKey        string
	DedupeKey     string // "" = none; otherwise unique (upstream message id)
	Payload       string
	Attempts      int
	NextAttemptAt int64
	CreatedAt     int64
}

// AddEvent queues an event. With a DedupeKey already queued it is a no-op
// and returns false (the upstream redelivered a message, or two pods both
// polled it during a lease handover).
func (s *Store) AddEvent(ctx context.Context, e *Event) (bool, error) {
	now := Now()
	e.CreatedAt, e.NextAttemptAt = now, now
	var dedupe any
	if e.DedupeKey != "" {
		dedupe = e.DedupeKey
	}
	res, err := s.exec(ctx, `INSERT INTO events (id, app_id, type, seq_key, dedupe_key, payload, status, next_attempt_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (dedupe_key) DO NOTHING`,
		e.ID, e.AppID, e.Type, e.SeqKey, dedupe, e.Payload, EventPending, now, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ClaimEvents claims up to limit due events for worker until untilMs: the
// oldest pending event of each chat whose earlier events are all done.
// Concurrent claimers (other pods) never get the same row.
func (s *Store) ClaimEvents(ctx context.Context, worker string, untilMs int64, limit int) ([]Event, error) {
	now := Now()
	_, err := s.exec(ctx, `UPDATE events SET claimed_by = ?, claimed_until = ?
		WHERE seq IN (
			SELECT e.seq FROM events e
			WHERE e.status = ? AND e.next_attempt_at <= ? AND e.claimed_until < ?
			AND NOT EXISTS (
				SELECT 1 FROM events p WHERE p.seq_key = e.seq_key AND p.status = ? AND p.seq < e.seq
			)
			ORDER BY e.seq LIMIT ?
		) AND status = ? AND claimed_until < ?`,
		worker, untilMs, EventPending, now, now, EventPending, limit, EventPending, now)
	if err != nil {
		return nil, err
	}
	rows, err := s.query(ctx, `SELECT seq, id, app_id, type, seq_key, COALESCE(dedupe_key, ''), payload, attempts, next_attempt_at, created_at
		FROM events WHERE claimed_by = ? AND claimed_until = ? AND status = ? ORDER BY seq`, worker, untilMs, EventPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.Seq, &e.ID, &e.AppID, &e.Type, &e.SeqKey, &e.DedupeKey, &e.Payload,
			&e.Attempts, &e.NextAttemptAt, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// MarkDelivered records a successful delivery.
func (s *Store) MarkDelivered(ctx context.Context, seq int64) error {
	_, err := s.exec(ctx, `UPDATE events SET status = ?, delivered_at = ?, attempts = attempts + 1, claimed_until = 0, last_error = ''
		WHERE seq = ?`, EventDelivered, Now(), seq)
	return err
}

// MarkRetry schedules another attempt at nextMs, or fails the event for good
// when nextMs is 0.
func (s *Store) MarkRetry(ctx context.Context, seq int64, nextMs int64, lastErr string) error {
	if len(lastErr) > 500 {
		lastErr = lastErr[:500]
	}
	status := EventPending
	if nextMs == 0 {
		status = EventFailed
	}
	_, err := s.exec(ctx, `UPDATE events SET status = ?, attempts = attempts + 1, next_attempt_at = ?, claimed_until = 0, last_error = ?
		WHERE seq = ?`, status, nextMs, lastErr, seq)
	return err
}

// ClaimAppEvents claims up to limit due events belonging to appID for worker
// until untilMs, preserving strict per-chat (seq_key) ordering. Used by the
// SSE event stream (/v1/events/stream) for local sidecar and pull consumers.
func (s *Store) ClaimAppEvents(ctx context.Context, appID, worker string, untilMs int64, limit int) ([]Event, error) {
	now := Now()
	_, err := s.exec(ctx, `UPDATE events SET claimed_by = ?, claimed_until = ?
		WHERE seq IN (
			SELECT e.seq FROM events e
			WHERE e.app_id = ? AND e.status = ? AND e.next_attempt_at <= ? AND e.claimed_until < ?
			AND NOT EXISTS (
				SELECT 1 FROM events p WHERE p.seq_key = e.seq_key AND p.status = ? AND p.seq < e.seq
			)
			ORDER BY e.seq LIMIT ?
		) AND app_id = ? AND status = ? AND claimed_until < ?`,
		worker, untilMs, appID, EventPending, now, now, EventPending, limit, appID, EventPending, now)
	if err != nil {
		return nil, err
	}
	rows, err := s.query(ctx, `SELECT seq, id, app_id, type, seq_key, COALESCE(dedupe_key, ''), payload, attempts, next_attempt_at, created_at
		FROM events WHERE app_id = ? AND claimed_by = ? AND claimed_until = ? AND status = ? ORDER BY seq`,
		appID, worker, untilMs, EventPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.Seq, &e.ID, &e.AppID, &e.Type, &e.SeqKey, &e.DedupeKey, &e.Payload,
			&e.Attempts, &e.NextAttemptAt, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// AckAppEvent marks an app's event as delivered (idempotent if already delivered).
func (s *Store) AckAppEvent(ctx context.Context, appID, id string) (bool, error) {
	res, err := s.exec(ctx, `UPDATE events SET status = ?, delivered_at = ?, attempts = attempts + 1, claimed_until = 0, last_error = ''
		WHERE id = ? AND app_id = ? AND status = ?`, EventDelivered, Now(), id, appID, EventPending)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return true, nil
	}
	// Check whether it exists at all (already delivered is idempotent OK).
	var status string
	if err := s.queryRow(ctx, `SELECT status FROM events WHERE id = ? AND app_id = ?`, id, appID).Scan(&status); err != nil {
		return false, scanErr(err)
	}
	return status == EventDelivered, nil
}

// NackAppEvent releases a claimed event so it can be retried after delayMs.
func (s *Store) NackAppEvent(ctx context.Context, appID, id string, delayMs int64, lastErr string) (bool, error) {
	if len(lastErr) > 500 {
		lastErr = lastErr[:500]
	}
	nextAt := Now()
	if delayMs > 0 {
		nextAt += delayMs
	}
	res, err := s.exec(ctx, `UPDATE events SET attempts = attempts + 1, next_attempt_at = ?, claimed_until = 0, last_error = ?
		WHERE id = ? AND app_id = ? AND status = ?`, nextAt, lastErr, id, appID, EventPending)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ReleaseClaimedEvents immediately releases pending claims held by worker
// (called when an SSE stream closes so a reconnecting consumer sees them right away).
func (s *Store) ReleaseClaimedEvents(ctx context.Context, worker string) error {
	_, err := s.exec(ctx, `UPDATE events SET claimed_until = 0 WHERE claimed_by = ? AND status = ?`, worker, EventPending)
	return err
}

// PruneEvents deletes delivered/failed events older than beforeMs.
func (s *Store) PruneEvents(ctx context.Context, beforeMs int64) error {
	_, err := s.exec(ctx, `DELETE FROM events WHERE status <> ? AND created_at < ?`, EventPending, beforeMs)
	return err
}

// EventStats counts an app's events by status (ops visibility).
func (s *Store) EventStats(ctx context.Context, appID string) (map[string]int, error) {
	rows, err := s.query(ctx, `SELECT status, COUNT(*) FROM events WHERE app_id = ? GROUP BY status`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// Media is a stored attachment: inbound files the app downloads, or
// outbound uploads it references when sending.
type Media struct {
	ID          string `json:"id"`
	AppID       string `json:"-"`
	AccountID   string `json:"-"`
	ContentType string `json:"contentType"`
	Filename    string `json:"filename,omitempty"`
	Size        int64  `json:"size"`
	Data        []byte `json:"-"`
	ExpiresAt   int64  `json:"expiresAt"`
}

// PutMedia stores bytes until expiresAt.
func (s *Store) PutMedia(ctx context.Context, m *Media) error {
	m.Size = int64(len(m.Data))
	_, err := s.exec(ctx, `INSERT INTO media (id, app_id, account_id, content_type, filename, size, data, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.AppID, m.AccountID, m.ContentType, m.Filename, m.Size, m.Data, Now(), m.ExpiresAt)
	return err
}

// GetMedia loads an app's unexpired media.
func (s *Store) GetMedia(ctx context.Context, appID, id string) (*Media, error) {
	var m Media
	err := s.queryRow(ctx, `SELECT id, app_id, account_id, content_type, filename, size, data, expires_at
		FROM media WHERE id = ? AND app_id = ? AND expires_at > ?`, id, appID, Now()).
		Scan(&m.ID, &m.AppID, &m.AccountID, &m.ContentType, &m.Filename, &m.Size, &m.Data, &m.ExpiresAt)
	if err != nil {
		return nil, scanErr(err)
	}
	return &m, nil
}

// PruneMedia deletes expired media.
func (s *Store) PruneMedia(ctx context.Context) error {
	_, err := s.exec(ctx, `DELETE FROM media WHERE expires_at < ?`, Now())
	return err
}

// LoginSession is an in-flight QR login, shared by all pods (the app may
// poll any of them).
type LoginSession struct {
	ID        string
	AppID     string
	Owner     string
	Channel   string
	QRCode    string
	QRCodeImg string
	Status    string
	AccountID string
	CreatedAt int64
	ExpiresAt int64
}

// PutLogin stores a new login session.
func (s *Store) PutLogin(ctx context.Context, l *LoginSession) error {
	l.CreatedAt = Now()
	_, err := s.exec(ctx, `INSERT INTO login_sessions (id, app_id, owner, channel, qrcode, qrcode_img, status, account_id, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.ID, l.AppID, l.Owner, l.Channel, l.QRCode, l.QRCodeImg, l.Status, l.AccountID, l.CreatedAt, l.ExpiresAt)
	return err
}

// GetLogin loads an app's login session.
func (s *Store) GetLogin(ctx context.Context, appID, id string) (*LoginSession, error) {
	var l LoginSession
	err := s.queryRow(ctx, `SELECT id, app_id, owner, channel, qrcode, qrcode_img, status, account_id, created_at, expires_at
		FROM login_sessions WHERE id = ? AND app_id = ?`, id, appID).
		Scan(&l.ID, &l.AppID, &l.Owner, &l.Channel, &l.QRCode, &l.QRCodeImg, &l.Status, &l.AccountID, &l.CreatedAt, &l.ExpiresAt)
	if err != nil {
		return nil, scanErr(err)
	}
	return &l, nil
}

// FinishLogin moves a pending session to a final status exactly once
// (two pods polling the same confirmed QR must not both create it). False
// when another poll already finished it.
func (s *Store) FinishLogin(ctx context.Context, id, status, accountID string) (bool, error) {
	res, err := s.exec(ctx, `UPDATE login_sessions SET status = ?, account_id = ? WHERE id = ? AND status IN ('wait', 'scaned')`,
		status, accountID, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// SetLoginStatus records an intermediate status (wait → scaned).
func (s *Store) SetLoginStatus(ctx context.Context, id, status string) error {
	_, err := s.exec(ctx, `UPDATE login_sessions SET status = ? WHERE id = ? AND status IN ('wait', 'scaned')`, status, id)
	return err
}

// PruneLogins deletes sessions that expired more than an hour ago.
func (s *Store) PruneLogins(ctx context.Context) error {
	_, err := s.exec(ctx, `DELETE FROM login_sessions WHERE expires_at < ?`, Now()-3600_000)
	return err
}
