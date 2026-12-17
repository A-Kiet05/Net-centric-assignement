package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrUserExists      = errors.New("username already exists")
	ErrUserNotFound    = errors.New("user not found")
	ErrLibraryExists   = errors.New("manga already in library")
	ErrLibraryNotFound = errors.New("library entry not found")
	ErrInvalidStatus   = errors.New("invalid library status")
)

type User struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	CreatedAt    time.Time `json:"created_at"`
}

type LibraryEntry struct {
	ID             int64     `json:"id"`
	UserID         int64     `json:"user_id"`
	MangaID        string    `json:"manga_id"`
	Title          string    `json:"title,omitempty"`
	TotalChapters  int32     `json:"total_chapters,omitempty"`
	Status         string    `json:"status"`
	CurrentChapter int32     `json:"current_chapter"`
	UpdatedAt      time.Time `json:"updated_at"`
	Version        int64     `json:"version"`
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
		return nil, fmt.Errorf("open backend sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	schema := `
	PRAGMA foreign_keys = ON;
	CREATE TABLE IF NOT EXISTS users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL UNIQUE,
		password_hash TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT 'user',
		created_at DATETIME NOT NULL
	);
	CREATE TABLE IF NOT EXISTS user_library (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		manga_id TEXT NOT NULL,
		status TEXT NOT NULL CHECK(status IN ('plan-to-read', 'reading', 'completed')),
		current_chapter INTEGER NOT NULL DEFAULT 0 CHECK(current_chapter >= 0),
		updated_at DATETIME NOT NULL,
		version INTEGER NOT NULL DEFAULT 1,
		UNIQUE(user_id, manga_id),
		FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
	);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init backend schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func IsValidStatus(status string) bool {
	switch status {
	case "plan-to-read", "reading", "completed":
		return true
	default:
		return false
	}
}

func (s *Store) CreateUser(ctx context.Context, username, passwordHash, role string) (User, error) {
	username = strings.TrimSpace(username)
	if role == "" {
		role = "user"
	}
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO users (username, password_hash, role, created_at)
		VALUES (?, ?, ?, ?)
	`, username, passwordHash, role, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return User{}, ErrUserExists
		}
		return User{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return User{}, err
	}
	return User{
		ID:        id,
		Username:  username,
		Role:      role,
		CreatedAt: now,
	}, nil
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, created_at
		FROM users WHERE username = ?
	`, strings.TrimSpace(username)).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	return u, err
}

func (s *Store) ListLibrary(ctx context.Context, userID int64) ([]LibraryEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, manga_id, status, current_chapter, updated_at, version
		FROM user_library
		WHERE user_id = ?
		ORDER BY updated_at DESC, id DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]LibraryEntry, 0)
	for rows.Next() {
		var e LibraryEntry
		if err := rows.Scan(&e.ID, &e.UserID, &e.MangaID, &e.Status, &e.CurrentChapter, &e.UpdatedAt, &e.Version); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) AddToLibrary(ctx context.Context, userID int64, mangaID, status string) (LibraryEntry, error) {
	if status == "" {
		status = "plan-to-read"
	}
	if !IsValidStatus(status) {
		return LibraryEntry{}, ErrInvalidStatus
	}
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO user_library (user_id, manga_id, status, current_chapter, updated_at, version)
		VALUES (?, ?, ?, 0, ?, 1)
	`, userID, mangaID, status, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return LibraryEntry{}, ErrLibraryExists
		}
		return LibraryEntry{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return LibraryEntry{}, err
	}
	return LibraryEntry{
		ID:             id,
		UserID:         userID,
		MangaID:        mangaID,
		Status:         status,
		CurrentChapter: 0,
		UpdatedAt:      now,
		Version:        1,
	}, nil
}

func (s *Store) UpdateProgress(ctx context.Context, userID int64, mangaID string, chapter int32, status string) (LibraryEntry, error) {
	if status != "" && !IsValidStatus(status) {
		return LibraryEntry{}, ErrInvalidStatus
	}
	now := time.Now().UTC()

	var res sql.Result
	var err error
	if status != "" {
		res, err = s.db.ExecContext(ctx, `
			UPDATE user_library
			SET current_chapter = ?, status = ?, updated_at = ?, version = version + 1
			WHERE user_id = ? AND manga_id = ?
		`, chapter, status, now, userID, mangaID)
	} else {
		res, err = s.db.ExecContext(ctx, `
			UPDATE user_library
			SET current_chapter = ?, updated_at = ?, version = version + 1
			WHERE user_id = ? AND manga_id = ?
		`, chapter, now, userID, mangaID)
	}
	if err != nil {
		return LibraryEntry{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return LibraryEntry{}, err
	}
	if affected == 0 {
		return LibraryEntry{}, ErrLibraryNotFound
	}

	var e LibraryEntry
	err = s.db.QueryRowContext(ctx, `
		SELECT id, user_id, manga_id, status, current_chapter, updated_at, version
		FROM user_library
		WHERE user_id = ? AND manga_id = ?
	`, userID, mangaID).Scan(&e.ID, &e.UserID, &e.MangaID, &e.Status, &e.CurrentChapter, &e.UpdatedAt, &e.Version)
	return e, err
}
