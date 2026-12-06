package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/ridloabelian/shamela-engine/internal/arabic"
	"github.com/ridloabelian/shamela-engine/internal/canonical"
)

// AuthorInput represents an author record to upsert during book ingestion.
type AuthorInput struct {
	AuthorID       int    `json:"author_id"`
	NameAr         string `json:"name_ar"`
	DeathHijri     int    `json:"death_hijri"`
	DeathHijriText string `json:"death_hijri_text,omitempty"`
}

// BookInput represents a Shamela book's metadata for ingestion.
type BookInput struct {
	BookID               int           `json:"book_id"`
	ShamelaID            int           `json:"shamela_id"`
	TitleAr              string        `json:"title_ar"`
	CategoryID           int           `json:"category_id"`
	CategoryNameAr       string        `json:"category_name_ar"`
	Madhhab              string        `json:"madhhab,omitempty"`
	MainAuthorID         int           `json:"main_author_id"`
	MainAuthorNameAr     string        `json:"main_author_name_ar"`
	MainAuthorDeathHijri int           `json:"main_author_death_hijri"`
	Authors              []AuthorInput `json:"authors,omitempty"`
	BetakaText           string        `json:"betaka_text,omitempty"`
	VolumeCount          int           `json:"volume_count_observed,omitempty"`
}

// PageInput represents one page record from Shamela4_Full_DB pages.jsonl.
type PageInput struct {
	PageID      int
	BookID      int
	Vol         int
	PageNum     int
	SequenceNum int
	Body        string
	Footnotes   string
}

// TOCInput represents one heading entry from Shamela4_Full_DB toc.jsonl.
type TOCInput struct {
	TitleID        int
	BookID         int
	PageID         int
	ParentID       *int
	ShamelaTitleID int
	TitleText      string
}

// QuranVerseInput represents one Quran verse from _meta/quran_verses.jsonl.
type QuranVerseInput struct {
	ID          int
	Surah       int
	Ayah        int
	SurahNameAr string
	Body        string
	Uthmani     string
}

// HasBook reports whether bookID already exists with ingested pages in the store.
func (s *Store) HasBook(ctx context.Context, bookID int) (bool, error) {
	if s.mode != SchemaNative {
		var cnt int
		err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM chunks WHERE book_id = ? LIMIT 1`, bookID).Scan(&cnt)
		return cnt > 0, err
	}
	var cnt int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pages WHERE book_id = ? LIMIT 1`, bookID).Scan(&cnt)
	return cnt > 0, err
}

// QuranVerseCount returns the number of ingested Quran verses in the store.
func (s *Store) QuranVerseCount(ctx context.Context) (int, error) {
	var cnt int
	if s.mode != SchemaNative {
		err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM chunks WHERE CAST(book_id AS INTEGER) = 0`).Scan(&cnt)
		return cnt, err
	}
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM quran_verses`).Scan(&cnt)
	return cnt, err
}

// UpsertBookBatch atomically writes a book's metadata, authors, TOC, and pages
// (updating FTS5 indexes) inside a single SQLite transaction. Re-ingesting a
// book replaces its previous pages/TOC cleanly.
func (s *Store) UpsertBookBatch(ctx context.Context, book BookInput, tocs []TOCInput, pages []PageInput) error {
	_, err := s.UpsertBookStream(ctx, book, tocs, func(emit func(PageInput) error) error {
		for _, p := range pages {
			if err := emit(p); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

// UpsertBookStream atomically ingests a book's metadata, authors, TOC, and streamed
// pages inside a single SQLite transaction. Any error returned by streamFn rolls
// back the transaction so partial books are never committed.
func (s *Store) UpsertBookStream(ctx context.Context, book BookInput, tocs []TOCInput, streamFn func(emit func(PageInput) error) error) (int, error) {
	if s.readOnly {
		return 0, fmt.Errorf("cannot ingest into read-only database")
	}
	if s.mode != SchemaNative {
		return 0, fmt.Errorf("UpsertBookStream requires native schema, got %s", s.mode)
	}
	if book.BookID <= 0 {
		return 0, fmt.Errorf("invalid book_id %d", book.BookID)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	madhhab := strings.TrimSpace(book.Madhhab)
	if madhhab == "" {
		madhhab = InferMadhhabFromCategory(book.CategoryID, book.CategoryNameAr)
	}
	volCount := book.VolumeCount
	if volCount <= 0 {
		volCount = 1
	}

	if book.CategoryID > 0 {
		slug := strings.ReplaceAll(strings.TrimSpace(book.CategoryNameAr), " ", "-")
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO categories(category_id, name_ar, slug) VALUES (?, ?, ?)
			 ON CONFLICT(category_id) DO UPDATE SET name_ar=excluded.name_ar, slug=excluded.slug`,
			book.CategoryID, book.CategoryNameAr, slug,
		); err != nil {
			return 0, fmt.Errorf("upsert category: %w", err)
		}
	}

	if book.MainAuthorID > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO authors(author_id, name_ar, name_norm, death_hijri, death_hijri_text) VALUES (?, ?, ?, ?, ?)
			 ON CONFLICT(author_id) DO UPDATE SET name_ar=excluded.name_ar, name_norm=excluded.name_norm, death_hijri=excluded.death_hijri`,
			book.MainAuthorID, book.MainAuthorNameAr, arabic.Normalize(book.MainAuthorNameAr), book.MainAuthorDeathHijri, nil,
		); err != nil {
			return 0, fmt.Errorf("upsert main author: %w", err)
		}
	}
	for _, a := range book.Authors {
		if a.AuthorID <= 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO authors(author_id, name_ar, name_norm, death_hijri, death_hijri_text) VALUES (?, ?, ?, ?, ?)
			 ON CONFLICT(author_id) DO UPDATE SET name_ar=excluded.name_ar, name_norm=excluded.name_norm, death_hijri=excluded.death_hijri, death_hijri_text=COALESCE(excluded.death_hijri_text, authors.death_hijri_text)`,
			a.AuthorID, a.NameAr, arabic.Normalize(a.NameAr), a.DeathHijri, nullIfEmpty(a.DeathHijriText),
		); err != nil {
			return 0, fmt.Errorf("upsert author %d: %w", a.AuthorID, err)
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO books(book_id, shamela_id, title_ar, title_norm, category_id, category_name_ar, madhhab, main_author_id, main_author_name_ar, main_author_death_hijri, betaka_text, page_count, volume_count)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(book_id) DO UPDATE SET
			shamela_id=excluded.shamela_id,
			title_ar=excluded.title_ar,
			title_norm=excluded.title_norm,
			category_id=excluded.category_id,
			category_name_ar=excluded.category_name_ar,
			madhhab=excluded.madhhab,
			main_author_id=excluded.main_author_id,
			main_author_name_ar=excluded.main_author_name_ar,
			main_author_death_hijri=excluded.main_author_death_hijri,
			betaka_text=excluded.betaka_text,
			page_count=excluded.page_count,
			volume_count=excluded.volume_count`,
		book.BookID, book.ShamelaID, book.TitleAr, arabic.Normalize(book.TitleAr),
		book.CategoryID, book.CategoryNameAr, madhhab,
		book.MainAuthorID, book.MainAuthorNameAr, book.MainAuthorDeathHijri,
		book.BetakaText, 0, volCount,
	); err != nil {
		return 0, fmt.Errorf("upsert book %d: %w", book.BookID, err)
	}

	// Remove old FTS5 entries before deleting old page rows (required for external-content FTS5).
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO pages_fts(pages_fts, rowid, text_norm, text_stemmed)
		 SELECT 'delete', id, text_norm, text_stemmed FROM pages WHERE book_id = ?`,
		book.BookID,
	); err != nil {
		return 0, fmt.Errorf("delete old pages_fts entries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM pages WHERE book_id = ?`, book.BookID); err != nil {
		return 0, fmt.Errorf("delete old pages: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM toc WHERE book_id = ?`, book.BookID); err != nil {
		return 0, fmt.Errorf("delete old toc: %w", err)
	}

	stmtTOC, err := tx.PrepareContext(ctx,
		`INSERT OR REPLACE INTO toc(title_id, book_id, page_id, parent_id, shamela_title_id, title_text) VALUES (?, ?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return 0, fmt.Errorf("prepare toc insert: %w", err)
	}
	defer stmtTOC.Close()

	for _, t := range tocs {
		var parent any
		if t.ParentID != nil {
			parent = *t.ParentID
		}
		if _, err := stmtTOC.ExecContext(ctx, t.TitleID, book.BookID, t.PageID, parent, t.ShamelaTitleID, t.TitleText); err != nil {
			return 0, fmt.Errorf("insert toc %d: %w", t.TitleID, err)
		}
	}

	stmtPage, err := tx.PrepareContext(ctx,
		`INSERT INTO pages(page_id, book_id, vol, page_num, sequence_num, point_id, body, footnotes, text_norm, text_stemmed)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return 0, fmt.Errorf("prepare page insert: %w", err)
	}
	defer stmtPage.Close()

	stmtFTS, err := tx.PrepareContext(ctx,
		`INSERT INTO pages_fts(rowid, text_norm, text_stemmed) VALUES (?, ?, ?)`,
	)
	if err != nil {
		return 0, fmt.Errorf("prepare pages_fts insert: %w", err)
	}
	defer stmtFTS.Close()

	pagesLoaded := 0
	emit := func(p PageInput) error {
		vol := p.Vol
		if vol <= 0 {
			vol = 1
		}
		if vol > volCount {
			volCount = vol
		}
		pageNum := p.PageNum
		if pageNum <= 0 {
			pageNum = 1
		}
		seq := p.SequenceNum
		if seq <= 0 {
			seq = pagesLoaded + 1
		}
		combined := p.Body
		if p.Footnotes != "" {
			combined = p.Body + "\n" + p.Footnotes
		}
		norm := arabic.Normalize(arabic.StripHTML(combined))
		stemmed := arabic.StemText(norm)
		pageRef := fmt.Sprintf("V%02dP%03d", vol, pageNum)
		pointID := DeterministicPointID(book.BookID, pageRef, 0)

		res, err := stmtPage.ExecContext(ctx, p.PageID, book.BookID, vol, pageNum, seq, pointID, p.Body, nullIfEmpty(p.Footnotes), norm, stemmed)
		if err != nil {
			return fmt.Errorf("insert page seq=%d: %w", seq, err)
		}
		rowID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("last insert id: %w", err)
		}
		if _, err := stmtFTS.ExecContext(ctx, rowID, norm, stemmed); err != nil {
			return fmt.Errorf("insert pages_fts rowid=%d: %w", rowID, err)
		}
		pagesLoaded++
		return nil
	}

	if streamFn != nil {
		if err := streamFn(emit); err != nil {
			return 0, err
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE books SET page_count = ?, volume_count = ? WHERE book_id = ?`, pagesLoaded, volCount, book.BookID); err != nil {
		return 0, fmt.Errorf("update book counts %d: %w", book.BookID, err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit book %d: %w", book.BookID, err)
	}
	s.invalidateHealthCache()
	return pagesLoaded, nil
}

// UpsertQuranVerses atomically inserts or updates Quran verses and their FTS5 index.
func (s *Store) UpsertQuranVerses(ctx context.Context, verses []QuranVerseInput) error {
	if s.readOnly {
		return fmt.Errorf("cannot ingest into read-only database")
	}
	if s.mode != SchemaNative {
		return fmt.Errorf("UpsertQuranVerses requires native schema, got %s", s.mode)
	}
	if len(verses) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin quran tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmtDelFTS, err := tx.PrepareContext(ctx, `INSERT INTO quran_fts(quran_fts, rowid, text_norm, text_stemmed) SELECT 'delete', id, text_norm, text_stemmed FROM quran_verses WHERE id = ?`)
	if err != nil {
		return err
	}
	defer stmtDelFTS.Close()

	stmtUpsert, err := tx.PrepareContext(ctx,
		`INSERT INTO quran_verses(id, surah, ayah, surah_name_ar, body, uthmani, text_norm, text_stemmed)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
			surah=excluded.surah,
			ayah=excluded.ayah,
			surah_name_ar=excluded.surah_name_ar,
			body=excluded.body,
			uthmani=excluded.uthmani,
			text_norm=excluded.text_norm,
			text_stemmed=excluded.text_stemmed`,
	)
	if err != nil {
		return err
	}
	defer stmtUpsert.Close()

	stmtFTS, err := tx.PrepareContext(ctx, `INSERT INTO quran_fts(rowid, text_norm, text_stemmed) VALUES (?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmtFTS.Close()

	for _, v := range verses {
		surah, ayah, surahName := v.Surah, v.Ayah, v.SurahNameAr
		if surah <= 0 || ayah <= 0 {
			sNum, aNum, name, ok := canonical.QuranVerseIDToSurahAyah(v.ID)
			if !ok {
				return fmt.Errorf("invalid quran verse id %d", v.ID)
			}
			surah, ayah, surahName = sNum, aNum, name
		}
		if surahName == "" {
			if name, _, ok := canonical.SurahInfo(surah); ok {
				surahName = name
			}
		}
		norm := arabic.Normalize(v.Body)
		stemmed := arabic.StemText(norm)

		if _, err := stmtDelFTS.ExecContext(ctx, v.ID); err != nil {
			return fmt.Errorf("clear quran_fts id=%d: %w", v.ID, err)
		}
		if _, err := stmtUpsert.ExecContext(ctx, v.ID, surah, ayah, surahName, v.Body, nullIfEmpty(v.Uthmani), norm, stemmed); err != nil {
			return fmt.Errorf("upsert quran_verse id=%d: %w", v.ID, err)
		}
		if _, err := stmtFTS.ExecContext(ctx, v.ID, norm, stemmed); err != nil {
			return fmt.Errorf("insert quran_fts id=%d: %w", v.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateHealthCache()
	return nil
}

func nullIfEmpty(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}
