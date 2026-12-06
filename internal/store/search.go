package store

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/ridloabelian/shamela-engine/internal/arabic"
	"github.com/ridloabelian/shamela-engine/internal/canonical"
)

// SearchRequest specifies query text, scholarly filters, and pagination.
type SearchRequest struct {
	Query        string `json:"query"`
	BookID       int    `json:"book_id,omitempty"`
	AuthorID     int    `json:"author_id,omitempty"`
	Category     string `json:"category,omitempty"`
	Madhhab      string `json:"madhhab,omitempty"`
	DeathAHMin   int    `json:"death_ah_min,omitempty"`
	DeathAHMax   int    `json:"death_ah_max,omitempty"`
	IncludeQuran bool   `json:"include_quran,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Offset       int    `json:"offset,omitempty"`
	Stem         *bool  `json:"stem,omitempty"`
}

// SearchHit represents one FTS5 BM25 search hit with canonical provenance.
type SearchHit struct {
	CanonicalURI string  `json:"canonical_uri"`
	Kind         string  `json:"kind"`
	PointID      string  `json:"point_id,omitempty"`
	BookID       int     `json:"book_id,omitempty"`
	ShamelaID    int     `json:"shamela_id,omitempty"`
	Title        string  `json:"title"`
	Author       string  `json:"author,omitempty"`
	AuthorID     int     `json:"author_id,omitempty"`
	DeathAH      int     `json:"death_ah,omitempty"`
	Category     string  `json:"category,omitempty"`
	Madhhab      string  `json:"madhhab,omitempty"`
	Vol          int     `json:"vol,omitempty"`
	Page         int     `json:"page,omitempty"`
	Surah        int     `json:"surah,omitempty"`
	Ayah         int     `json:"ayah,omitempty"`
	Snippet      string  `json:"snippet"`
	BM25Score    float64 `json:"bm25_score"`
}

// SearchResponse wraps paginated search results and query telemetry.
type SearchResponse struct {
	Query      string      `json:"query"`
	FTSQuery   string      `json:"fts_query"`
	SchemaMode SchemaMode  `json:"schema_mode"`
	Limit      int         `json:"limit"`
	Offset     int         `json:"offset"`
	Count      int         `json:"count"`
	Hits       []SearchHit `json:"hits"`
}

// BookFilter filters books by title, author, category, madhhab, or death AH range.
type BookFilter struct {
	Query      string `json:"query,omitempty"`
	AuthorID   int    `json:"author_id,omitempty"`
	Category   string `json:"category,omitempty"`
	Madhhab    string `json:"madhhab,omitempty"`
	DeathAHMin int    `json:"death_ah_min,omitempty"`
	DeathAHMax int    `json:"death_ah_max,omitempty"`
	CenturyAH  int    `json:"century_ah,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

// BookSummary summarizes a book record returned in listings and search.
type BookSummary struct {
	BookID       int    `json:"book_id"`
	ShamelaID    int    `json:"shamela_id,omitempty"`
	CanonicalURI string `json:"canonical_uri"`
	Title        string `json:"title"`
	CategoryID   int    `json:"category_id,omitempty"`
	Category     string `json:"category,omitempty"`
	Madhhab      string `json:"madhhab,omitempty"`
	AuthorID     int    `json:"author_id,omitempty"`
	Author       string `json:"author,omitempty"`
	DeathAH      int    `json:"death_ah,omitempty"`
	PageCount    int    `json:"page_count,omitempty"`
	VolumeCount  int    `json:"volume_count,omitempty"`
}

// AuthorFilter filters authors by name and Hijri death range.
type AuthorFilter struct {
	Query      string `json:"query,omitempty"`
	DeathAHMin int    `json:"death_ah_min,omitempty"`
	DeathAHMax int    `json:"death_ah_max,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

// AuthorSummary summarizes an author and their indexed book count.
type AuthorSummary struct {
	AuthorID  int    `json:"author_id,omitempty"`
	Name      string `json:"name"`
	DeathAH   int    `json:"death_ah,omitempty"`
	BookCount int    `json:"book_count"`
}

// CategorySummary describes a Shamela discipline/category and its book count.
type CategorySummary struct {
	CategoryID int    `json:"category_id,omitempty"`
	Name       string `json:"name"`
	Madhhab    string `json:"madhhab,omitempty"`
	BookCount  int    `json:"book_count"`
}

func normalizeLimitOffset(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func useStemming(req SearchRequest) bool {
	if req.Stem == nil {
		return true
	}
	return *req.Stem
}

// SearchPages executes an FTS5 BM25 search with scholarly metadata filters.
func (s *Store) SearchPages(ctx context.Context, req SearchRequest) (SearchResponse, error) {
	limit, offset := normalizeLimitOffset(req.Limit, req.Offset)
	stem := useStemming(req)

	if s.mode == SchemaBM25Chunks {
		return s.searchBM25Chunks(ctx, req, limit, offset, stem)
	}
	return s.searchNative(ctx, req, limit, offset, stem)
}

func (s *Store) searchNative(ctx context.Context, req SearchRequest, limit, offset int, stem bool) (SearchResponse, error) {
	ftsQuery, err := arabic.BuildFTSQuery(req.Query, arabic.QueryOptions{
		UseStem:    stem,
		NormColumn: "text_norm",
		StemColumn: "text_stemmed",
	})
	if err != nil {
		return SearchResponse{}, err
	}

	resolvedBookID := req.BookID
	if resolvedBookID > 0 {
		resolvedBookID, err = s.ResolveBookID(ctx, req.BookID)
		if err != nil {
			return SearchResponse{}, err
		}
	}

	var where []string
	var args []any
	args = append(args, ftsQuery)

	if resolvedBookID > 0 {
		where = append(where, "p.book_id = ?")
		args = append(args, resolvedBookID)
	}
	if req.AuthorID > 0 {
		where = append(where, "b.main_author_id = ?")
		args = append(args, req.AuthorID)
	}
	if cat := strings.TrimSpace(req.Category); cat != "" {
		where = append(where, "(b.category_name_ar LIKE ? OR CAST(b.category_id AS TEXT) = ?)")
		args = append(args, "%"+cat+"%", cat)
	}
	if mh := strings.TrimSpace(req.Madhhab); mh != "" {
		key, catID, catAr, known := ResolveMadhhab(mh)
		if known && catID > 0 {
			where = append(where, "(b.madhhab = ? OR b.category_id = ? OR b.category_name_ar LIKE ?)")
			args = append(args, key, catID, "%"+catAr+"%")
		} else {
			where = append(where, "(b.madhhab = ? OR b.category_name_ar LIKE ?)")
			args = append(args, key, "%"+mh+"%")
		}
	}
	if req.DeathAHMin > 0 || req.DeathAHMax > 0 {
		where = append(where, "b.main_author_death_hijri > 0 AND b.main_author_death_hijri < 90000")
		if req.DeathAHMin > 0 {
			where = append(where, "b.main_author_death_hijri >= ?")
			args = append(args, req.DeathAHMin)
		}
		if req.DeathAHMax > 0 {
			where = append(where, "b.main_author_death_hijri <= ?")
			args = append(args, req.DeathAHMax)
		}
	}

	filterClause := ""
	if len(where) > 0 {
		filterClause = " AND " + strings.Join(where, " AND ")
	}

	// Only merge standalone Quran verses when no book-specific or scholar filter is active.
	mergeQuran := req.IncludeQuran &&
		resolvedBookID == 0 &&
		req.AuthorID == 0 &&
		strings.TrimSpace(req.Madhhab) == "" &&
		strings.TrimSpace(req.Category) == "" &&
		req.DeathAHMin == 0 &&
		req.DeathAHMax == 0

	fetchLimit := limit
	fetchOffset := offset
	if mergeQuran {
		fetchLimit = limit + offset
		fetchOffset = 0
	}

	querySQL := fmt.Sprintf(`
		SELECT
			COALESCE(p.point_id, ''),
			p.book_id,
			COALESCE(b.shamela_id, 0),
			b.title_ar,
			COALESCE(b.main_author_name_ar, ''),
			COALESCE(b.main_author_id, 0),
			COALESCE(b.main_author_death_hijri, 0),
			COALESCE(b.category_name_ar, ''),
			COALESCE(b.madhhab, ''),
			p.vol,
			p.page_num,
			snippet(pages_fts, 0, '«', '»', '…', 24),
			p.text_norm,
			-bm25(pages_fts, 2.0, 1.0) AS score
		FROM pages_fts
		JOIN pages p ON p.id = pages_fts.rowid
		JOIN books b ON b.book_id = p.book_id
		WHERE pages_fts MATCH ?%s
		ORDER BY bm25(pages_fts, 2.0, 1.0) ASC
		LIMIT ? OFFSET ?`, filterClause)

	args = append(args, fetchLimit, fetchOffset)

	rows, err := s.db.QueryContext(ctx, querySQL, args...)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("search pages_fts: %w", err)
	}
	defer rows.Close()

	var hits []SearchHit
	for rows.Next() {
		var h SearchHit
		var deathAH int
		var textNorm string
		if err := rows.Scan(
			&h.PointID, &h.BookID, &h.ShamelaID, &h.Title,
			&h.Author, &h.AuthorID, &deathAH, &h.Category, &h.Madhhab,
			&h.Vol, &h.Page, &h.Snippet, &textNorm, &h.BM25Score,
		); err != nil {
			return SearchResponse{}, err
		}
		if !strings.Contains(h.Snippet, "«") {
			if fb := arabic.BuildStemmedSnippet(textNorm, req.Query, 24); fb != "" {
				h.Snippet = fb
			}
		}
		if isValidHijriYear(deathAH) {
			h.DeathAH = deathAH
		}
		h.Kind = "book"
		h.CanonicalURI = canonical.FormatShamelaURI(h.BookID, h.Vol, h.Page)
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return SearchResponse{}, err
	}

	if mergeQuran {
		qHits, err := s.searchQuranNative(ctx, req.Query, ftsQuery, fetchLimit)
		if err != nil {
			return SearchResponse{}, err
		}
		hits = append(hits, qHits...)
		sort.SliceStable(hits, func(i, j int) bool {
			return hits[i].BM25Score > hits[j].BM25Score
		})
		if offset >= len(hits) {
			hits = nil
		} else {
			end := offset + limit
			if end > len(hits) {
				end = len(hits)
			}
			hits = hits[offset:end]
		}
	}

	if hits == nil {
		hits = []SearchHit{}
	}

	return SearchResponse{
		Query:      req.Query,
		FTSQuery:   ftsQuery,
		SchemaMode: s.mode,
		Limit:      limit,
		Offset:     offset,
		Count:      len(hits),
		Hits:       hits,
	}, nil
}

func (s *Store) searchQuranNative(ctx context.Context, rawQuery, ftsQuery string, limit int) ([]SearchHit, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			q.surah,
			q.ayah,
			q.surah_name_ar,
			snippet(quran_fts, 0, '«', '»', '…', 24),
			q.text_norm,
			-bm25(quran_fts, 2.0, 1.0) AS score
		FROM quran_fts
		JOIN quran_verses q ON q.id = quran_fts.rowid
		WHERE quran_fts MATCH ?
		ORDER BY bm25(quran_fts, 2.0, 1.0) ASC
		LIMIT ?`, ftsQuery, limit)
	if err != nil {
		return nil, fmt.Errorf("search quran_fts: %w", err)
	}
	defer rows.Close()

	var hits []SearchHit
	for rows.Next() {
		var h SearchHit
		var surahName, textNorm string
		if err := rows.Scan(&h.Surah, &h.Ayah, &surahName, &h.Snippet, &textNorm, &h.BM25Score); err != nil {
			return nil, err
		}
		if !strings.Contains(h.Snippet, "«") {
			if fb := arabic.BuildStemmedSnippet(textNorm, rawQuery, 24); fb != "" {
				h.Snippet = fb
			}
		}
		h.Kind = "quran"
		h.Title = fmt.Sprintf("القرآن الكريم - سورة %s", surahName)
		h.Category = "القرآن الكريم"
		h.CanonicalURI = canonical.FormatQuranURI(h.Surah, h.Ayah)
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func (s *Store) searchBM25Chunks(ctx context.Context, req SearchRequest, limit, offset int, stem bool) (SearchResponse, error) {
	if req.AuthorID > 0 || req.DeathAHMin > 0 || req.DeathAHMax > 0 {
		return SearchResponse{}, fmt.Errorf("author_id and death_ah/century_ah filters are not supported in bm25_chunks mode: %w", ErrUnsupportedFilter)
	}
	ftsQuery, err := arabic.BuildFTSQuery(req.Query, arabic.QueryOptions{
		UseStem:    stem,
		NormColumn: "text_norm",
		StemColumn: "",
	})
	if err != nil {
		return SearchResponse{}, err
	}

	var where []string
	var args []any
	args = append(args, ftsQuery)

	if req.BookID > 0 {
		where = append(where, "CAST(book_id AS INTEGER) = ?")
		args = append(args, req.BookID)
	} else if !req.IncludeQuran {
		where = append(where, "CAST(book_id AS INTEGER) > 0")
	}
	if cat := strings.TrimSpace(req.Category); cat != "" {
		where = append(where, "category_ar LIKE ?")
		args = append(args, "%"+cat+"%")
	}
	if mh := strings.TrimSpace(req.Madhhab); mh != "" {
		_, _, catAr, known := ResolveMadhhab(mh)
		if known {
			where = append(where, "category_ar LIKE ?")
			args = append(args, "%"+catAr+"%")
		} else {
			where = append(where, "category_ar LIKE ?")
			args = append(args, "%"+mh+"%")
		}
	}

	filterClause := ""
	if len(where) > 0 {
		filterClause = " AND " + strings.Join(where, " AND ")
	}

	querySQL := fmt.Sprintf(`
		SELECT
			COALESCE(point_id, ''),
			CAST(book_id AS INTEGER),
			COALESCE(title, ''),
			COALESCE(author, ''),
			COALESCE(page, ''),
			COALESCE(category_ar, ''),
			snippet(chunks, 0, '«', '»', '…', 24),
			-bm25(chunks) AS score
		FROM chunks
		WHERE text_norm MATCH ?%s
		ORDER BY bm25(chunks) ASC
		LIMIT ? OFFSET ?`, filterClause)

	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, querySQL, args...)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("search bm25 chunks: %w", err)
	}
	defer rows.Close()

	hits := make([]SearchHit, 0)
	for rows.Next() {
		var h SearchHit
		var rawPage string
		if err := rows.Scan(&h.PointID, &h.BookID, &h.Title, &h.Author, &rawPage, &h.Category, &h.Snippet, &h.BM25Score); err != nil {
			return SearchResponse{}, err
		}
		v, p, uri, isQuran := canonical.ParseBM25PageRef(h.BookID, rawPage)
		h.CanonicalURI = uri
		if isQuran {
			h.Kind = "quran"
			h.Surah = v
			h.Ayah = p
		} else {
			h.Kind = "book"
			h.Vol = v
			h.Page = p
			h.Madhhab = InferMadhhabFromCategory(0, h.Category)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return SearchResponse{}, err
	}

	return SearchResponse{
		Query:      req.Query,
		FTSQuery:   ftsQuery,
		SchemaMode: s.mode,
		Limit:      limit,
		Offset:     offset,
		Count:      len(hits),
		Hits:       hits,
	}, nil
}

// SearchBooks lists or searches indexed books with optional period, category, madhhab, and author filters.
func (s *Store) SearchBooks(ctx context.Context, f BookFilter) ([]BookSummary, error) {
	limit, offset := normalizeLimitOffset(f.Limit, f.Offset)
	if f.CenturyAH > 0 {
		if f.DeathAHMin == 0 {
			f.DeathAHMin = (f.CenturyAH-1)*100 + 1
		}
		if f.DeathAHMax == 0 {
			f.DeathAHMax = f.CenturyAH * 100
		}
	}

	if s.mode == SchemaBM25Chunks {
		return s.searchBooksBM25Chunks(ctx, f, limit, offset)
	}

	var where []string
	var args []any

	if q := strings.TrimSpace(f.Query); q != "" {
		normQ := arabic.Normalize(q)
		where = append(where, "(title_norm LIKE ? OR main_author_name_ar LIKE ? OR title_ar LIKE ?)")
		args = append(args, "%"+normQ+"%", "%"+q+"%", "%"+q+"%")
	}
	if f.AuthorID > 0 {
		where = append(where, "main_author_id = ?")
		args = append(args, f.AuthorID)
	}
	if cat := strings.TrimSpace(f.Category); cat != "" {
		where = append(where, "(category_name_ar LIKE ? OR CAST(category_id AS TEXT) = ?)")
		args = append(args, "%"+cat+"%", cat)
	}
	if mh := strings.TrimSpace(f.Madhhab); mh != "" {
		key, catID, catAr, known := ResolveMadhhab(mh)
		if known && catID > 0 {
			where = append(where, "(madhhab = ? OR category_id = ? OR category_name_ar LIKE ?)")
			args = append(args, key, catID, "%"+catAr+"%")
		} else {
			where = append(where, "(madhhab = ? OR category_name_ar LIKE ?)")
			args = append(args, key, "%"+mh+"%")
		}
	}
	if f.DeathAHMin > 0 || f.DeathAHMax > 0 {
		where = append(where, "main_author_death_hijri > 0 AND main_author_death_hijri < 90000")
		if f.DeathAHMin > 0 {
			where = append(where, "main_author_death_hijri >= ?")
			args = append(args, f.DeathAHMin)
		}
		if f.DeathAHMax > 0 {
			where = append(where, "main_author_death_hijri <= ?")
			args = append(args, f.DeathAHMax)
		}
	}

	sqlStr := `
		SELECT book_id, COALESCE(shamela_id,0), title_ar, COALESCE(category_id,0), COALESCE(category_name_ar,''),
		       COALESCE(madhhab,''), COALESCE(main_author_id,0), COALESCE(main_author_name_ar,''),
		       COALESCE(main_author_death_hijri,0), page_count, volume_count
		FROM books`
	if len(where) > 0 {
		sqlStr += " WHERE " + strings.Join(where, " AND ")
	}
	sqlStr += " ORDER BY book_id ASC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)

	rows, err := s.db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, fmt.Errorf("search books: %w", err)
	}
	defer rows.Close()

	out := make([]BookSummary, 0)
	for rows.Next() {
		var b BookSummary
		var death int
		if err := rows.Scan(
			&b.BookID, &b.ShamelaID, &b.Title, &b.CategoryID, &b.Category,
			&b.Madhhab, &b.AuthorID, &b.Author, &death, &b.PageCount, &b.VolumeCount,
		); err != nil {
			return nil, err
		}
		if isValidHijriYear(death) {
			b.DeathAH = death
		}
		b.CanonicalURI = canonical.FormatShamelaURI(b.BookID, 1, 1)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) searchBooksBM25Chunks(ctx context.Context, f BookFilter, limit, offset int) ([]BookSummary, error) {
	if f.AuthorID > 0 || f.DeathAHMin > 0 || f.DeathAHMax > 0 {
		return nil, fmt.Errorf("author_id and death_ah/century_ah filters are not supported in bm25_chunks mode: %w", ErrUnsupportedFilter)
	}
	var where []string
	var args []any
	where = append(where, "CAST(book_id AS INTEGER) > 0")
	if q := strings.TrimSpace(f.Query); q != "" {
		where = append(where, "(title LIKE ? OR author LIKE ?)")
		args = append(args, "%"+q+"%", "%"+q+"%")
	}
	if cat := strings.TrimSpace(f.Category); cat != "" {
		where = append(where, "category_ar LIKE ?")
		args = append(args, "%"+cat+"%")
	}
	if mh := strings.TrimSpace(f.Madhhab); mh != "" {
		_, _, catAr, known := ResolveMadhhab(mh)
		if known {
			where = append(where, "category_ar LIKE ?")
			args = append(args, "%"+catAr+"%")
		} else {
			where = append(where, "category_ar LIKE ?")
			args = append(args, "%"+mh+"%")
		}
	}

	sqlStr := fmt.Sprintf(`
		SELECT CAST(book_id AS INTEGER) AS bid, MAX(title), MAX(author), MAX(category_ar), COUNT(*)
		FROM chunks WHERE %s
		GROUP BY bid ORDER BY bid ASC LIMIT ? OFFSET ?`, strings.Join(where, " AND "))
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]BookSummary, 0)
	for rows.Next() {
		var b BookSummary
		if err := rows.Scan(&b.BookID, &b.Title, &b.Author, &b.Category, &b.PageCount); err != nil {
			return nil, err
		}
		b.Madhhab = InferMadhhabFromCategory(0, b.Category)
		b.CanonicalURI = canonical.FormatShamelaURI(b.BookID, 1, 1)
		out = append(out, b)
	}
	return out, rows.Err()
}

// SearchAuthors lists or filters classical authors and their Hijri death dates.
func (s *Store) SearchAuthors(ctx context.Context, f AuthorFilter) ([]AuthorSummary, error) {
	limit, offset := normalizeLimitOffset(f.Limit, f.Offset)
	if s.mode == SchemaBM25Chunks {
		if f.DeathAHMin > 0 || f.DeathAHMax > 0 {
			return nil, fmt.Errorf("death_ah filters are not supported in bm25_chunks mode: %w", ErrUnsupportedFilter)
		}
		var args []any
		sqlStr := `SELECT author, COUNT(DISTINCT book_id) FROM chunks WHERE CAST(book_id AS INTEGER) > 0`
		if q := strings.TrimSpace(f.Query); q != "" {
			sqlStr += " AND author LIKE ?"
			args = append(args, "%"+q+"%")
		}
		sqlStr += " GROUP BY author ORDER BY COUNT(DISTINCT book_id) DESC LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
		rows, err := s.db.QueryContext(ctx, sqlStr, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]AuthorSummary, 0)
		for rows.Next() {
			var a AuthorSummary
			if err := rows.Scan(&a.Name, &a.BookCount); err != nil {
				return nil, err
			}
			out = append(out, a)
		}
		return out, rows.Err()
	}

	var where []string
	var args []any
	if q := strings.TrimSpace(f.Query); q != "" {
		where = append(where, "(a.name_norm LIKE ? OR a.name_ar LIKE ?)")
		args = append(args, "%"+arabic.Normalize(q)+"%", "%"+q+"%")
	}
	if f.DeathAHMin > 0 || f.DeathAHMax > 0 {
		where = append(where, "a.death_hijri > 0 AND a.death_hijri < 90000")
		if f.DeathAHMin > 0 {
			where = append(where, "a.death_hijri >= ?")
			args = append(args, f.DeathAHMin)
		}
		if f.DeathAHMax > 0 {
			where = append(where, "a.death_hijri <= ?")
			args = append(args, f.DeathAHMax)
		}
	}

	sqlStr := `
		SELECT a.author_id, a.name_ar, COALESCE(a.death_hijri, 0), COUNT(b.book_id)
		FROM authors a
		LEFT JOIN books b ON b.main_author_id = a.author_id`
	if len(where) > 0 {
		sqlStr += " WHERE " + strings.Join(where, " AND ")
	}
	sqlStr += " GROUP BY a.author_id ORDER BY CASE WHEN a.death_hijri > 0 AND a.death_hijri < 90000 THEN a.death_hijri ELSE 999999 END ASC, a.author_id ASC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)

	rows, err := s.db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, fmt.Errorf("search authors: %w", err)
	}
	defer rows.Close()

	out := make([]AuthorSummary, 0)
	for rows.Next() {
		var a AuthorSummary
		var death int
		if err := rows.Scan(&a.AuthorID, &a.Name, &death, &a.BookCount); err != nil {
			return nil, err
		}
		if isValidHijriYear(death) {
			a.DeathAH = death
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListCategories returns all indexed Shamela categories/disciplines and book counts.
func (s *Store) ListCategories(ctx context.Context) ([]CategorySummary, error) {
	if s.mode == SchemaBM25Chunks {
		rows, err := s.db.QueryContext(ctx, `
			SELECT COALESCE(category_ar, ''), COUNT(DISTINCT book_id)
			FROM chunks
			WHERE CAST(book_id AS INTEGER) > 0
			GROUP BY category_ar
			ORDER BY COUNT(DISTINCT book_id) DESC`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]CategorySummary, 0)
		for rows.Next() {
			var c CategorySummary
			if err := rows.Scan(&c.Name, &c.BookCount); err != nil {
				return nil, err
			}
			c.Madhhab = InferMadhhabFromCategory(0, c.Name)
			out = append(out, c)
		}
		return out, rows.Err()
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(b.category_id, 0), COALESCE(c.name_ar, b.category_name_ar, ''), COALESCE(MAX(b.madhhab), ''), COUNT(b.book_id)
		FROM books b
		LEFT JOIN categories c ON c.category_id = b.category_id
		GROUP BY b.category_id, COALESCE(c.name_ar, b.category_name_ar, '')
		ORDER BY b.category_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list categories: %w", err)
	}
	defer rows.Close()

	out := make([]CategorySummary, 0)
	for rows.Next() {
		var c CategorySummary
		if err := rows.Scan(&c.CategoryID, &c.Name, &c.Madhhab, &c.BookCount); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MatchingBookSet returns the set of book_ids satisfying f without pagination caps
// so hybrid dense retrieval can enforce exact metadata filter parity with BM25.
func (s *Store) MatchingBookSet(ctx context.Context, f BookFilter) (map[int]bool, error) {
	if s.mode == SchemaBM25Chunks {
		if f.AuthorID > 0 || f.DeathAHMin > 0 || f.DeathAHMax > 0 {
			return nil, fmt.Errorf("author_id and death_ah/century_ah filters are not supported in bm25_chunks mode: %w", ErrUnsupportedFilter)
		}
		var where []string
		var args []any
		where = append(where, "CAST(book_id AS INTEGER) > 0")
		if cat := strings.TrimSpace(f.Category); cat != "" {
			where = append(where, "category_ar LIKE ?")
			args = append(args, "%"+cat+"%")
		}
		if mh := strings.TrimSpace(f.Madhhab); mh != "" {
			_, _, catAr, known := ResolveMadhhab(mh)
			if known {
				where = append(where, "category_ar LIKE ?")
				args = append(args, "%"+catAr+"%")
			} else {
				where = append(where, "category_ar LIKE ?")
				args = append(args, "%"+mh+"%")
			}
		}
		sqlStr := `SELECT DISTINCT CAST(book_id AS INTEGER) FROM chunks WHERE ` + strings.Join(where, " AND ")
		rows, err := s.db.QueryContext(ctx, sqlStr, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make(map[int]bool)
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			out[id] = true
		}
		return out, rows.Err()
	}

	var where []string
	var args []any
	if f.AuthorID > 0 {
		where = append(where, "main_author_id = ?")
		args = append(args, f.AuthorID)
	}
	if cat := strings.TrimSpace(f.Category); cat != "" {
		where = append(where, "(category_name_ar LIKE ? OR CAST(category_id AS TEXT) = ?)")
		args = append(args, "%"+cat+"%", cat)
	}
	if mh := strings.TrimSpace(f.Madhhab); mh != "" {
		key, catID, catAr, known := ResolveMadhhab(mh)
		if known && catID > 0 {
			where = append(where, "(madhhab = ? OR category_id = ? OR category_name_ar LIKE ?)")
			args = append(args, key, catID, "%"+catAr+"%")
		} else {
			where = append(where, "(madhhab = ? OR category_name_ar LIKE ?)")
			args = append(args, key, "%"+mh+"%")
		}
	}
	if f.DeathAHMin > 0 || f.DeathAHMax > 0 {
		where = append(where, "main_author_death_hijri > 0 AND main_author_death_hijri < 90000")
		if f.DeathAHMin > 0 {
			where = append(where, "main_author_death_hijri >= ?")
			args = append(args, f.DeathAHMin)
		}
		if f.DeathAHMax > 0 {
			where = append(where, "main_author_death_hijri <= ?")
			args = append(args, f.DeathAHMax)
		}
	}
	sqlStr := `SELECT book_id FROM books`
	if len(where) > 0 {
		sqlStr += " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := s.db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int]bool)
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// BooksByPeriod filters books by Hijri death date window or century, excluding sentinel dates.
func (s *Store) BooksByPeriod(ctx context.Context, minAH, maxAH, centuryAH, limit, offset int) ([]BookSummary, error) {
	if centuryAH > 0 {
		if minAH == 0 {
			minAH = (centuryAH-1)*100 + 1
		}
		if maxAH == 0 {
			maxAH = centuryAH * 100
		}
	}
	if minAH <= 0 && maxAH <= 0 {
		return nil, fmt.Errorf("specify death_ah_min, death_ah_max, or century_ah")
	}
	return s.SearchBooks(ctx, BookFilter{
		DeathAHMin: minAH,
		DeathAHMax: maxAH,
		Limit:      limit,
		Offset:     offset,
	})
}
