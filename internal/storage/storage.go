package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound = errors.New("link not found")
	ErrConflict = errors.New("code already exists")
)

const base62Chars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

type Link struct {
	ID          int64      `json:"id"`
	Code        string     `json:"code"`
	URL         string     `json:"url"`
	Visits      int        `json:"visits"`
	LastVisitAt *time.Time `json:"last_visit_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

type LinkStats struct {
	Code        string     `json:"code"`
	Visits      int        `json:"visits"`
	LastVisitAt *time.Time `json:"last_visit_at"`
}

type Storage struct {
	db *sql.DB
}

func New(dbPath string) (*Storage, error) {
	dir := filepath.Dir(dbPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("create db directory: %w", err)
		}
	}

	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	db.SetMaxOpenConns(1)

	s := &Storage{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	return s, nil
}

func (s *Storage) migrate() error {
	query := `
	CREATE TABLE IF NOT EXISTS links (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		code TEXT NOT NULL UNIQUE,
		url TEXT NOT NULL,
		visits INTEGER NOT NULL DEFAULT 0,
		last_visit_at DATETIME NULL,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_links_code ON links(code);
	`
	_, err := s.db.Exec(query)
	return err
}

func GenerateCode(length int) (string, error) {
	ret := make([]byte, length)
	charLen := big.NewInt(int64(len(base62Chars)))
	for i := 0; i < length; i++ {
		num, err := rand.Int(rand.Reader, charLen)
		if err != nil {
			return "", err
		}
		ret[i] = base62Chars[num.Int64()]
	}
	return string(ret), nil
}

func (s *Storage) CreateLink(targetURL, customCode string) (*Link, error) {
	code := customCode
	if code == "" {
		for i := 0; i < 5; i++ {
			c, err := GenerateCode(7)
			if err != nil {
				return nil, fmt.Errorf("generate code: %w", err)
			}
			link, err := s.insertLink(targetURL, c)
			if err == nil {
				return link, nil
			}
			if !errors.Is(err, ErrConflict) {
				return nil, err
			}
		}
		return nil, fmt.Errorf("failed to generate unique code after retries")
	}

	return s.insertLink(targetURL, code)
}

func (s *Storage) insertLink(targetURL, code string) (*Link, error) {
	query := `
	INSERT INTO links (code, url, visits, created_at)
	VALUES (?, ?, 0, CURRENT_TIMESTAMP)
	RETURNING id, code, url, visits, last_visit_at, created_at;
	`
	var link Link
	err := s.db.QueryRow(query, code, targetURL).Scan(
		&link.ID,
		&link.Code,
		&link.URL,
		&link.Visits,
		&link.LastVisitAt,
		&link.CreatedAt,
	)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("insert link: %w", err)
	}
	return &link, nil
}

func (s *Storage) GetAndTrackLink(ctx context.Context, code string) (string, error) {
	var targetURL string
	query := `
	UPDATE links
	SET visits = visits + 1, last_visit_at = CURRENT_TIMESTAMP
	WHERE code = ?
	RETURNING url;
	`
	err := s.db.QueryRowContext(ctx, query, code).Scan(&targetURL)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("track link visit: %w", err)
	}
	return targetURL, nil
}

func (s *Storage) GetLinkStats(ctx context.Context, code string) (*LinkStats, error) {
	query := `
	SELECT code, visits, last_visit_at
	FROM links
	WHERE code = ?;
	`
	var stats LinkStats
	err := s.db.QueryRowContext(ctx, query, code).Scan(
		&stats.Code,
		&stats.Visits,
		&stats.LastVisitAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get link stats: %w", err)
	}
	return &stats, nil
}

func (s *Storage) Reset() error {
	_, err := s.db.Exec(`DELETE FROM links; DELETE FROM sqlite_sequence WHERE name = 'links'; VACUUM;`)
	return err
}

func (s *Storage) Close() error {
	return s.db.Close()
}

func (s *Storage) ListLinks(ctx context.Context) ([]Link, error) {
	query := `
	SELECT id, code, url, visits, last_visit_at, created_at
	FROM links
	ORDER BY created_at DESC, id ASC;
	`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list links: %w", err)
	}
	defer rows.Close()

	links := make([]Link, 0)
	for rows.Next() {
		var link Link
		if err := rows.Scan(
			&link.ID,
			&link.Code,
			&link.URL,
			&link.Visits,
			&link.LastVisitAt,
			&link.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan link: %w", err)
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate links: %w", err)
	}
	return links, nil
}

func (s *Storage) DeleteLink(ctx context.Context, code string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM links WHERE code = ?;`, code)
	if err != nil {
		return fmt.Errorf("delete link: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected on delete: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}