package state

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// HostKey returns an empty type only when the endpoint has no binding.
func (s *Store) HostKey(ctx context.Context, endpoint string) (algorithm, fingerprint string, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT algorithm, fingerprint FROM ssh_host_keys WHERE endpoint = ?", endpoint).Scan(&algorithm, &fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err == nil && (algorithm == "" || fingerprint == "") {
		err = errors.New("invalid SSH host binding")
	}
	return
}

// BindHostKey never replaces a key. Across simultaneous first connections,
// the unique endpoint selects one winner before either client authenticates.
func (s *Store) BindHostKey(ctx context.Context, endpoint, algorithm, fingerprint string) (string, string, error) {
	if endpoint == "" || algorithm == "" || fingerprint == "" {
		return "", "", errors.New("empty SSH host binding")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO ssh_host_keys(endpoint, algorithm, fingerprint, first_seen)
        VALUES(?, ?, ?, ?) ON CONFLICT(endpoint) DO NOTHING`, endpoint, algorithm, fingerprint, time.Now().Unix())
	if err != nil {
		return "", "", err
	}
	return s.HostKey(ctx, endpoint)
}
