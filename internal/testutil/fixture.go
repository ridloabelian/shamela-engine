// Package testutil provides deterministic SQLite FTS5 test stores built from
// short verbatim excerpts of AuthenticIlm/Shamela4_Full_DB.
package testutil

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/ridloabelian/shamela-engine/internal/arabic"
	"github.com/ridloabelian/shamela-engine/internal/canonical"
	"github.com/ridloabelian/shamela-engine/internal/store"
)

//go:embed testdata/verified_fixture.json
var verifiedFixtureJSON []byte

// FixtureBook mirrors one book entry in verified_fixture.json.
type FixtureBook struct {
	HFPath   string          `json:"hf_path"`
	Madhhab  string          `json:"madhhab"`
	Metadata store.BookInput `json:"metadata"`
	TOC      []struct {
		TitleID        int    `json:"title_id"`
		BookID         int    `json:"book_id"`
		PageID         int    `json:"page_id"`
		ParentID       *int   `json:"parent_id"`
		ShamelaTitleID int    `json:"shamela_title_id"`
		TitleText      string `json:"title_text"`
	} `json:"toc"`
	Pages []struct {
		PageID      int    `json:"page_id"`
		BookID      int    `json:"book_id"`
		Part        any    `json:"part"`
		PageNum     int    `json:"page_num"`
		SequenceNum int    `json:"sequence_num"`
		Body        string `json:"body"`
		Footnotes   any    `json:"footnotes"`
	} `json:"pages"`
}

// FixtureData holds the embedded verified excerpt dataset.
type FixtureData struct {
	SourceDataset string        `json:"source_dataset"`
	Books         []FixtureBook `json:"books"`
	QuranVerses   []struct {
		ID    int    `json:"id"`
		Body  string `json:"body"`
		Majma string `json:"majma"`
		Amiri string `json:"amiri"`
	} `json:"quran_verses"`
}

// LoadFixture parses and returns the embedded verified excerpt fixture.
func LoadFixture(tb testing.TB) FixtureData {
	tb.Helper()
	var data FixtureData
	if err := json.Unmarshal(verifiedFixtureJSON, &data); err != nil {
		tb.Fatalf("unmarshal verified_fixture.json: %v", err)
	}
	return data
}

// NewNativeTestStore creates a temporary native FTS5 Store loaded with the verified excerpts.
func NewNativeTestStore(tb testing.TB) *store.Store {
	tb.Helper()
	fix := LoadFixture(tb)
	dbPath := filepath.Join(tb.TempDir(), "native_test.db")
	st, err := store.Open(dbPath, store.OpenOptions{CreateIfMissing: true})
	if err != nil {
		tb.Fatalf("open native test store: %v", err)
	}
	tb.Cleanup(func() { _ = st.Close() })

	ctx := context.Background()
	for _, b := range fix.Books {
		meta := b.Metadata
		meta.Madhhab = b.Madhhab

		tocs := make([]store.TOCInput, 0, len(b.TOC))
		for _, t := range b.TOC {
			tocs = append(tocs, store.TOCInput{
				TitleID:        t.TitleID,
				BookID:         t.BookID,
				PageID:         t.PageID,
				ParentID:       t.ParentID,
				ShamelaTitleID: t.ShamelaTitleID,
				TitleText:      t.TitleText,
			})
		}

		pages := make([]store.PageInput, 0, len(b.Pages))
		for _, p := range b.Pages {
			fn := ""
			if s, ok := p.Footnotes.(string); ok {
				fn = s
			}
			pages = append(pages, store.PageInput{
				PageID:      p.PageID,
				BookID:      p.BookID,
				Vol:         canonical.ParsePart(p.Part),
				PageNum:     p.PageNum,
				SequenceNum: p.SequenceNum,
				Body:        p.Body,
				Footnotes:   fn,
			})
		}

		if err := st.UpsertBookBatch(ctx, meta, tocs, pages); err != nil {
			tb.Fatalf("ingest book %d: %v", meta.BookID, err)
		}
	}

	qVerses := make([]store.QuranVerseInput, 0, len(fix.QuranVerses))
	for _, q := range fix.QuranVerses {
		qVerses = append(qVerses, store.QuranVerseInput{
			ID:      q.ID,
			Body:    q.Body,
			Uthmani: q.Amiri,
		})
	}
	if err := st.UpsertQuranVerses(ctx, qVerses); err != nil {
		tb.Fatalf("ingest quran verses: %v", err)
	}

	return st
}

// NewBM25ChunksTestStore creates a temporary Maktabati/shamela-bm25 compatible
// SQLite `chunks` FTS5 database loaded with the same verified excerpts.
func NewBM25ChunksTestStore(tb testing.TB) *store.Store {
	tb.Helper()
	fix := LoadFixture(tb)
	dbPath := filepath.Join(tb.TempDir(), "bm25_chunks_test.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		tb.Fatalf("open raw sqlite: %v", err)
	}
	_, err = db.Exec(`
		CREATE VIRTUAL TABLE chunks USING fts5(
			text_norm,
			point_id     UNINDEXED,
			book_id      UNINDEXED,
			title        UNINDEXED,
			author       UNINDEXED,
			page         UNINDEXED,
			category_ar  UNINDEXED,
			tokenize     = 'unicode61'
		);`)
	if err != nil {
		_ = db.Close()
		tb.Fatalf("create chunks table: %v", err)
	}

	stmt, err := db.Prepare(`INSERT INTO chunks(text_norm, point_id, book_id, title, author, page, category_ar) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = db.Close()
		tb.Fatalf("prepare chunks insert: %v", err)
	}

	for _, b := range fix.Books {
		for _, p := range b.Pages {
			vol := canonical.ParsePart(p.Part)
			pageRef := fmt.Sprintf("V%02dP%03d", vol, p.PageNum)
			pid := store.DeterministicPointID(b.Metadata.BookID, pageRef, 0)
			if _, err := stmt.Exec(
				arabic.Normalize(arabic.StripHTML(p.Body)),
				pid,
				b.Metadata.BookID,
				b.Metadata.TitleAr,
				b.Metadata.MainAuthorNameAr,
				pageRef,
				b.Metadata.CategoryNameAr,
			); err != nil {
				_ = stmt.Close()
				_ = db.Close()
				tb.Fatalf("insert chunk: %v", err)
			}
		}
	}

	for _, q := range fix.QuranVerses {
		surah, ayah, surahName, ok := canonical.QuranVerseIDToSurahAyah(q.ID)
		if !ok {
			continue
		}
		pageRef := fmt.Sprintf("%d:%d", surah, ayah)
		pid := store.DeterministicPointID(0, pageRef, 0)
		if _, err := stmt.Exec(
			arabic.Normalize(q.Body),
			pid,
			0,
			surahName,
			"القرآن الكريم",
			pageRef,
			"القرآن الكريم",
		); err != nil {
			_ = stmt.Close()
			_ = db.Close()
			tb.Fatalf("insert quran chunk: %v", err)
		}
	}

	_ = stmt.Close()
	_ = db.Close()

	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		tb.Fatalf("open bm25 chunks store: %v", err)
	}
	tb.Cleanup(func() { _ = st.Close() })
	return st
}
