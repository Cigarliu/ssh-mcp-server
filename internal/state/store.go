// Package state owns the local, multi-process persistent state for sshmcp.
package state

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cigar/sshmcp/internal/fileio"
	"github.com/google/uuid"
	"modernc.org/sqlite"
)

const maxStoredOutputBytes = 16 * 1024

// ConnectionProfile contains server-side connection data. Callers must not
// return this structure directly to MCP clients because it contains targets
// and authentication material.
type ConnectionProfile struct {
	ID             string
	Description    string
	Host           string
	Port           int
	Username       string
	Password       string
	PrivateKeyPath string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// HistoryEntry is a durable record of a command or terminal interaction.
type HistoryEntry struct {
	InstanceID          string
	ID                  int64
	ConnectionID        string
	DescriptionSnapshot string
	Kind                string
	Input               string
	Output              string
	State               string
	ExitCode            *int
	CreatedAt           time.Time
}

// Store is safe for concurrent use by multiple goroutines and SQLite-backed
// processes. WAL allows readers to proceed while another process writes.
type Store struct {
	historyLimit, historyDays int
	historyBytes              int64
	disableHistory            bool
	db                        *sql.DB
	path                      string
	instanceID                string
}

// Open creates the database and applies the small forward-only schema.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("state database path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create state directory: %w", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// Serialize first-use WAL setup and schema migrations across processes.
	lock, err := fileio.Lock(abs+".init.lock", 15*time.Second)
	if err != nil {
		return nil, fmt.Errorf("lock state initialization: %w", err)
	}
	defer lock.Close()
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("create state database: %w", err)
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	// Set connection-local pragmas on every open, including a pool reconnect.
	slash := filepath.ToSlash(abs)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	dsn := url.URL{Scheme: "file", Path: slash, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open state database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	store := &Store{db: db, path: abs, instanceID: uuid.NewString()}
	if err := store.initialize(); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) initialize() error {
	var journal string
	if err := s.db.QueryRow("PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		return fmt.Errorf("enable WAL: %w", err)
	}
	if journal != "wal" {
		return fmt.Errorf("state database requires WAL, got %s", journal)
	}
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS connection_profiles (
			connection_id TEXT PRIMARY KEY,
			description TEXT NOT NULL,
			host TEXT NOT NULL,
			port INTEGER NOT NULL,
			username TEXT NOT NULL,
			password TEXT NOT NULL DEFAULT '',
			private_key_path TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS ssh_host_keys (
			endpoint TEXT PRIMARY KEY,
			algorithm TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			first_seen INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS execution_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			connection_id TEXT NOT NULL,
			description_snapshot TEXT NOT NULL,
			kind TEXT NOT NULL,
			input TEXT NOT NULL,
			output TEXT NOT NULL,
			state TEXT NOT NULL,
			exit_code INTEGER,
			created_at INTEGER NOT NULL,
			FOREIGN KEY (connection_id) REFERENCES connection_profiles(connection_id)
		)`,
		"CREATE INDEX IF NOT EXISTS execution_history_connection_created_idx ON execution_history(connection_id, created_at DESC, id DESC)",
	} {
		if _, err := s.db.Exec(statement); err != nil {
			return fmt.Errorf("initialize state database: %w", err)
		}
	}
	var hasInstance int
	if err := s.db.QueryRow("SELECT count(*) FROM pragma_table_info('execution_history') WHERE name='instance_id'").Scan(&hasInstance); err != nil {
		return err
	}
	if hasInstance == 0 {
		if _, err := s.db.Exec("ALTER TABLE execution_history ADD COLUMN instance_id TEXT NOT NULL DEFAULT ''"); err != nil {
			return fmt.Errorf("migrate history: %w", err)
		}
	}
	return nil
}

var ErrProfileMissing = errors.New("connection profile not found")
var ErrProfileConflict = errors.New("connection_id is already registered; verify the saved target or use a different ID")

// ReserveProfile excludes other first-time registrations only for this ID.
// The OS releases the lock on process exit. Never hold a SQL transaction while dialing SSH.
func (s *Store) ReserveProfile(id string) (io.Closer, error) {
	dir := s.path + ".locks"
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := fileio.Lock(filepath.Join(dir, fmt.Sprintf("%x.lock", sha256.Sum256([]byte(id)))), 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("connection_id %q registration unavailable: %w", id, err)
	}
	_, err = s.GetProfile(id)
	if errors.Is(err, ErrProfileMissing) {
		return lock, nil
	}
	lock.Close()
	if err != nil {
		return nil, err
	}
	return nil, ErrProfileConflict
}

// Retry only SQLite BUSY on a single autocommit statement. Never replay
// shell commands or arbitrary errors whose commit outcome is unknown.
func (s *Store) write(query string, args ...any) (sql.Result, error) {
	for attempt := 0; ; attempt++ {
		res, err := s.db.Exec(query, args...)
		var sqliteErr *sqlite.Error
		if attempt >= 2 || !errors.As(err, &sqliteErr) || sqliteErr.Code()&255 != 5 {
			return res, err
		}
		time.Sleep(time.Duration(1<<attempt) * 25 * time.Millisecond)
	}
}

func (s *Store) Close() error { return s.db.Close() }

// SeedProfiles imports legacy YAML profiles without overwriting profiles that
// were already edited through a newer server instance.
func (s *Store) SeedProfiles(profiles []ConnectionProfile) error {
	if len(profiles) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin profile seed: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UTC().UnixMilli()
	for _, profile := range profiles {
		if strings.TrimSpace(profile.Description) == "" {
			profile.Description = "Saved SSH connection " + profile.ID
		}
		if profile.Port == 0 {
			profile.Port = 22
		}
		res, err := tx.Exec(`INSERT INTO connection_profiles
			(connection_id, description, host, port, username, password, private_key_path, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(connection_id) DO NOTHING`,
			profile.ID, profile.Description, profile.Host, profile.Port, profile.Username,
			profile.Password, profile.PrivateKeyPath, now, now)
		if err != nil {
			return fmt.Errorf("seed profile %q: %w", profile.ID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			var match int
			if err := tx.QueryRow(`SELECT count(*) FROM connection_profiles WHERE connection_id=? AND host=? AND port=? AND username=? AND password=? AND private_key_path=?`, profile.ID, profile.Host, profile.Port, profile.Username, profile.Password, profile.PrivateKeyPath).Scan(&match); err != nil {
				return err
			}
			if match != 1 {
				return fmt.Errorf("YAML connection %q conflicts with saved target or authentication; choose a unique ID or a different state.database_path", profile.ID)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit profile seed: %w", err)
	}
	return nil
}

func (s *Store) GetProfile(id string) (ConnectionProfile, error) {
	row := s.db.QueryRow(`SELECT connection_id, description, host, port, username, password, private_key_path, created_at, updated_at
		FROM connection_profiles WHERE connection_id = ?`, id)
	return scanProfile(row)
}

func (s *Store) ListProfiles() ([]ConnectionProfile, error) {
	rows, err := s.db.Query(`SELECT connection_id, description, host, port, username, password, private_key_path, created_at, updated_at
		FROM connection_profiles ORDER BY connection_id`)
	if err != nil {
		return nil, fmt.Errorf("list connection profiles: %w", err)
	}
	defer rows.Close()
	profiles := make([]ConnectionProfile, 0)
	for rows.Next() {
		profile, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, profile)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate connection profiles: %w", err)
	}
	return profiles, nil
}

func (s *Store) CreateProfile(profile ConnectionProfile) error {
	now := time.Now().UTC()
	if profile.Port == 0 {
		profile.Port = 22
	}
	res, err := s.write(`INSERT INTO connection_profiles
		(connection_id, description, host, port, username, password, private_key_path, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(connection_id) DO NOTHING`,
		profile.ID, profile.Description, profile.Host, profile.Port, profile.Username,
		profile.Password, profile.PrivateKeyPath, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return fmt.Errorf("create connection profile %q: %w", profile.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrProfileConflict
	}
	return nil
}

func (s *Store) DeleteProfile(id string) error {
	result, err := s.write("DELETE FROM connection_profiles WHERE connection_id = ?", id)
	if err != nil {
		return fmt.Errorf("delete connection profile %q: %w", id, err)
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		return fmt.Errorf("connection profile %q not found", id)
	}
	return nil
}

func (s *Store) RecordHistory(entry HistoryEntry) error {
	if s.disableHistory {
		return nil
	}
	if len(entry.Input) > maxStoredOutputBytes {
		entry.Input = entry.Input[:maxStoredOutputBytes] + " [truncated]"
	}
	if len(entry.Output) > maxStoredOutputBytes {
		entry.Output = entry.Output[:maxStoredOutputBytes] + "\n[output truncated by sshmcp]"
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	_, err := s.write(`INSERT INTO execution_history
		(connection_id, description_snapshot, kind, input, output, state, exit_code, created_at, instance_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.ConnectionID, entry.DescriptionSnapshot, entry.Kind, entry.Input,
		entry.Output, entry.State, entry.ExitCode, entry.CreatedAt.UnixMilli(), s.instanceID)
	if err != nil {
		return fmt.Errorf("record execution history: %w", err)
	}
	return s.pruneHistory(entry.ConnectionID)
}

func (s *Store) ListHistory(connectionID string, limit int) ([]HistoryEntry, error) {
	return s.HistoryPage(connectionID, limit, 0, "")
}

func (s *Store) HistoryPage(connectionID string, limit int, before int64, instance string) ([]HistoryEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT id, connection_id, description_snapshot, kind, input, output, state, exit_code, created_at, instance_id
		FROM execution_history WHERE connection_id=? AND (?=0 OR id<?) AND (?='' OR instance_id=?) ORDER BY id DESC LIMIT ?`, connectionID, before, before, instance, instance, limit)
	if err != nil {
		return nil, fmt.Errorf("list execution history: %w", err)
	}
	defer rows.Close()
	entries := make([]HistoryEntry, 0)
	for rows.Next() {
		var entry HistoryEntry
		var createdAt int64
		if err := rows.Scan(&entry.ID, &entry.ConnectionID, &entry.DescriptionSnapshot, &entry.Kind,
			&entry.Input, &entry.Output, &entry.State, &entry.ExitCode, &createdAt, &entry.InstanceID); err != nil {
			return nil, fmt.Errorf("scan execution history: %w", err)
		}
		entry.CreatedAt = time.UnixMilli(createdAt).UTC()
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate execution history: %w", err)
	}
	return entries, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProfile(row rowScanner) (ConnectionProfile, error) {
	var profile ConnectionProfile
	var createdAt, updatedAt int64
	if err := row.Scan(&profile.ID, &profile.Description, &profile.Host, &profile.Port, &profile.Username,
		&profile.Password, &profile.PrivateKeyPath, &createdAt, &updatedAt); err != nil {
		if err == sql.ErrNoRows {
			return ConnectionProfile{}, ErrProfileMissing
		}
		return ConnectionProfile{}, fmt.Errorf("scan connection profile: %w", err)
	}
	profile.CreatedAt = time.UnixMilli(createdAt).UTC()
	profile.UpdatedAt = time.UnixMilli(updatedAt).UTC()
	return profile, nil
}

// ConfigureHistory is called once at startup. Zero preserves legacy records.
func (s *Store) ConfigureHistory(limit, days int, budget int64, disabled bool) {
	s.historyLimit, s.historyDays, s.historyBytes, s.disableHistory = limit, days, budget, disabled
}

func (s *Store) pruneHistory(id string) error {
	if s.historyLimit > 0 {
		if _, e := s.write(`DELETE FROM execution_history WHERE connection_id=? AND id <= (SELECT id FROM execution_history WHERE connection_id=? ORDER BY id DESC LIMIT 1 OFFSET ?)`, id, id, s.historyLimit); e != nil {
			return e
		}
	}
	if s.historyDays > 0 {
		if _, e := s.write("DELETE FROM execution_history WHERE connection_id=? AND created_at<?", id, time.Now().AddDate(0, 0, -s.historyDays).UnixMilli()); e != nil {
			return e
		}
	}
	if s.historyBytes > 0 {
		_, e := s.write(`DELETE FROM execution_history WHERE id IN (SELECT id FROM (SELECT id,SUM(length(CAST(input AS BLOB))+length(CAST(output AS BLOB))) OVER (ORDER BY id DESC) AS bytes FROM execution_history WHERE connection_id=?) WHERE bytes>?)`, id, s.historyBytes)
		return e
	}
	return nil
}
