package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

type Row struct {
	Fingerprint string
	Notified    bool
	Matched     bool
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("opening sqlite db %q: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("connecting to sqlite db %q: %w", path, err)
	}
	// SQLite only allows one writer at a time; this app is single-process
	// and single-goroutine for DB access, but WAL avoids "database is
	// locked" errors if a previous run's connection lingers.
	if _, err := db.Exec(`PRAGMA journal_mode=WAL;`); err != nil {
		return nil, fmt.Errorf("setting WAL mode: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS seen_messages (
	fingerprint TEXT PRIMARY KEY,
	channel     TEXT NOT NULL,
	preview     TEXT,
	message_ts  TEXT,
	first_seen  DATETIME NOT NULL,
	notified    INTEGER NOT NULL DEFAULT 0,
	matched     INTEGER NOT NULL DEFAULT 0
);
`)
	return err
}

func (s *Store) Close() error {
	return s.db.Close()
}

// Fingerprint builds a stable identifier for a message. If the Slack
// message timestamp was extracted reliably, channel+ts is used (best case:
// survives text edits). Otherwise it falls back to a hash of the channel and
// normalized text, which is stable across scans as long as the message text
// itself doesn't change.
func Fingerprint(channel, ts, text string) string {
	var basis string
	if ts != "" {
		basis = channel + "|ts|" + ts
	} else {
		basis = channel + "|text|" + strings.TrimSpace(strings.ToLower(text))
	}
	sum := sha256.Sum256([]byte(basis))
	return hex.EncodeToString(sum[:])
}

// SeeMessage records the message if it hasn't been seen before. It returns
// the row's current state (which already existed if the message was seen on
// a prior scan) so the caller can decide whether matching/notifying is still
// needed.
func (s *Store) SeeMessage(fingerprint, channel, preview, ts string) (Row, error) {
	_, err := s.db.Exec(
		`INSERT OR IGNORE INTO seen_messages (fingerprint, channel, preview, message_ts, first_seen, notified, matched)
		 VALUES (?, ?, ?, ?, ?, 0, 0)`,
		fingerprint, channel, preview, ts, time.Now().UTC().Format(time.RFC3339),
	)
	if err != nil {
		return Row{}, fmt.Errorf("inserting seen_messages: %w", err)
	}

	var notified, matched int
	row := s.db.QueryRow(`SELECT notified, matched FROM seen_messages WHERE fingerprint = ?`, fingerprint)
	if err := row.Scan(&notified, &matched); err != nil {
		return Row{}, fmt.Errorf("reading back seen_messages row: %w", err)
	}
	return Row{Fingerprint: fingerprint, Notified: notified != 0, Matched: matched != 0}, nil
}

// MarkHandled marks a message as fully processed so future scans skip it.
// matched records whether it was a keyword match (for inspection/debugging),
// notified=true means "don't try to act on this again".
func (s *Store) MarkHandled(fingerprint string, matched bool) error {
	_, err := s.db.Exec(
		`UPDATE seen_messages SET notified = 1, matched = ? WHERE fingerprint = ?`,
		boolToInt(matched), fingerprint,
	)
	return err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
