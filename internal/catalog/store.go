package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound     = errors.New("manga not found")
	ErrInvalidInput = errors.New("invalid input")
)

type Manga struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Author        string `json:"author"`
	Genres        string `json:"genres"`
	Status        string `json:"status"`
	TotalChapters int32  `json:"total_chapters"`
	Description   string `json:"description"`
}

type Store struct {
	db *sql.DB
}

func NewStore(dbPath string) (*Store, error) {
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("mkdir db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open catalog sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	schema := `
	CREATE TABLE IF NOT EXISTS manga (
		id TEXT PRIMARY KEY,
		title TEXT NOT NULL,
		author TEXT NOT NULL,
		genres TEXT NOT NULL,
		status TEXT NOT NULL,
		total_chapters INTEGER NOT NULL CHECK(total_chapters >= 0),
		description TEXT NOT NULL
	);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init catalog schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

// SeedIfEmpty imports manga records from seedPath only if the manga table currently has 0 rows.
func (s *Store) SeedIfEmpty(ctx context.Context, seedPath string) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manga`).Scan(&count); err != nil {
		return 0, err
	}
	if count > 0 {
		return 0, nil
	}

	raw, err := os.ReadFile(seedPath)
	if err != nil {
		return 0, fmt.Errorf("read seed file %s: %w", seedPath, err)
	}
	var items []Manga
	if err := json.Unmarshal(raw, &items); err != nil {
		return 0, fmt.Errorf("parse seed json: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO manga (id, title, author, genres, status, total_chapters, description)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	for _, m := range items {
		if _, err := stmt.ExecContext(ctx, m.ID, m.Title, m.Author, m.Genres, m.Status, m.TotalChapters, m.Description); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(items), nil
}

func (s *Store) SearchManga(ctx context.Context, query string) ([]Manga, error) {
	q := "%" + strings.ToLower(strings.TrimSpace(query)) + "%"
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, title, author, genres, status, total_chapters, description
		FROM manga
		WHERE LOWER(title) LIKE ? OR LOWER(author) LIKE ? OR LOWER(genres) LIKE ? OR LOWER(id) LIKE ?
		ORDER BY title ASC
	`, q, q, q, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Manga
	for rows.Next() {
		var m Manga
		if err := rows.Scan(&m.ID, &m.Title, &m.Author, &m.Genres, &m.Status, &m.TotalChapters, &m.Description); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) GetManga(ctx context.Context, id string) (Manga, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Manga{}, ErrInvalidInput
	}
	var m Manga
	err := s.db.QueryRowContext(ctx, `
		SELECT id, title, author, genres, status, total_chapters, description
		FROM manga WHERE id = ?
	`, id).Scan(&m.ID, &m.Title, &m.Author, &m.Genres, &m.Status, &m.TotalChapters, &m.Description)
	if errors.Is(err, sql.ErrNoRows) {
		return Manga{}, ErrNotFound
	}
	return m, err
}

func (s *Store) UpdateChapters(ctx context.Context, id string, totalChapters int32) (Manga, error) {
	id = strings.TrimSpace(id)
	if id == "" || totalChapters < 0 {
		return Manga{}, ErrInvalidInput
	}
	res, err := s.db.ExecContext(ctx, `UPDATE manga SET total_chapters = ? WHERE id = ?`, totalChapters, id)
	if err != nil {
		return Manga{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Manga{}, err
	}
	if affected == 0 {
		return Manga{}, ErrNotFound
	}
	return s.GetManga(ctx, id)
}
