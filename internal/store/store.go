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

// Category records *why* a message ended up matched or excluded, so the
// daily digest can break exclusions down (location-locked vs. other) instead
// of just reporting a yes/no match.
type Category string

const (
	CategoryMatched         Category = "matched"
	CategoryLocationExclude Category = "location_excluded"
	CategoryNegative        Category = "negative_excluded"
	CategoryBelowThreshold  Category = "below_threshold"
)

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
	if _, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS seen_messages (
	fingerprint TEXT PRIMARY KEY,
	channel     TEXT NOT NULL,
	preview     TEXT,
	message_ts  TEXT,
	first_seen  DATETIME NOT NULL,
	notified    INTEGER NOT NULL DEFAULT 0,
	matched     INTEGER NOT NULL DEFAULT 0
);
`); err != nil {
		return err
	}

	hasCategory, err := s.hasColumn("seen_messages", "category")
	if err != nil {
		return err
	}
	if !hasCategory {
		if _, err := s.db.Exec(`ALTER TABLE seen_messages ADD COLUMN category TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("adding category column: %w", err)
		}
	}
	return nil
}

func (s *Store) hasColumn(table, column string) (bool, error) {
	rows, err := s.db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, fmt.Errorf("reading table_info for %q: %w", table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, fmt.Errorf("scanning table_info for %q: %w", table, err)
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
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
// category records why (matched, or which kind of exclusion) for the daily
// digest; notified=true means "don't try to act on this again".
func (s *Store) MarkHandled(fingerprint string, category Category) error {
	_, err := s.db.Exec(
		`UPDATE seen_messages SET notified = 1, matched = ?, category = ? WHERE fingerprint = ?`,
		boolToInt(category == CategoryMatched), string(category), fingerprint,
	)
	return err
}

// Digest summarizes every message first seen at or after since, broken down
// by category, plus the channel+preview of every location-excluded message
// so the user can review what's being filtered out for that reason.
type Digest struct {
	Total            int
	Matched          int
	LocationExcluded int
	NegativeExcluded int
	BelowThreshold   int
	LocationPosts    []DigestPost
}

type DigestPost struct {
	Channel string
	Preview string
}

func (s *Store) Digest(since time.Time) (Digest, error) {
	rows, err := s.db.Query(
		`SELECT channel, preview, category FROM seen_messages WHERE first_seen >= ?`,
		since.UTC().Format(time.RFC3339),
	)
	if err != nil {
		return Digest{}, fmt.Errorf("querying digest: %w", err)
	}
	defer rows.Close()

	var d Digest
	for rows.Next() {
		var channel, preview, category string
		if err := rows.Scan(&channel, &preview, &category); err != nil {
			return Digest{}, fmt.Errorf("scanning digest row: %w", err)
		}
		d.Total++
		switch Category(category) {
		case CategoryMatched:
			d.Matched++
		case CategoryLocationExclude:
			d.LocationExcluded++
			d.LocationPosts = append(d.LocationPosts, DigestPost{Channel: channel, Preview: preview})
		case CategoryNegative:
			d.NegativeExcluded++
		case CategoryBelowThreshold:
			d.BelowThreshold++
		}
	}
	return d, rows.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
