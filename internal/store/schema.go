// Package store provides the pure-Go SQLite FTS5 storage, scholarly filtering,
// page reader, and citation formatter for shamela-engine.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// SchemaMode identifies the SQLite database layout detected at Open time.
type SchemaMode string

const (
	SchemaNative     SchemaMode = "native_fts5"
	SchemaBM25Chunks SchemaMode = "bm25_chunks"
)

// ErrNotFound is returned when a requested book, page, or verse does not exist.
var ErrNotFound = errors.New("not found")

// ErrUnsupportedFilter is returned when a query uses metadata filters
// (e.g., author_id or death_ah) unavailable in the bm25_chunks schema.
var ErrUnsupportedFilter = errors.New("unsupported filter for schema mode")

type healthCountsCache struct {
	valid      bool
	sizeBytes  int64
	modTime    time.Time
	books      int
	pages      int
	authors    int
	categories int
	quranCount int
}

// OpenOptions configures how a shamela-engine SQLite database is opened.
type OpenOptions struct {
	ReadOnly        bool
	CreateIfMissing bool
}

// Store wraps a pure-Go SQLite FTS5 database connection.
type Store struct {
	db          *sql.DB
	path        string
	mode        SchemaMode
	readOnly    bool
	healthMu    sync.Mutex
	healthCache healthCountsCache
}

const nativeSchemaSQL = `
CREATE TABLE IF NOT EXISTS engine_meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS categories (
	category_id INTEGER PRIMARY KEY,
	name_ar     TEXT NOT NULL,
	slug        TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS authors (
	author_id       INTEGER PRIMARY KEY,
	name_ar         TEXT NOT NULL,
	name_norm       TEXT NOT NULL,
	death_hijri     INTEGER,
	death_hijri_text TEXT
);

CREATE TABLE IF NOT EXISTS books (
	book_id                 INTEGER PRIMARY KEY,
	shamela_id              INTEGER,
	title_ar                TEXT NOT NULL,
	title_norm              TEXT NOT NULL,
	category_id             INTEGER,
	category_name_ar        TEXT,
	madhhab                 TEXT,
	main_author_id          INTEGER,
	main_author_name_ar     TEXT,
	main_author_death_hijri INTEGER,
	betaka_text             TEXT,
	page_count              INTEGER NOT NULL DEFAULT 0,
	volume_count            INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS pages (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	page_id      INTEGER,
	book_id      INTEGER NOT NULL,
	vol          INTEGER NOT NULL DEFAULT 1,
	page_num     INTEGER NOT NULL DEFAULT 1,
	sequence_num INTEGER NOT NULL DEFAULT 1,
	point_id     TEXT,
	body         TEXT NOT NULL,
	footnotes    TEXT,
	text_norm    TEXT NOT NULL,
	text_stemmed TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS toc (
	title_id         INTEGER PRIMARY KEY,
	book_id          INTEGER NOT NULL,
	page_id          INTEGER,
	parent_id        INTEGER,
	shamela_title_id INTEGER,
	title_text       TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS quran_verses (
	id            INTEGER PRIMARY KEY,
	surah         INTEGER NOT NULL,
	ayah          INTEGER NOT NULL,
	surah_name_ar TEXT NOT NULL,
	body          TEXT NOT NULL,
	uthmani       TEXT,
	text_norm     TEXT NOT NULL,
	text_stemmed  TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_pages_book_vol_page ON pages(book_id, vol, page_num);
CREATE INDEX IF NOT EXISTS idx_pages_book_seq      ON pages(book_id, sequence_num);
CREATE INDEX IF NOT EXISTS idx_pages_book_page_id  ON pages(book_id, page_id);
CREATE INDEX IF NOT EXISTS idx_pages_point_id      ON pages(point_id);
CREATE INDEX IF NOT EXISTS idx_books_shamela_id    ON books(shamela_id);
CREATE INDEX IF NOT EXISTS idx_books_death         ON books(main_author_death_hijri);
CREATE INDEX IF NOT EXISTS idx_books_category      ON books(category_id);
CREATE INDEX IF NOT EXISTS idx_books_madhhab       ON books(madhhab);
CREATE INDEX IF NOT EXISTS idx_toc_book_page       ON toc(book_id, page_id);
CREATE INDEX IF NOT EXISTS idx_quran_surah_ayah    ON quran_verses(surah, ayah);

CREATE VIRTUAL TABLE IF NOT EXISTS pages_fts USING fts5(
	text_norm,
	text_stemmed,
	content='pages',
	content_rowid='id',
	tokenize='unicode61'
);

CREATE VIRTUAL TABLE IF NOT EXISTS quran_fts USING fts5(
	text_norm,
	text_stemmed,
	content='quran_verses',
	content_rowid='id',
	tokenize='unicode61'
);
`

// Open opens an existing database (auto-detecting Native vs Maktabati/shamela-bm25)
// or initializes a new native FTS5 database when CreateIfMissing is true.
func Open(path string, opts OpenOptions) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("database path cannot be empty")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		absPath = path
	}

	_, statErr := os.Stat(absPath)
	exists := statErr == nil
	if opts.ReadOnly && !exists {
		return nil, fmt.Errorf("database file does not exist: %s", absPath)
	}
	if !exists && !opts.CreateIfMissing {
		return nil, fmt.Errorf("database file does not exist: %s (run 'shamela-engine pack pull mini-smoke' first)", absPath)
	}
	if !exists && !opts.ReadOnly {
		if mkErr := os.MkdirAll(filepath.Dir(absPath), 0o755); mkErr != nil {
			return nil, fmt.Errorf("create database directory: %w", mkErr)
		}
	}

	dsn := buildDSN(absPath, opts.ReadOnly)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", absPath, err)
	}

	if opts.ReadOnly {
		db.SetMaxOpenConns(4)
	} else {
		// Serialize write connections cleanly to prevent SQLITE_BUSY under concurrency.
		db.SetMaxOpenConns(1)
	}

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite %s: %w", absPath, err)
	}

	if !opts.ReadOnly {
		if _, err := db.Exec(`PRAGMA journal_mode = WAL; PRAGMA synchronous = NORMAL;`); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("configure WAL mode: %w", err)
		}
	}

	mode, err := detectSchemaMode(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if mode == "" {
		if opts.ReadOnly {
			_ = db.Close()
			return nil, fmt.Errorf("unrecognized database schema in %s: missing pages_fts or chunks table", absPath)
		}
		if _, err := db.Exec(nativeSchemaSQL); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("initialize native schema: %w", err)
		}
		if _, err := db.Exec(`INSERT OR IGNORE INTO engine_meta(key, value) VALUES ('schema_version', '1'), ('engine', 'shamela-engine')`); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("seed engine_meta: %w", err)
		}
		mode = SchemaNative
	}

	return &Store{
		db:       db,
		path:     absPath,
		mode:     mode,
		readOnly: opts.ReadOnly,
	}, nil
}

func buildDSN(absPath string, readOnly bool) string {
	modeParam := "rwc"
	if readOnly {
		modeParam = "ro"
	}
	return fmt.Sprintf("file:%s?mode=%s&_pragma=busy_timeout(5000)&_pragma=cache_size(-32000)&_pragma=temp_store(2)", absPath, modeParam)
}

func detectSchemaMode(db *sql.DB) (SchemaMode, error) {
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type IN ('table','view') AND name IN ('pages_fts', 'chunks')`)
	if err != nil {
		return "", fmt.Errorf("inspect sqlite_master: %w", err)
	}
	defer rows.Close()

	var hasPagesFTS, hasChunks bool
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return "", err
		}
		switch name {
		case "pages_fts":
			hasPagesFTS = true
		case "chunks":
			hasChunks = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if hasPagesFTS {
		return SchemaNative, nil
	}
	if hasChunks {
		return SchemaBM25Chunks, nil
	}
	return "", nil
}

// Close closes the underlying SQLite connection pool.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Mode returns the active SQLite schema layout.
func (s *Store) Mode() SchemaMode {
	return s.mode
}

// Path returns the resolved SQLite database file path.
func (s *Store) Path() string {
	return s.path
}

func (s *Store) invalidateHealthCache() {
	s.healthMu.Lock()
	s.healthCache.valid = false
	s.healthMu.Unlock()
}

// DeterministicPointID computes the deterministic UUID string matching
// Maktabati/shamela-bm25 and Maktabati/shamela-vectors conventions:
// SHA-256 of "<book_id>#<page_ref>#<chunk_no>" formatted as 8-4-4-4-12 hex.
func DeterministicPointID(bookID int, pageRef string, chunkNo int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d#%s#%d", bookID, pageRef, chunkNo)))
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

type madhhabSpec struct {
	Key        string
	CategoryID int
	CategoryAr string
	Aliases    []string
}

var madhhabTable = []madhhabSpec{
	{Key: "hanafi", CategoryID: 14, CategoryAr: "الفقه الحنفي", Aliases: []string{"hanafi", "حنفي", "الحنفي", "الفقه الحنفي", "14"}},
	{Key: "maliki", CategoryID: 15, CategoryAr: "الفقه المالكي", Aliases: []string{"maliki", "مالكي", "المالكي", "الفقه المالكي", "15"}},
	{Key: "shafii", CategoryID: 16, CategoryAr: "الفقه الشافعي", Aliases: []string{"shafii", "shafi'i", "شافعي", "الشافعي", "الفقه الشافعي", "16"}},
	{Key: "hanbali", CategoryID: 17, CategoryAr: "الفقه الحنبلي", Aliases: []string{"hanbali", "حنبلي", "الحنبلي", "الفقه الحنبلي", "17"}},
	{Key: "tafsir", CategoryID: 3, CategoryAr: "التفسير", Aliases: []string{"tafsir", "تفسير", "التفسير", "3"}},
	{Key: "hadith", CategoryID: 6, CategoryAr: "كتب السنة", Aliases: []string{"hadith", "sunnah", "حديث", "سنة", "السنة", "كتب السنة", "6"}},
	{Key: "aqeedah", CategoryID: 1, CategoryAr: "العقيدة", Aliases: []string{"aqeedah", "aqidah", "عقيدة", "العقيدة", "1"}},
	{Key: "usul", CategoryID: 11, CategoryAr: "أصول الفقه", Aliases: []string{"usul", "أصول الفقه", "اصول الفقه", "11"}},
}

// ResolveMadhhab normalizes a madhhab/discipline alias into its canonical key
// and Shamela Arabic category name.
func ResolveMadhhab(raw string) (key string, categoryID int, categoryAr string, ok bool) {
	clean := strings.TrimSpace(strings.ToLower(raw))
	if clean == "" {
		return "", 0, "", false
	}
	for _, spec := range madhhabTable {
		for _, alias := range spec.Aliases {
			if clean == strings.ToLower(alias) {
				return spec.Key, spec.CategoryID, spec.CategoryAr, true
			}
		}
	}
	return clean, 0, raw, false
}

// InferMadhhabFromCategory maps a Shamela category ID or Arabic category name
// to a normalized madhhab/discipline tag.
func InferMadhhabFromCategory(categoryID int, categoryAr string) string {
	switch categoryID {
	case 14:
		return "hanafi"
	case 15:
		return "maliki"
	case 16:
		return "shafii"
	case 17:
		return "hanbali"
	case 3, 4:
		return "tafsir"
	case 6, 7, 8, 9, 10:
		return "hadith"
	case 1, 2:
		return "aqeedah"
	case 11, 12:
		return "usul"
	}
	for _, spec := range madhhabTable {
		if strings.Contains(categoryAr, spec.CategoryAr) {
			return spec.Key
		}
	}
	return "general"
}

// ResolveBookID resolves either a primary book_id or a shamela_id alias to the
// canonical primary book_id stored in the database.
func (s *Store) ResolveBookID(ctx context.Context, id int) (int, error) {
	if id <= 0 || s.mode != SchemaNative {
		return id, nil
	}
	var actual int
	err := s.db.QueryRowContext(ctx, `SELECT book_id FROM books WHERE book_id = ?`, id).Scan(&actual)
	if err == nil {
		return actual, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT book_id FROM books WHERE shamela_id = ? LIMIT 1`, id).Scan(&actual)
	if err == nil {
		return actual, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return id, nil
	}
	return 0, err
}

func isValidHijriYear(y int) bool {
	return y > 0 && y < 90000
}
