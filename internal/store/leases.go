package store

import "context"

// Leases make each account's upstream connection a cluster-wide
// singleton: only the pod holding an account's lease polls it (two pollers
// would deliver every message twice). Pods heartbeat so each can take a
// fair share of the accounts.

// Heartbeat records that pod is alive.
func (s *Store) Heartbeat(ctx context.Context, pod string) error {
	_, err := s.exec(ctx, `INSERT INTO pods (id, heartbeat_at) VALUES (?, ?)
		ON CONFLICT (id) DO UPDATE SET heartbeat_at = excluded.heartbeat_at`, pod, Now())
	return err
}

// RemovePod drops a pod's heartbeat (clean shutdown).
func (s *Store) RemovePod(ctx context.Context, pod string) error {
	_, err := s.exec(ctx, `DELETE FROM pods WHERE id = ?`, pod)
	return err
}

// LivePods counts pods that heartbeat within staleMs.
func (s *Store) LivePods(ctx context.Context, staleMs int64) (int, error) {
	var n int
	err := s.queryRow(ctx, `SELECT COUNT(*) FROM pods WHERE heartbeat_at > ?`, Now()-staleMs).Scan(&n)
	return n, err
}

// AcquireLease takes (or renews) accountID's lease for holder until
// now+ttlMs. False when another live holder has it.
func (s *Store) AcquireLease(ctx context.Context, accountID, holder string, ttlMs int64) (bool, error) {
	now := Now()
	if _, err := s.exec(ctx, `INSERT INTO leases (account_id, holder, expires_at) VALUES (?, ?, 0)
		ON CONFLICT (account_id) DO NOTHING`, accountID, holder); err != nil {
		return false, err
	}
	res, err := s.exec(ctx, `UPDATE leases SET holder = ?, expires_at = ?
		WHERE account_id = ? AND (holder = ? OR expires_at < ?)`, holder, now+ttlMs, accountID, holder, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ReleaseLease gives a lease up so another pod can take it at once.
func (s *Store) ReleaseLease(ctx context.Context, accountID, holder string) error {
	_, err := s.exec(ctx, `UPDATE leases SET expires_at = 0 WHERE account_id = ? AND holder = ?`, accountID, holder)
	return err
}

// ReleaseAllLeases expires every lease immediately (used on startup by the
// single-node `imc sidecar` process so bots resume polling at once after a crash).
func (s *Store) ReleaseAllLeases(ctx context.Context) error {
	_, err := s.exec(ctx, `UPDATE leases SET expires_at = 0`)
	return err
}

// FreeAccounts lists active accounts whose lease is free or expired.
func (s *Store) FreeAccounts(ctx context.Context, limit int) ([]string, error) {
	rows, err := s.query(ctx, `SELECT a.id FROM accounts a
		JOIN apps p ON p.id = a.app_id
		LEFT JOIN leases l ON l.account_id = a.id
		WHERE a.status = ? AND p.disabled = 0 AND (l.account_id IS NULL OR l.expires_at < ?)
		ORDER BY a.id LIMIT ?`, AccountActive, Now(), limit)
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
